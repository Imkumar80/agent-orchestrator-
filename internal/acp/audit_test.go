package acp

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

func TestAuditPermissionOptionMutationCannotForgeSelection(t *testing.T) {
	c, _, peer := initializedClient(t, nil, ClientConfig{PermissionHandler: func(_ context.Context, r PermissionRequest) (PermissionOutcome, error) {
		r.Options[0].OptionID = "forged"
		return PermissionOutcome{Outcome: "selected", OptionID: "forged"}, nil
	}})
	newTestSession(t, c, peer, "native")
	peer.send(t, permissionEnvelope("native"))
	r := peer.receive(t)
	if r.Error == nil || r.Error.Code != InvalidParams {
		t.Fatalf("unoffered option accepted after callback mutation: result=%s error=%v", r.Result, r.Error)
	}
}

func TestAuditCancellationBeforePermissionReplyCancelsDecision(t *testing.T) {
	for _, choice := range []string{"allow", "not-offered"} {
		t.Run(choice, func(t *testing.T) {
			c, transport, peer := initializedClient(t, nil, ClientConfig{PermissionHandler: func(context.Context, PermissionRequest) (PermissionOutcome, error) {
				return PermissionOutcome{Outcome: "selected", OptionID: choice}, nil
			}})
			s := newTestSession(t, c, peer, "native")
			// Pause after the real permission handler returns, before the generic RPC
			// worker sends its response. This is a legal scheduling gap, not a mock of
			// cancellation or permission-decision logic.
			transport.mu.Lock()
			original := transport.handlers["session/request_permission"]
			transport.mu.Unlock()
			decided, release := make(chan struct{}), make(chan struct{})
			transport.HandleRequest("session/request_permission", func(ctx context.Context, p json.RawMessage) (any, *RPCError) {
				result, err := original(ctx, p)
				close(decided)
				select {
				case <-release:
					return result, err
				case <-ctx.Done():
					return nil, &RPCError{Code: RequestCancelled, Message: "closed"}
				}
			})
			peer.send(t, permissionEnvelope("native"))
			<-decided
			done := make(chan error, 1)
			go func() { done <- s.Cancel(deadline(t)) }()
			r := peer.receive(t)
			if r.Method != "session/cancel" {
				t.Fatalf("expected cancellation first: %+v", r)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			close(release)
			r = peer.receive(t)
			if string(r.Result) != `{"outcome":{"outcome":"cancelled"}}` {
				t.Fatalf("permission approval followed an already-sent cancel: %s", r.Result)
			}
		})
	}
}

func TestAuditProtocolFieldNamesAreCaseSensitive(t *testing.T) {
	if e, err := decodeEnvelope([]byte(`{"JSONRPC":"2.0","id":1,"method":"ping"}`)); err == nil {
		t.Fatalf("accepted missing required jsonrpc key: %+v", e)
	}
}

func TestAuditPromptRequiresExactStopReasonField(t *testing.T) {
	c, _, peer := initializedClient(t, nil, ClientConfig{})
	s := newTestSession(t, c, peer, "native")
	done := make(chan error, 1)
	go func() { _, err := s.Prompt(deadline(t), []ContentBlock{Text("task")}); done <- err }()
	r := peer.receive(t)
	answer(t, peer, r, map[string]string{"STOPREASON": "end_turn"})
	if err := <-done; !errors.Is(err, ErrProtocol) {
		t.Fatalf("schema-invalid response became completion: %v", err)
	}
}

func TestAuditUnknownUpdatePreservesOpaqueCommonLookingFields(t *testing.T) {
	c, _, _ := initializedClient(t, nil, ClientConfig{})
	raw := json.RawMessage(`{"sessionId":"native","update":{"sessionUpdate":"future_variant","toolCallId":{"opaque":true}}}`)
	if err := c.onUpdate(context.Background(), raw); err != nil {
		t.Fatalf("unknown extension payload rejected: %v", err)
	}
	update := <-c.Updates()
	if update.Kind != "future_variant" || string(update.Raw) != string(raw) {
		t.Fatal(update)
	}
}

func TestAuditUncooperativeHandlerMakesWaitBoundedNotForceful(t *testing.T) {
	transport, peer := fixture(t, TransportConfig{})
	entered, release := make(chan struct{}), make(chan struct{})
	transport.HandleRequest("blocked", func(context.Context, json.RawMessage) (any, *RPCError) { close(entered); <-release; return nil, nil })
	peer.send(t, envelope{JSONRPC: "2.0", ID: json.RawMessage(`1`), Method: "blocked"})
	<-entered
	if err := transport.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := transport.WaitClosed(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("uncooperative callback was supposedly reaped: %v", err)
	}
	close(release)
	if err := transport.WaitClosed(deadline(t)); err != nil {
		t.Fatal(err)
	}
}

func TestAuditExactFieldsCannotBeOverriddenByAliases(t *testing.T) {
	e, err := decodeEnvelope([]byte(`{"jsonrpc":"2.0","id":1,"method":"expected","METHOD":"different"}`))
	if err != nil || e.Method != "expected" {
		t.Fatal(e, err)
	}
	c, _, _ := initializedClient(t, map[string]any{"loadsession": true}, ClientConfig{})
	if _, err := c.Load(deadline(t), "native", SessionRequest{CWD: t.TempDir()}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("incorrectly cased capability enabled load: %v", err)
	}
}

func TestAuditPermissionStateReleasedWhenConnectionCloses(t *testing.T) {
	entered := make(chan struct{})
	c, _, peer := initializedClient(t, nil, ClientConfig{PermissionHandler: func(ctx context.Context, _ PermissionRequest) (PermissionOutcome, error) {
		close(entered)
		<-ctx.Done()
		return PermissionOutcome{Outcome: "selected", OptionID: "allow"}, nil
	}})
	s := newTestSession(t, c, peer, "native")
	peer.send(t, permissionEnvelope("native"))
	<-entered
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if err := c.WaitClosed(deadline(t)); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	pending := len(s.permissionCancels)
	s.mu.Unlock()
	if pending != 0 {
		t.Fatalf("closed connection retained %d permissions", pending)
	}
}

func TestAuditNestedRequiredFieldsAndErrorRange(t *testing.T) {
	c, _, _ := initializedClient(t, nil, ClientConfig{})
	_, rpcErr := c.onPermission(context.Background(), json.RawMessage(`{"sessionId":"native","toolCall":{"TOOLCALLID":"tool"},"options":[]}`))
	if rpcErr == nil || rpcErr.Code != InvalidParams {
		t.Error("accepted missing exact toolCallId")
	}
	if _, err := decodeEnvelope([]byte(`{"jsonrpc":"2.0","id":1,"error":{"code":2147483648,"message":"out of int32 range"}}`)); err == nil {
		t.Error("accepted error code outside pinned int32 schema")
	}
}

func TestAuditPromptErrorCannotOvertakeAcceptedUpdates(t *testing.T) {
	c, transport, peer := initializedClient(t, nil, ClientConfig{})
	s := newTestSession(t, c, peer, "native")
	entered, release := make(chan struct{}), make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	transport.HandleNotification("session/update", func(ctx context.Context, p json.RawMessage) error {
		close(entered)
		select {
		case <-release:
			return c.onUpdate(ctx, p)
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	done := make(chan error, 1)
	go func() { _, err := s.Prompt(deadline(t), []ContentBlock{Text("task")}); done <- err }()
	r := peer.receive(t)
	peer.send(t, envelope{JSONRPC: "2.0", Method: "session/update", Params: json.RawMessage(`{"sessionId":"native","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"partial before failure"}}}`)})
	<-entered
	peer.send(t, envelope{JSONRPC: "2.0", ID: r.ID, Error: &RPCError{Code: InternalError, Message: "prompt failed"}})
	// Observe the internal delivery fence only to synchronize the blocked-update
	// interleaving deterministically; do not rely on sleeps or scheduler timing.
	select {
	case err := <-done:
		t.Fatalf("prompt error overtook accepted output: %v", err)
	case fence := <-transport.notifications:
		if fence.barrier == nil {
			t.Fatal("unexpected notification")
		}
		transport.notifications <- fence
	case <-deadline(t).Done():
		t.Fatal("neither result nor delivery fence arrived")
	}
	close(release)
	var rpcErr *RPCError
	if !errors.As(<-done, &rpcErr) {
		t.Fatal("prompt error lost")
	}
	select {
	case u := <-c.Updates():
		if u.Kind != "agent_message_chunk" {
			t.Fatal(u)
		}
	default:
		t.Fatal("error returned without exposing accepted update")
	}
}
