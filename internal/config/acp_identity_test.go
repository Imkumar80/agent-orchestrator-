package config

import (
	"strings"
	"testing"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
)

func TestCustomAgentIdentity(t *testing.T) {
	cfg, err := loadACP("codex, My-Agent", `{"name":"MY-agent","display_name":"My Agent é","runtime":"some-tool","login":"claude","executable":"x"}`)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.EnabledProviders[1] != "my-agent" || cfg.ACP.Name != "my-agent" || cfg.ACP.DisplayName != "My Agent é" || cfg.LoginProvider("my-agent") != domain.ProviderClaude {
		t.Errorf("%+v %+v", cfg.EnabledProviders, cfg.ACP)
	}
	for _, test := range []struct{ name, runtime, login, want string }{
		{"gemini", "", "", ""}, {"codex-2", "codex-acp", "", ""}, {"openai", "", "", ""}, {"claude", "", "none", ""},
		{"codex", "other", "", ""}, {"codex", "other", "codex", "codex"}, {"opencode", "", "", ""}, {"hermes", "claude-agent-acp", "", ""},
	} {
		got := ACPProcess{Name: domain.AgentProvider(test.name), Runtime: test.runtime, Login: test.login}.LoginProvider()
		if string(got) != test.want {
			t.Errorf("%+v uses login %q", test, got)
		}
	}
}

func TestAmbiguousIdentitiesAreRejected(t *testing.T) {
	for _, test := range []struct{ enabled, definition string }{
		{"codex,my-agent,MY-AGENT", `{"name":"my-agent","executable":"x"}`},
		{"my-agent", `[{"name":"my-agent","executable":"x"},{"name":"My-Agent","executable":"y"}]`},
		{"my_agent", `{"name":"my_agent","executable":"x"}`},
		{"my-agent", `{"name":"other","executable":"x"}`},
		{"my-agent", `{"name":"my-agent","executable":"x","login":"my-agent"}`},
		{"my-agent", `{"name":"my-agent","executable":"x","login":"Codex"}`},
		{"my-agent", `{"name":"my-agent","executable":"x","display_name":" codex"}`},
		{"my-agent", `{"name":"my-agent","executable":"x","display_name":"a\u202eb"}`},
		{"my-agent", `{"name":"my-agent","executable":"x","display_name":"` + strings.Repeat("a", 61) + `"}`},
	} {
		if _, err := loadACP(test.enabled, test.definition); err == nil {
			t.Errorf("accepted %+v", test)
		}
	}
}
