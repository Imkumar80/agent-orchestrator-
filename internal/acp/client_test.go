package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func initializedClient(t *testing.T, caps map[string]any, config ClientConfig) (*Client, *Transport, *testPeer) {
	t.Helper()
	transport, peer := fixture(t, TransportConfig{})
	config.Info = Implementation{Name: "test-client", Version: "1"}
	c, err := NewClient(transport, config)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := c.Initialize(deadline(t)); done <- err }()
	r := peer.receive(t)
	if r.Method != "initialize" {
		t.Fatal(r.Method)
	}
	var sent struct {
		ProtocolVersion    int
		ClientCapabilities map[string]any
		ClientInfo         Implementation
	}
	if err := json.Unmarshal(r.Params, &sent); err != nil {
		t.Fatal(err)
	}
	if sent.ProtocolVersion != 1 || len(sent.ClientCapabilities) != 0 || sent.ClientInfo.Name != "test-client" {
		t.Fatalf("dishonest initialization: %s", r.Params)
	}
	answer(t, peer, r, map[string]any{"protocolVersion": 1, "agentInfo": map[string]string{"name": "fake-agent", "version": "test"}, "agentCapabilities": caps, "authMethods": []map[string]string{{"id": "external-login", "name": "Login"}, {"id": "terminal-login", "name": "Terminal", "type": "terminal"}}, "extension": map[string]bool{"retained": true}})
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = c.Close()
		if err := c.WaitClosed(deadline(t)); err != nil {
			t.Error(err)
		}
	})
	return c, transport, peer
}

func newTestSession(t *testing.T, c *Client, p *testPeer, id string) *Session {
	t.Helper()
	type result struct {
		s   *Session
		err error
	}
	done := make(chan result, 1)
	cwd := t.TempDir()
	go func() { s, e := c.NewSession(deadline(t), SessionRequest{CWD: cwd}); done <- result{s, e} }()
	r := p.receive(t)
	if r.Method != "session/new" {
		t.Fatal(r.Method)
	}
	var params struct {
		CWD        string            `json:"cwd"`
		MCPServers []json.RawMessage `json:"mcpServers"`
	}
	if json.Unmarshal(r.Params, &params) != nil || params.CWD != cwd || params.MCPServers == nil || len(params.MCPServers) != 0 {
		t.Fatalf("invalid new-session params: %s", r.Params)
	}
	answer(t, p, r, map[string]any{"sessionId": id, "configOptions": []any{}, "extension": "opaque"})
	got := <-done
	if got.err != nil {
		t.Fatal(got.err)
	}
	return got.s
}

func TestClientInitializationAndVersionMismatch(t *testing.T) {
	transport, peer := fixture(t, TransportConfig{})
	c, err := NewClient(transport, ClientConfig{Info: Implementation{Name: "client", Version: "1"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.NewSession(deadline(t), SessionRequest{CWD: t.TempDir()}); !errors.Is(err, ErrNotInitialized) {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := c.Initialize(deadline(t)); done <- err }()
	r := peer.receive(t)
	answer(t, peer, r, map[string]any{"protocolVersion": 2})
	if err := <-done; !errors.Is(err, ErrVersionMismatch) {
		t.Fatal(err)
	}
	if !errors.Is(transport.Err(), ErrClosed) {
		t.Fatal("mismatched connection remains usable")
	}
}

func TestClientAuthenticationAndOptionalLoad(t *testing.T) {
	c, _, peer := initializedClient(t, map[string]any{"loadSession": false, "futureCapability": true}, ClientConfig{})
	i, err := c.initialization()
	if err != nil || len(i.AuthMethods) != 2 || string(i.AuthMethods[0].Raw) == "" || len(i.Raw) == 0 {
		t.Fatal(i, err)
	}
	if _, err := c.Load(deadline(t), "native", SessionRequest{CWD: t.TempDir()}); !errors.Is(err, ErrUnsupported) {
		t.Fatal(err)
	}
	for _, method := range []string{"missing", "terminal-login"} {
		if err := c.Authenticate(deadline(t), method); !errors.Is(err, ErrUnsupported) {
			t.Fatal(err)
		}
	}
	done := make(chan error, 1)
	go func() { done <- c.Authenticate(deadline(t), "external-login") }()
	r := peer.receive(t)
	if r.Method != "authenticate" || string(r.Params) != `{"methodId":"external-login"}` {
		t.Fatal(r)
	}
	answer(t, peer, r, map[string]any{})
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	c2, _, p2 := initializedClient(t, map[string]any{"loadSession": true}, ClientConfig{})
	type loaded struct {
		s   *Session
		err error
	}
	load := make(chan loaded, 1)
	cwd := t.TempDir()
	go func() {
		s, e := c2.Load(deadline(t), "native-existing", SessionRequest{CWD: cwd})
		load <- loaded{s, e}
	}()
	r = p2.receive(t)
	if r.Method != "session/load" {
		t.Fatal(r.Method)
	}
	p2.send(t, envelope{JSONRPC: "2.0", Method: "session/update", Params: json.RawMessage(`{"sessionId":"native-existing","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"history"}}}`)})
	if update := <-c2.Updates(); update.SessionID != "native-existing" {
		t.Fatal(update)
	}
	answer(t, p2, r, map[string]any{})
	got := <-load
	if got.err != nil || got.s.Info().ID != "native-existing" {
		t.Fatal(got.err)
	}
}

func TestClientPromptPendingUpdatesAndStopReasons(t *testing.T) {
	c, _, peer := initializedClient(t, nil, ClientConfig{})
	s := newTestSession(t, c, peer, "native-one")
	for _, reason := range []StopReason{EndTurn, MaxTokens, MaxTurnRequests, Refusal, Cancelled, "future_reason"} {
		t.Run(string(reason), func(t *testing.T) {
			type response struct {
				r   PromptResult
				err error
			}
			done := make(chan response, 1)
			go func() { r, e := s.Prompt(deadline(t), []ContentBlock{Text("hello")}); done <- response{r, e} }()
			r := peer.receive(t)
			if r.Method != "session/prompt" {
				t.Fatal(r.Method)
			}
			peer.send(t, envelope{JSONRPC: "2.0", Method: "session/update", Params: json.RawMessage(`{"sessionId":"native-one","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"partial"},"future":1}}`)})
			u := <-c.Updates()
			if u.Kind != "agent_message_chunk" || len(u.Content) == 0 || len(u.Raw) == 0 {
				t.Fatal(u)
			}
			if s.Info().State != PromptPending {
				t.Fatal("update completed prompt")
			}
			select {
			case <-done:
				t.Fatal("prompt resolved before final response")
			default:
			}
			if _, err := s.Prompt(deadline(t), []ContentBlock{Text("overlap")}); !errors.Is(err, ErrPromptActive) {
				t.Fatal(err)
			}
			answer(t, peer, r, map[string]any{"stopReason": reason, "future": true})
			got := <-done
			if got.err != nil || got.r.StopReason != reason || len(got.r.Raw) == 0 || s.Info().State != PromptIdle {
				t.Fatal(got, s.Info())
			}
			if reason == "future_reason" && (got.r.StopReason.Known() || got.r.StopReason.Completed()) {
				t.Fatal("unknown stop reason treated as success")
			}
		})
	}
}

func TestClientPromptResultCannotOvertakeAcceptedUpdates(t *testing.T) {
	c, transport, peer := initializedClient(t, nil, ClientConfig{})
	s := newTestSession(t, c, peer, "native")
	entered, release := make(chan struct{}), make(chan struct{})
	transport.HandleNotification("session/update", func(ctx context.Context, raw json.RawMessage) error {
		close(entered)
		select {
		case <-release:
			return c.onUpdate(ctx, raw)
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	done := make(chan error, 1)
	go func() { _, err := s.Prompt(deadline(t), []ContentBlock{Text("task")}); done <- err }()
	r := peer.receive(t)
	peer.send(t, envelope{JSONRPC: "2.0", Method: "session/update", Params: json.RawMessage(`{"sessionId":"native","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"last output"}}}`)})
	<-entered
	answer(t, peer, r, map[string]string{"stopReason": "end_turn"})
	select {
	case <-done:
		t.Fatal("prompt result overtook a blocked update")
	default:
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	select {
	case update := <-c.Updates():
		if update.SessionID != "native" {
			t.Fatal(update)
		}
	default:
		t.Fatal("prompt result returned before its update was exposed")
	}
}

func TestClientUpdateVariantsPreservedAndSessionsIsolated(t *testing.T) {
	c, _, peer := initializedClient(t, nil, ClientConfig{})
	a := newTestSession(t, c, peer, "a")
	b := newTestSession(t, c, peer, "b")
	for _, kind := range []string{"agent_message_chunk", "agent_thought_chunk", "tool_call", "tool_call_update", "plan", "available_commands_update", "current_mode_update", "config_option_update", "session_info_update", "usage_update", "notice", "compaction_update", "compaction_summary_chunk", "future_variant"} {
		params, _ := json.Marshal(map[string]any{"sessionId": "b", "update": map[string]any{"sessionUpdate": kind, "toolCallId": "tool-1", "opaque": map[string]int{"version": 2}}})
		peer.send(t, envelope{JSONRPC: "2.0", Method: "session/update", Params: params})
		u := <-c.Updates()
		if u.SessionID != "b" || u.Kind != kind || u.ToolCallID != "tool-1" {
			t.Fatal(u)
		}
		if !strings.Contains(string(u.Raw), `"opaque"`) {
			t.Fatal("update extension lost")
		}
	}
	done := make(chan error, 2)
	for _, s := range []*Session{a, b} {
		go func(s *Session) { _, err := s.Prompt(deadline(t), []ContentBlock{Text("independent")}); done <- err }(s)
	}
	r1, r2 := peer.receive(t), peer.receive(t)
	answer(t, peer, r2, map[string]string{"stopReason": "end_turn"})
	answer(t, peer, r1, map[string]string{"stopReason": "end_turn"})
	for i := 0; i < 2; i++ {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
}

func TestClientPermissionHandlerMustSelectOfferedOption(t *testing.T) {
	for _, test := range []struct {
		option    string
		wantError bool
	}{{"reject", false}, {"not-offered", true}} {
		t.Run(test.option, func(t *testing.T) {
			c, _, peer := initializedClient(t, nil, ClientConfig{PermissionHandler: func(context.Context, PermissionRequest) (PermissionOutcome, error) {
				return PermissionOutcome{Outcome: "selected", OptionID: test.option}, nil
			}})
			newTestSession(t, c, peer, "native")
			peer.send(t, permissionEnvelope("native"))
			r := peer.receive(t)
			if test.wantError {
				if r.Error == nil || r.Error.Code != InvalidParams {
					t.Fatal(r)
				}
			} else if string(r.Result) != `{"outcome":{"outcome":"selected","optionId":"reject"}}` {
				t.Fatal(r)
			}
		})
	}
}

func TestClientRejectsMalformedPromptResponse(t *testing.T) {
	c, _, peer := initializedClient(t, nil, ClientConfig{})
	s := newTestSession(t, c, peer, "native")
	done := make(chan error, 1)
	go func() { _, err := s.Prompt(deadline(t), []ContentBlock{Text("task")}); done <- err }()
	r := peer.receive(t)
	answer(t, peer, r, map[string]string{"unexpected": "no stop reason"})
	if err := <-done; !errors.Is(err, ErrProtocol) {
		t.Fatal(err)
	}
	if s.Info().State != PromptUnresolved {
		t.Fatal(s.Info())
	}
}

func permissionEnvelope(id string) envelope {
	return envelope{JSONRPC: "2.0", ID: json.RawMessage(`"permission"`), Method: "session/request_permission", Params: json.RawMessage(fmt.Sprintf(`{"sessionId":%q,"toolCall":{"toolCallId":"tool"},"options":[{"optionId":"allow","name":"Allow","kind":"allow_once"},{"optionId":"reject","name":"Reject","kind":"reject_once"}]}`, id))}
}

func TestClientPermissionDeniedByDefault(t *testing.T) {
	c, _, peer := initializedClient(t, nil, ClientConfig{})
	newTestSession(t, c, peer, "native")
	peer.send(t, permissionEnvelope("native"))
	r := peer.receive(t)
	if r.Error != nil || string(r.Result) != `{"outcome":{"outcome":"cancelled"}}` {
		t.Fatalf("default permission response: %+v", r)
	}
}

func TestClientCancelSettlesPendingPermissionButNotPrompt(t *testing.T) {
	entered := make(chan struct{})
	c, _, peer := initializedClient(t, nil, ClientConfig{PermissionHandler: func(ctx context.Context, _ PermissionRequest) (PermissionOutcome, error) {
		close(entered)
		<-ctx.Done()
		return PermissionOutcome{Outcome: "selected", OptionID: "allow"}, nil
	}})
	s := newTestSession(t, c, peer, "native")
	done := make(chan PromptResult, 1)
	promptErr := make(chan error, 1)
	go func() { r, err := s.Prompt(deadline(t), []ContentBlock{Text("task")}); done <- r; promptErr <- err }()
	prompt := peer.receive(t)
	peer.send(t, permissionEnvelope("native"))
	<-entered
	cancelled := make(chan error, 1)
	go func() { cancelled <- s.Cancel(deadline(t)) }()
	seenCancel, seenPermission := false, false
	for i := 0; i < 2; i++ {
		r := peer.receive(t)
		if r.Method == "session/cancel" {
			seenCancel = true
			if r.ID != nil {
				t.Fatal("cancel must be a notification")
			}
		} else if string(r.Result) == `{"outcome":{"outcome":"cancelled"}}` {
			seenPermission = true
		}
	}
	if !seenCancel || !seenPermission {
		t.Fatal("missing cancel or cancelled permission response")
	}
	if err := <-cancelled; err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
		t.Fatal("cancellation notification falsely completed prompt")
	default:
	}
	answer(t, peer, prompt, map[string]string{"stopReason": "cancelled"})
	if r := <-done; r.StopReason != Cancelled {
		t.Fatal(r)
	}
	if err := <-promptErr; err != nil {
		t.Fatal(err)
	}
}

func TestClientConnectionLossAndContextDoNotBecomeCompletion(t *testing.T) {
	for _, loss := range []bool{false, true} {
		t.Run(fmt.Sprint(loss), func(t *testing.T) {
			c, transport, peer := initializedClient(t, nil, ClientConfig{})
			s := newTestSession(t, c, peer, "native")
			ctx, cancel := context.WithCancel(deadline(t))
			defer cancel()
			done := make(chan error, 1)
			go func() { _, err := s.Prompt(ctx, []ContentBlock{Text("task")}); done <- err }()
			peer.receive(t)
			if loss {
				_ = peer.conn.Close()
			} else {
				cancel()
			}
			if err := <-done; err == nil {
				t.Fatal("lost connection/context reported success")
			}
			if s.Info().State != PromptUnresolved {
				t.Fatal(s.Info())
			}
			transport.mu.Lock()
			n := len(transport.pending)
			transport.mu.Unlock()
			if n != 0 {
				t.Fatal("pending request leak")
			}
			if _, err := s.Prompt(deadline(t), []ContentBlock{Text("retry")}); !errors.Is(err, ErrPromptActive) {
				t.Fatal(err)
			}
		})
	}
}

func TestClientUnsupportedContentAndUpdateOverflow(t *testing.T) {
	c, transport, peer := initializedClient(t, map[string]any{"promptCapabilities": map[string]bool{"image": true}}, ClientConfig{UpdateBuffer: 1})
	s := newTestSession(t, c, peer, "native")
	if _, err := s.Prompt(deadline(t), []ContentBlock{json.RawMessage(`{"type":"image","data":"","mimeType":"image/png"}`)}); !errors.Is(err, ErrUnsupported) {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		peer.send(t, envelope{JSONRPC: "2.0", Method: "session/update", Params: json.RawMessage(`{"sessionId":"native","update":{"sessionUpdate":"future"}}`)})
	}
	select {
	case <-transport.Done():
	case <-deadline(t).Done():
		t.Fatal("overflow did not close connection")
	}
	if !errors.Is(transport.Err(), ErrBackpressure) {
		t.Fatal(transport.Err())
	}
}
