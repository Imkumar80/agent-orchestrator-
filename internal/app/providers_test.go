package app

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	protocol "github.com/Imkumar80/agent-orchestrator-/internal/acp"
	"github.com/Imkumar80/agent-orchestrator-/internal/cli/client"
	"github.com/Imkumar80/agent-orchestrator-/internal/config"
	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
	"github.com/Imkumar80/agent-orchestrator-/internal/events"
	"github.com/Imkumar80/agent-orchestrator-/internal/ports"
	acpprovider "github.com/Imkumar80/agent-orchestrator-/internal/providers/acp"
	"github.com/Imkumar80/agent-orchestrator-/internal/providers/codex"
)

func TestConfiguredGenericACPIsOptIn(t *testing.T) {
	b, err := events.NewBroker(events.Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Shutdown()
	if _, err := configuredProvider(config.Config{}, domain.ProviderOpenCode, b); err == nil {
		t.Fatal("placeholder enabled without explicit adapter configuration")
	}
	cfg := config.Config{ACP: &config.ACPProcess{Name: domain.ProviderOpenCode, Executable: os.Args[0]}}
	p, err := configuredProvider(cfg, domain.ProviderOpenCode, b)
	if err != nil || p.Name() != domain.ProviderOpenCode {
		t.Fatal(err)
	}
	if p.Capabilities().Resume || p.Capabilities().InteractiveExecution {
		t.Fatal("unsupported capabilities advertised")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := p.Subscribe(ctx, ports.SessionRef{SessionID: "missing"}); !errors.Is(err, context.Canceled) {
		t.Fatal("context cancellation ignored")
	}
}

// Minimal controlled ACP peer for composition testing, not an installed agent.
func TestConfiguredACPAgent(t *testing.T) {
	if os.Getenv("ORCH_COMPOSITION_AGENT") != "1" {
		return
	}
	scan := bufio.NewScanner(os.Stdin)
	out := json.NewEncoder(os.Stdout)
	for scan.Scan() {
		var req struct {
			ID     json.RawMessage
			Method string
		}
		if json.Unmarshal(scan.Bytes(), &req) != nil {
			os.Exit(2)
		}
		var result any
		switch req.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": 1}
		case "session/new":
			result = map[string]any{"sessionId": "composition-native"}
			if os.Getenv("ORCH_COMPOSITION_ECHO") == "1" {
				result = map[string]any{"sessionId": os.Args[len(os.Args)-1] + "|" + os.Getenv("ORCH_OWN") + "|" + os.Getenv("OPENAI_API_KEY")}
			}
		case "session/prompt":
			result = map[string]any{"stopReason": "end_turn"}
		default:
			os.Exit(3)
		}
		if err := out.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result}); err != nil {
			os.Exit(4)
		}
	}
	os.Exit(0)
}

func TestConfiguredACPThroughHTTPComposition(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	_ = listener.Close()
	database := filepath.Join(t.TempDir(), "app.db")
	definition, _ := json.Marshal(config.ACPProcess{Name: domain.ProviderOpenCode, Executable: os.Args[0], Args: []string{"-test.run=^TestConfiguredACPAgent$"}, Environment: map[string]string{"ORCH_COMPOSITION_AGENT": "1", "GORACE": "atexit_sleep_ms=0"}, StartupTimeout: "2s", ShutdownTimeout: "100ms", DrainTimeout: "100ms"})
	for key, value := range map[string]string{config.EnvHTTPAddress: address, config.EnvDatabasePath: database, config.EnvEnabledProviders: "opencode", config.EnvMemoryEnabled: "false", config.EnvACPConfig: string(definition)} {
		t.Setenv(key, value)
	}
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx) }()
	t.Cleanup(func() {
		stop()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			t.Error("application shutdown timed out")
		}
	})
	api, err := client.New("http://" + address)
	if err != nil {
		t.Fatal(err)
	}
	deadline, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		if health, err := api.Health(deadline); err == nil && health.Status == "ok" {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("composition startup failed: %v", err)
		case <-deadline.Done():
			t.Fatal("HTTP readiness timeout")
		case <-tick.C:
		}
	}
	response, err := api.CreateTask(deadline, domain.Task{ID: "composed-task", Description: "controlled ACP composition task", Provider: domain.ProviderOpenCode, WorkingDirectory: t.TempDir(), CreatedAt: time.Now().UTC()})
	if err != nil || !response.Accepted {
		t.Fatalf("task submission failed: %v", err)
	}
	for {
		stored, err := api.GetSession(deadline, response.Session.ID)
		if err != nil {
			t.Fatal(err)
		}
		if stored.Status.Terminal() {
			if stored.Status != domain.SessionCompleted || stored.NativeProviderSessionID != "composition-native" {
				t.Fatalf("stored outcome=%+v", stored)
			}
			break
		}
		select {
		case <-deadline.Done():
			t.Fatal("persisted completion timeout")
		case <-tick.C:
		}
	}
}

func TestCodexUsesACPOnlyWhenConfigured(t *testing.T) {
	b, err := events.NewBroker(events.Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Shutdown()
	builtIn, err := configuredProvider(config.Config{CodexExecutable: os.Args[0]}, domain.ProviderCodex, b)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := builtIn.(*codex.Provider); !ok {
		t.Fatalf("default Codex adapter = %T", builtIn)
	}
	viaACP, err := configuredProvider(config.Config{ACPProviders: []config.ACPProcess{{Name: domain.ProviderCodex, Executable: os.Args[0]}}}, domain.ProviderCodex, b)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := viaACP.(*acpprovider.Provider); !ok || viaACP.Name() != domain.ProviderCodex {
		t.Fatalf("configured Codex adapter = %T", viaACP)
	}
}

func TestEachRuntimeGetsItsOwnLaunchSettings(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "key")
	withLogin := func(c config.ACPProcess, login string) config.ACPProcess { c.Login = login; return c }
	b, err := events.NewBroker(events.Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Shutdown()
	definition := func(name domain.AgentProvider, runtime, own string) config.ACPProcess {
		return config.ACPProcess{Name: name, Runtime: runtime, Executable: os.Args[0], Args: []string{"-test.run=^TestConfiguredACPAgent$", "--", own}, StartupTimeout: "10s", Environment: map[string]string{"ORCH_COMPOSITION_AGENT": "1", "ORCH_COMPOSITION_ECHO": "1", "ORCH_OWN": own, "GORACE": "atexit_sleep_ms=0"}}
	}
	for _, test := range []struct {
		definitions []config.ACPProcess
		want        map[domain.AgentProvider]string
	}{
		{[]config.ACPProcess{definition("codex", "", "one"), definition("hermes", "example", "two")}, map[domain.AgentProvider]string{"codex": "one|one|key", "hermes": "two|two|"}},
		// Another program under the name codex must not get the Codex login.
		{[]config.ACPProcess{definition("codex", "example", "three")}, map[domain.AgentProvider]string{"codex": "three|three|"}},
		// A name or runtime that merely looks like Codex implies nothing; only login does.
		{[]config.ACPProcess{definition("codex-2", "codex-acp", "four"), withLogin(definition("my-agent", "", "five"), "codex"), withLogin(definition("other", "", "six"), "claude"), withLogin(definition("codex", "", "seven"), "none")},
			map[domain.AgentProvider]string{"codex-2": "four|four|", "my-agent": "five|five|key", "other": "six|six|", "codex": "seven|seven|"}},
	} {
		for name, want := range test.want {
			p, err := configuredProvider(config.Config{ACPProviders: test.definitions}, name, b)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			ref, err := p.Start(ctx, ports.StartRequest{SessionID: "s", Task: domain.Task{ID: "t", Description: "d", Provider: name, WorkingDirectory: t.TempDir(), CreatedAt: time.Now().UTC()}})
			if err != nil {
				t.Fatal(err)
			}
			if err := p.(ports.AgentExecutionWaiter).Wait(ctx, ref); err != nil {
				t.Error(err)
			}
			if ref.NativeProviderSessionID != want {
				t.Errorf("%s was launched with %q, want %q", name, ref.NativeProviderSessionID, want)
			}
		}
	}
}

// The composition agent offers no thinking levels, so a passed-on level is refused.
func TestConfiguredThinkingLevelReachesTheAgent(t *testing.T) {
	b, err := events.NewBroker(events.Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Shutdown()
	cfg := config.Config{ACP: &config.ACPProcess{Name: "antigravity", Executable: os.Args[0], Args: []string{"-test.run=^TestConfiguredACPAgent$"}, Environment: map[string]string{"ORCH_COMPOSITION_AGENT": "1", "GORACE": "atexit_sleep_ms=0"}, ThinkingLevel: "low"}}
	p, err := configuredProvider(cfg, "antigravity", b)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err = p.Start(ctx, ports.StartRequest{SessionID: "s", Task: domain.Task{ID: "t", Description: "d", Provider: "antigravity", WorkingDirectory: t.TempDir(), CreatedAt: time.Now()}})
	if !errors.Is(err, protocol.ErrThinkingLevelUnavailable) {
		t.Fatalf("Start() error = %v", err)
	}
}
