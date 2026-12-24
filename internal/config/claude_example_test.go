package config

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
)

func TestClaudeExampleUsesGenericACPV1Explicitly(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "configs", "claude-acp.example.json"))
	if err != nil {
		t.Fatal(err)
	}
	lookup := func(key string) (string, bool) {
		switch key {
		case EnvACPConfig:
			return string(raw), true
		case EnvEnabledProviders:
			return "codex,claude", true
		default:
			return "", false
		}
	}
	cfg, err := LoadFromLookup(lookup)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ACP == nil || cfg.ACP.Name != domain.AgentProvider("claude") || len(cfg.ACP.Args) != 0 || cfg.ACP.Environment["CLAUDE_AGENT_ACP_PROTOCOL"] != "v1" || cfg.ACP.AuthMethodID != "" {
		t.Fatalf("incorrect generic v1 configuration: %+v", cfg.ACP)
	}
	if !reflect.DeepEqual(cfg.EnabledProviders, []domain.AgentProvider{domain.ProviderCodex, "claude"}) {
		t.Fatal("Codex selection changed")
	}
	if _, err := LoadFromLookup(func(key string) (string, bool) {
		if key == EnvACPConfig {
			return string(raw), true
		}
		return "", false
	}); err == nil {
		t.Fatal("Claude was enabled implicitly")
	}
}
