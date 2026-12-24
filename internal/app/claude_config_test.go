package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Imkumar80/agent-orchestrator-/internal/config"
	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
	"github.com/Imkumar80/agent-orchestrator-/internal/events"
	"github.com/Imkumar80/agent-orchestrator-/internal/ports"
	"github.com/Imkumar80/agent-orchestrator-/internal/providers"
	"github.com/Imkumar80/agent-orchestrator-/internal/session"
	"github.com/Imkumar80/agent-orchestrator-/internal/storage/sqlite"
)

// Controlled agent evidence only: the real Claude adapter is tested separately
// using an explicitly opted-in harness outside normal test discovery.
func TestClaudeConfigurationUsesSharedAdapterAndPersistentIdentity(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "configs", "claude-acp.example.json"))
	if err != nil {
		t.Fatal(err)
	}
	var definition config.ACPProcess
	if err := json.Unmarshal(raw, &definition); err != nil {
		t.Fatal(err)
	}
	definition.Executable = os.Args[0]
	definition.Args = []string{"-test.run=^TestConfiguredACPAgent$"}
	definition.Model, definition.Mode = "", "" // The controlled agent offers neither.
	definition.Environment["ORCH_COMPOSITION_AGENT"] = "1"
	definition.Environment["GORACE"] = "atexit_sleep_ms=0"
	definition.StartupTimeout, definition.ShutdownTimeout, definition.DrainTimeout = "2s", "100ms", "100ms"
	raw, err = json.Marshal(definition)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadFromLookup(func(key string) (string, bool) {
		switch key {
		case config.EnvACPConfig:
			return string(raw), true
		case config.EnvEnabledProviders:
			return "codex,claude", true
		default:
			return "", false
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	broker, err := events.NewBroker(events.Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer broker.Shutdown()
	provider, err := configuredProvider(cfg, domain.ProviderClaude, broker)
	if err != nil {
		t.Fatal(err)
	}
	registry := providers.NewRegistry()
	if err := registry.Register(provider); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "claude-session.db")
	repo, err := sqlite.Open(context.Background(), sqlite.Config{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	manager, err := session.NewManager(repo, registry)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	task := domain.Task{ID: "claude-controlled-task", Description: "controlled task", Provider: domain.ProviderClaude, WorkingDirectory: t.TempDir(), CreatedAt: time.Now().UTC()}
	created, err := manager.Create(ctx, task)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := broker.Subscribe(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	started, err := manager.Start(ctx, created.ID, task)
	if err != nil {
		t.Fatal(err)
	}
	ref := ports.SessionRef{SessionID: started.ID, NativeProviderSessionID: started.NativeProviderSessionID}
	if err := provider.(ports.AgentExecutionWaiter).Wait(ctx, ref); err != nil {
		t.Fatal(err)
	}
	if err := provider.Close(ctx, ref); err != nil {
		t.Fatal(err)
	}
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		stored, err := repo.Get(ctx, created.ID)
		if err != nil {
			t.Fatal(err)
		}
		if stored.Status.Terminal() {
			if stored.Status != domain.SessionCompleted || stored.Provider != domain.ProviderClaude || stored.NativeProviderSessionID == "" || string(stored.ID) == stored.NativeProviderSessionID {
				t.Fatalf("incorrect Claude identity/outcome: %+v", stored)
			}
			break
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
			t.Fatal("terminal persistence timeout")
		}
	}
	terminals := 0
	for {
		select {
		case e, ok := <-stream:
			if !ok {
				t.Fatal("controlled stream ended unexpectedly")
			}
			if e.Terminal {
				terminals++
				if e.Type != "process.completed" {
					t.Fatal(e.Type)
				}
			}
		default:
			if terminals != 1 {
				t.Fatalf("terminal count=%d", terminals)
			}
			return
		}
	}
}
