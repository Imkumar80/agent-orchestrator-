package config

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
)

// This tests the deployable configuration contract, not a real OpenCode CLI.
// Controlled ACP/process/composition tests cover the existing execution wiring.
func TestOpenCodeExampleUsesExplicitGenericACPConfiguration(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "configs", "opencode-acp.example.json"))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFromLookup(func(key string) (string, bool) {
		switch key {
		case EnvACPConfig:
			return string(raw), true
		case EnvEnabledProviders:
			return "codex,opencode", true
		default:
			return "", false
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ACP == nil || cfg.ACP.Name != domain.ProviderOpenCode || cfg.ACP.Executable == "" || !reflect.DeepEqual(cfg.ACP.Args, []string{"acp"}) {
		t.Fatalf("example does not bind the generic ACP entry point: %+v", cfg.ACP)
	}
	if cfg.ACP.AuthMethodID != "" || cfg.ACP.LoadSessionID != "" || len(cfg.ACP.Environment) != 0 || cfg.ACP.Directory != "" {
		t.Fatal("example must not authenticate, load history, or override environment/workspace implicitly")
	}
	if !reflect.DeepEqual(cfg.EnabledProviders, []domain.AgentProvider{domain.ProviderCodex, domain.ProviderOpenCode}) {
		t.Fatal("enabling OpenCode replaced Codex")
	}
	if _, err := LoadFromLookup(func(key string) (string, bool) {
		if key == EnvACPConfig {
			return string(raw), true
		}
		return "", false
	}); err == nil {
		t.Fatal("example silently enabled OpenCode without explicit provider selection")
	}
	defaults, err := LoadFromLookup(func(string) (string, bool) { return "", false })
	if err != nil || defaults.ACP != nil || !reflect.DeepEqual(defaults.EnabledProviders, []domain.AgentProvider{domain.ProviderCodex}) {
		t.Fatalf("default provider behavior changed: %+v err=%v", defaults, err)
	}
}
