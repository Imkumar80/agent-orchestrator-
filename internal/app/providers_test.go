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
