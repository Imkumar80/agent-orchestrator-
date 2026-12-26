package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
)

func TestAntigravityExample(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "configs", "antigravity-acp.example.json"))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFromLookup(func(key string) (string, bool) {
		switch key {
		case EnvACPConfig:
			return string(raw), true
		case EnvEnabledProviders:
			return "codex,antigravity", true
		}
		return "", false
	})
	if err != nil {
		t.Fatal(err)
	}
	c := cfg.ACP
	if c.Name != "antigravity" || c.DisplayName != "Google Antigravity" || c.Runtime != "antigravity" || c.Transport != "stdio" || c.Model != "gemini-4-hydrogen" || c.Mode != "default" || c.ThinkingLevel != "low" || c.PermissionPolicy != "deny" {
		t.Errorf("unexpected example: %+v", c)
	}
	if !strings.Contains(c.Instructions, "Do not run commands") {
		t.Errorf("the example does not say that commands are refused: %q", c.Instructions)
	}
	// No other login's variables, no sign-in started by the server, no secrets.
	if c.LoginProvider() != "" || c.AuthMethodID != "" || c.LoadSessionID != "" {
		t.Errorf("unexpected login settings: %+v", c)
	}
	for name := range c.Environment {
		if upper := strings.ToUpper(name); strings.Contains(upper, "KEY") || strings.Contains(upper, "TOKEN") || strings.Contains(upper, "SECRET") {
			t.Errorf("example sets %s", name)
		}
	}
	if !reflect.DeepEqual(cfg.EnabledProviders, []domain.AgentProvider{domain.ProviderCodex, "antigravity"}) || cfg.ACPDefinition(domain.ProviderCodex) != nil {
		t.Error("the example changed Codex")
	}
}

func TestThinkingLevelParsing(t *testing.T) {
	for level, valid := range map[string]bool{`"low"`: true, `"medium"`: true, `"high"`: true, `"xhigh"`: true, `""`: true, `" low"`: false, `"very high"`: false, `"low\n"`: false, `3`: false} {
		c, err := parseACP(`{"name":"codex","executable":"agent","thinking_level":`+level+`}`, []domain.AgentProvider{"codex"})
		if (err == nil) != valid {
			t.Errorf("%s: %v", level, err)
		}
		if valid && err == nil && `"`+c.ThinkingLevel+`"` != level {
			t.Errorf("%s became %q", level, c.ThinkingLevel)
		}
	}
	// Existing configurations keep their agent's default.
	for _, name := range []string{"codex", "claude", "opencode"} {
		raw, err := os.ReadFile(filepath.Join("..", "..", "configs", name+"-acp.example.json"))
		if err != nil {
			t.Fatal(err)
		}
		if c, err := parseACP(string(raw), []domain.AgentProvider{domain.AgentProvider(name)}); err != nil || c.ThinkingLevel != "" {
			t.Errorf("%s: %+v, %v", name, c, err)
		}
	}
}

func TestInstructionsLimit(t *testing.T) {
	for text, valid := range map[string]bool{"": true, strings.Repeat("a", 4000): true, strings.Repeat("a", 4001): false, `\u0000`: false} {
		_, err := parseACP(`{"name":"codex","executable":"agent","instructions":"`+text+`"}`, []domain.AgentProvider{"codex"})
		if (err == nil) != valid {
			t.Errorf("%d bytes: %v", len(text), err)
		}
	}
}
