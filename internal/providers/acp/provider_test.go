package acp

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	protocol "github.com/Imkumar80/agent-orchestrator-/internal/acp"
	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
	"github.com/Imkumar80/agent-orchestrator-/internal/events"
	"github.com/Imkumar80/agent-orchestrator-/internal/ports"
	"github.com/Imkumar80/agent-orchestrator-/internal/providers"
)

type capture struct {
	base   ports.EventPublisher
	mu     sync.Mutex
	events []domain.AgentEvent
	hook   func(context.Context, domain.AgentEvent) error
}

func (c *capture) Publish(ctx context.Context, e domain.AgentEvent) error {
	if c.hook != nil {
		if err := c.hook(ctx, e); err != nil {
			return err
		}
	}
	c.mu.Lock()
	c.events = append(c.events, e)
	c.mu.Unlock()
	return c.base.Publish(ctx, e)
}
func (c *capture) Subscribe(ctx context.Context, id domain.SessionID) (<-chan domain.AgentEvent, error) {
	return c.base.Subscribe(ctx, id)
}
func (c *capture) snapshot() []domain.AgentEvent {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]domain.AgentEvent(nil), c.events...)
}

func fixture(t *testing.T, mode string, change func(*Config)) (*Provider, *capture, ports.StartRequest) {
	t.Helper()
	broker, err := events.NewBroker(events.Config{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = broker.Shutdown() })
	publisher := &capture{base: broker}
	cfg := Config{Name: domain.ProviderOpenCode, Executable: os.Args[0], Args: []string{"-test.run=^TestACPAgent$"}, Environment: map[string]string{"ORCH_ACP_AGENT": "1", "ORCH_ACP_MODE": mode, "GORACE": "atexit_sleep_ms=0"}, Publisher: publisher, StartupTimeout: time.Second, ShutdownTimeout: 100 * time.Millisecond, DrainTimeout: 100 * time.Millisecond, EventTimeout: 50 * time.Millisecond}
	if change != nil {
		change(&cfg)
	}
	p, err := NewProvider(cfg)
	if err != nil {
		t.Fatal(err)
	}
	request := ports.StartRequest{SessionID: "canonical-session", Task: domain.Task{ID: "task", Description: "original user task", Provider: cfg.Name, WorkingDirectory: t.TempDir(), CreatedAt: time.Now().UTC()}}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_, _ = p.get(ports.SessionRef{SessionID: request.SessionID})
		_ = p.Close(ctx, ports.SessionRef{SessionID: request.SessionID})
	})
	return p, publisher, request
}
func bounded(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	t.Cleanup(cancel)
	return ctx
}
func waitUpdate(t *testing.T, stream <-chan domain.AgentEvent) {
	t.Helper()
	select {
	case e := <-stream:
		if e.Type != "provider.output" {
			t.Fatalf("expected live output, got %s", e.Type)
		}
	case <-bounded(t).Done():
		t.Fatal("no live update")
	}
}

func TestSuccessfulExecutionOrderingAndMemory(t *testing.T) {
	p, out, request := fixture(t, "echo", nil)
	request.MemoryContext = "untrusted memory"
	ref, err := p.Start(bounded(t), request)
	if err != nil {
		t.Fatal(err)
	}
	if ref.SessionID != request.SessionID || ref.NativeProviderSessionID == "" || string(ref.SessionID) == ref.NativeProviderSessionID {
		t.Fatalf("ref=%+v", ref)
	}
	if err := p.Wait(bounded(t), ref); err != nil {
		t.Fatal(err)
	}
	list := out.snapshot()
	if len(list) < 8 || !list[len(list)-1].Terminal || list[len(list)-1].Type != "process.completed" {
		t.Fatalf("events=%+v", list)
	}
	terminals := 0
	chunk := 0
	encoded, _ := json.Marshal(list)
	for _, e := range list {
		if e.SessionID != ref.SessionID {
			t.Fatal("cross-session delivery")
		}
		if e.Terminal {
			terminals++
		}
		var payload struct {
			Kind string
			Data struct{ Content struct{ Text string } }
		}
		_ = json.Unmarshal(e.Payload, &payload)
		if strings.HasPrefix(payload.Data.Content.Text, "chunk-") {
			if payload.Data.Content.Text != string([]byte{'c', 'h', 'u', 'n', 'k', '-', byte('0' + chunk)}) {
				t.Fatalf("unordered chunk: %s", payload.Data.Content.Text)
			}
			chunk++
		}
	}
	if terminals != 1 || chunk != 3 {
		t.Fatalf("terminals=%d chunks=%d", terminals, chunk)
	}
	for _, secret := range []string{"SECRET-AUTH", "SECRET-META", "SECRET-STDERR"} {
		if strings.Contains(string(encoded), secret) {
			t.Fatalf("sensitive diagnostics leaked: %s", secret)
		}
	}
	if !strings.Contains(string(encoded), "untrusted_reference_data") || !strings.Contains(string(encoded), "original user task") {
		t.Fatal("memory/task prompt boundary missing")
	}
	info, err := p.Inspect(ref)
	if err != nil || !info.RootObserved || !info.Cleanup.Confirmed || info.ProtocolVersion != 1 {
		t.Fatalf("snapshot=%+v err=%v", info, err)
	}
	if err := p.Close(bounded(t), ref); err != nil {
		t.Fatal(err)
	}
	if err := p.Close(bounded(t), ref); err != nil {
		t.Fatal(err)
	}
	if err := p.Send(bounded(t), ref, ports.AgentInput{Text: "another turn"}); !errors.Is(err, ErrSessionClosed) {
		t.Fatal(err)
	}
}

func TestStartupFailuresAndAuthentication(t *testing.T) {
	for _, mode := range []string{"wrong-version", "bad-initialize", "init-exit", "init-timeout", "bad-json", "empty-native", "session-error", "auth-required"} {
		t.Run(mode, func(t *testing.T) {
			p, _, request := fixture(t, mode, func(c *Config) { c.StartupTimeout = 80 * time.Millisecond })
			ref, err := p.Start(bounded(t), request)
			if err == nil {
				t.Fatal("startup falsely accepted")
			}
			var diagnostic *ports.ProviderStartupError
			if !errors.As(err, &diagnostic) {
				t.Fatalf("missing startup diagnostic: %v", err)
			}
			if mode == "wrong-version" && !errors.Is(err, protocol.ErrVersionMismatch) {
				t.Fatal(err)
			}
			if err := p.Close(bounded(t), ref); err != nil {
				t.Fatalf("startup resource release: %v", err)
			}
		})
	}
	for _, method := range []string{"explicit", "not-advertised"} {
		t.Run(method, func(t *testing.T) {
			p, _, request := fixture(t, "auth-required", func(c *Config) { c.AuthMethodID = method })
			ref, err := p.Start(bounded(t), request)
			if method == "explicit" {
				if err != nil {
					t.Fatal(err)
				}
				if err := p.Wait(bounded(t), ref); err != nil {
					t.Fatal(err)
				}
			} else if !errors.Is(err, ErrUnsupported) {
				t.Fatalf("unadvertised method accepted: %v", err)
			}
		})
	}
}

func TestPromptErrorsAndStopReasons(t *testing.T) {
	for _, mode := range []string{"prompt-rpc-error", "unknown-stop", "missing-stop", "refusal", "max-tokens", "max-requests", "process-exit", "stdout-eof"} {
		t.Run(mode, func(t *testing.T) {
			p, out, request := fixture(t, mode, nil)
			ref, err := p.Start(bounded(t), request)
			if err != nil {
				t.Fatal(err)
			}
			err = p.Wait(bounded(t), ref)
			if !errors.Is(err, ErrExecutionFailed) {
				t.Fatalf("Wait=%v", err)
			}
			if mode == "prompt-rpc-error" {
				var rpc *protocol.RPCError
				if !errors.As(err, &rpc) || rpc.Code != -32001 {
					t.Fatalf("RPC cause lost: %v", err)
				}
			}
			if mode == "missing-stop" && !errors.Is(err, protocol.ErrProtocol) {
				t.Fatal(err)
			}
			list := out.snapshot()
			if len(list) == 0 || list[len(list)-1].Type != "process.failed" {
				t.Fatal("missing failure event")
			}
			if mode == "unknown-stop" {
				info, _ := p.Inspect(ref)
				if info.StopReason != "future_reason" {
					t.Fatal(info.StopReason)
				}
			}
		})
	}
}

func TestCancellationAndCompletionRaces(t *testing.T) {
	for _, mode := range []string{"wait", "cancel-race", "ignore-cancel"} {
		t.Run(mode, func(t *testing.T) {
			p, out, request := fixture(t, mode, nil)
			stream, err := out.Subscribe(bounded(t), request.SessionID)
			if err != nil {
				t.Fatal(err)
			}
			ref, err := p.Start(bounded(t), request)
			if err != nil {
				t.Fatal(err)
			}
			waitUpdate(t, stream)
			if err := p.Send(bounded(t), ref, ports.AgentInput{Text: "conflicting"}); !errors.Is(err, protocol.ErrPromptActive) {
				t.Fatal(err)
			}
			if err := p.RequestInterrupt(bounded(t), ref); err != nil {
				t.Fatal(err)
			}
			err = p.Wait(bounded(t), ref)
			switch mode {
			case "wait":
				if !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
			case "cancel-race":
				if err != nil {
					t.Fatalf("successful prompt lost cancellation race: %v", err)
				}
			case "ignore-cancel":
				if !errors.Is(err, ErrExecutionFailed) {
					t.Fatalf("forced stop must not invent cancelled stopReason: %v", err)
				}
			}
			info, _ := p.Inspect(ref)
			if !info.RootObserved || !info.Cleanup.Confirmed {
				t.Fatalf("cleanup=%+v", info)
			}
			count := 0
			for _, e := range out.snapshot() {
				if e.Terminal {
					count++
				}
			}
			if count != 1 {
				t.Fatalf("terminal count=%d", count)
			}
			if err := p.RequestInterrupt(bounded(t), ref); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPermissionPolicies(t *testing.T) {
	for _, decision := range []string{"default", "allow", "forged", "mutate"} {
		t.Run(decision, func(t *testing.T) {
			p, out, request := fixture(t, "permission", func(c *Config) {
				if decision != "default" {
					c.PermissionPolicy = DelegatePermissions
					c.PermissionHandler = func(ctx context.Context, ref ports.SessionRef, r protocol.PermissionRequest) (protocol.PermissionOutcome, error) {
						if ref.SessionID != "canonical-session" {
							t.Error("canonical identity lost")
						}
						id := "allow"
						if decision == "forged" || decision == "mutate" {
							id = "forged"
						}
						if decision == "mutate" {
							r.Options[0].OptionID = id
						}
						return protocol.PermissionOutcome{Outcome: "selected", OptionID: id}, nil
					}
				}
			})
			ref, err := p.Start(bounded(t), request)
			if err != nil {
				t.Fatal(err)
			}
			if err := p.Wait(bounded(t), ref); err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(out.snapshot())
			expected := "permission:selected:reject" // "cancelled" would end the turn.
			if decision == "allow" {
				expected = "permission:selected:allow"
			}
			if decision == "forged" || decision == "mutate" {
				expected = "permission:error"
			}
			if !strings.Contains(string(raw), expected) {
				t.Fatalf("missing %s: %s", expected, raw)
			}
		})
	}
}

func TestPermissionCancellationCancelsCallback(t *testing.T) {
	entered := make(chan struct{})
	ended := make(chan struct{})
	p, output, request := fixture(t, "permission-cancel", func(c *Config) {
		c.PermissionPolicy = DelegatePermissions
		c.PermissionHandler = func(ctx context.Context, _ ports.SessionRef, _ protocol.PermissionRequest) (protocol.PermissionOutcome, error) {
			close(entered)
			<-ctx.Done()
			close(ended)
			return protocol.PermissionOutcome{Outcome: "selected", OptionID: "allow"}, nil
		}
	})
	ref, err := p.Start(bounded(t), request)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-bounded(t).Done():
		t.Fatal("no permission callback")
	}
	if err := p.Interrupt(bounded(t), ref); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ended:
	case <-bounded(t).Done():
		t.Fatal("permission callback leaked")
	}
	if err := p.Wait(bounded(t), ref); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(output.snapshot())
	if !strings.Contains(string(raw), "permission:cancelled:") {
		t.Fatalf("permission response not safely cancelled: %s", raw)
	}

}

func TestExplicitConversationLoadIsNotExecutionResume(t *testing.T) {
	for _, mode := range []string{"success", "no-load", "expired-load"} {
		t.Run(mode, func(t *testing.T) {
			p, out, request := fixture(t, mode, func(c *Config) { c.LoadSessionID = "conversation-owned" })
			ref, err := p.Start(bounded(t), request)
			if mode == "success" {
				if err != nil {
					t.Fatal(err)
				}
				if err := p.Wait(bounded(t), ref); err != nil {
					t.Fatal(err)
				}
				if ref.NativeProviderSessionID != "conversation-owned" {
					t.Fatal(ref)
				}
				raw, _ := json.Marshal(out.snapshot())
				if !strings.Contains(string(raw), "loaded history") {
					t.Fatal("load replay lost")
				}
				if _, err := p.Resume(bounded(t), ref); !errors.Is(err, ErrUnsupported) {
					t.Fatal(err)
				}
				if p.Capabilities().Resume {
					t.Fatal("load advertised as execution resume")
				}
			} else if err == nil {
				t.Fatal("invalid load accepted")
			}
		})
	}
}

func TestConcurrentIndependentSessionsAndRegistry(t *testing.T) {
	p, captured, request := fixture(t, "echo", nil)
	registry := providers.NewRegistry()
	if err := registry.Register(p); err != nil {
		t.Fatal(err)
	}
	resolved, err := registry.Get(request.Task.Provider)
	if err != nil || resolved != p {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for _, id := range []domain.SessionID{"one", "two", "three", "four"} {
		wg.Add(1)
		go func(id domain.SessionID) {
			defer wg.Done()
			r := request
			r.SessionID = id
			r.Task.Description = string(id) + "-session-text"
			ref, err := p.Start(bounded(t), r)
			if err != nil {
				t.Error(err)
				return
			}
			if err := p.Wait(bounded(t), ref); err != nil {
				t.Error(err)
			}
			if err := p.Close(bounded(t), ref); err != nil {
				t.Error(err)
			}
		}(id)
	}
	wg.Wait()
	for _, event := range captured.snapshot() {
		for _, id := range []string{"one", "two", "three", "four"} {
			if strings.Contains(string(event.Payload), id+"-session-text") && string(event.SessionID) != id {
				t.Fatal("cross-session prompt output leak")
			}
		}
	}

	if _, err := p.Start(bounded(t), request); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Start(bounded(t), request); !errors.Is(err, ErrDuplicateSession) {
		t.Fatal(err)
	}
}

func TestConfigurationUnknownSessionAndStderr(t *testing.T) {
	p, captured, request := fixture(t, "stderr-flood", func(c *Config) { c.CaptureStderr = true })
	if err := p.Wait(bounded(t), ports.SessionRef{SessionID: "missing"}); !errors.Is(err, ErrUnknownSession) {
		t.Fatal(err)
	}
	ref, err := p.Start(bounded(t), request)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Wait(bounded(t), ref); err != nil {
		t.Fatal(err)
	}
	info, _ := p.Inspect(ref)
	if info.StderrBytes < 100000 {
		t.Fatal("stderr was not drained")
	}
	if len(info.StderrTail) > 8192 || !strings.Contains(string(info.StderrTail), "SECRET-STDERR") {
		t.Fatal("bounded opt-in diagnostics missing")
	}
	rawEvents, _ := json.Marshal(captured.snapshot())
	rawSnapshot, _ := json.Marshal(info)
	if strings.Contains(string(rawEvents), "SECRET-STDERR") || strings.Contains(string(rawSnapshot), "SECRET-STDERR") {
		t.Fatal("raw diagnostic tail exposed through JSON/events")
	}

	ref.NativeProviderSessionID = "wrong"
	if err := p.Wait(bounded(t), ref); !errors.Is(err, ErrUnknownSession) {
		t.Fatal(err)
	}
	cfg := p.config
	cfg.Executable = filepath.Join(t.TempDir(), "missing")
	if _, err := NewProvider(cfg); err == nil {
		t.Fatal("missing executable accepted")
	}
}

func TestUsageHandlesBothCacheConventions(t *testing.T) {
	want := domain.TokenUsage{InputTokens: 1000, CachedInputTokens: 700, CacheWriteInputTokens: 100, OutputTokens: 50, ReasoningOutputTokens: 20}
	for _, test := range []struct {
		name, usage string
		want        *domain.TokenUsage
	}{
		{"input excludes cache", `{"totalTokens":1050,"inputTokens":200,"cachedReadTokens":700,"cachedWriteTokens":100,"outputTokens":50,"thoughtTokens":20}`, &want},
		{"input includes cache", `{"totalTokens":1050,"inputTokens":1000,"cachedReadTokens":700,"cachedWriteTokens":100,"outputTokens":50,"thoughtTokens":20}`, &want},
		{"not reported", "", nil},
		{"null", "null", nil},
		{"wrong type", `"many"`, nil},
		{"inconsistent", `{"totalTokens":10,"outputTokens":50}`, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			p, _, request := fixture(t, "", func(c *Config) { c.Environment["ORCH_ACP_USAGE"] = test.usage })
			ref, err := p.Start(bounded(t), request)
			if err != nil {
				t.Fatal(err)
			}
			// Unusable usage data must not turn a successful task into a failure.
			if err := p.Wait(bounded(t), ref); err != nil {
				t.Fatal(err)
			}
			got, found := p.Usage(ref)
			if found != (test.want != nil) || found && got != *test.want {
				t.Fatalf("Usage() = %+v, %v; want %+v", got, found, test.want)
			}
		})
	}
}

func TestModelSelection(t *testing.T) {
	for _, test := range []struct {
		name, mode, model string
		wantModel         string
	}{
		{"switches model", "models", "cheap", "cheap"},
		{"already selected", "models", "strong", "strong"},
		{"no preference", "models", "", "strong"},
		{"task overrides configuration", "models", "task:cheap", "cheap"},
		{"not offered", "models", "imaginary", ""},
		{"agent ignores change", "models-ignored", "cheap", ""},
		{"agent has no selector", "", "cheap", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			p, out, request := fixture(t, test.mode, func(c *Config) { c.Model = strings.TrimPrefix(test.model, "task:") })
			if strings.HasPrefix(test.model, "task:") {
				p.config.Model, request.Task.Model = "strong", p.config.Model
			}
			ref, err := p.Start(bounded(t), request)
			if test.wantModel == "" {
				var startup *ports.ProviderStartupError
				if !errors.As(err, &startup) || startup.Category != "model_unavailable" {
					t.Fatalf("Start() error = %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := p.Wait(bounded(t), ref); err != nil {
				t.Fatal(err)
			}
			events, _ := json.Marshal(out.snapshot())
			if !strings.Contains(string(events), "ran on "+test.wantModel) {
				t.Fatalf("turn did not run on %q", test.wantModel)
			}
		})
	}
}
