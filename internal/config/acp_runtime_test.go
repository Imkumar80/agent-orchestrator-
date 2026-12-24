package config

import (
	"reflect"
	"testing"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
)

func loadACP(enabled, definition string) (Config, error) {
	values := map[string]string{EnvACPConfig: definition, EnvEnabledProviders: enabled}
	return LoadFromLookup(func(key string) (string, bool) { value, ok := values[key]; return value, ok })
}

func TestSeveralACPRuntimes(t *testing.T) {
	cfg, err := loadACP("codex,hermes,opencode", `[
		{"name":"codex","executable":"node","args":["C:/tools/codex-acp/dist/index.js"]},
		{"name":"hermes","runtime":"example-agent","transport":"stdio","executable":"C:/tools/example.exe","args":["--stdio","a b"],"environment":{"A":"1"},"mode":"ask"}
	]`)
	if err != nil {
		t.Fatal(err)
	}
	first, second := cfg.ACPDefinition(domain.ProviderCodex), cfg.ACPDefinition(domain.ProviderHermes)
	// A definition written before runtime and transport existed keeps its meaning.
	if !reflect.DeepEqual(*first, ACPProcess{Name: "codex", Executable: "node", Args: []string{"C:/tools/codex-acp/dist/index.js"}}) || first.LoginProvider() != domain.ProviderCodex {
		t.Errorf("codex: %+v", first)
	}
	if second.Runtime != "example-agent" || !reflect.DeepEqual(second.Args, []string{"--stdio", "a b"}) || second.Environment["A"] != "1" || second.Mode != "ask" {
		t.Errorf("hermes: %+v", second)
	}
	if cfg.ACPDefinition(domain.ProviderOpenCode) != nil {
		t.Error("a definition was invented")
	}
}

func TestLoginBelongsToTheRuntimeNotTheProviderName(t *testing.T) {
	for _, test := range []struct{ name, runtime, want string }{
		{"codex", "", "codex"}, {"codex", "codex-acp", "codex"}, {"codex", "other", ""}, {"codex", "claude-agent-acp", ""},
		{"claude", "claude-agent-acp", "claude"}, {"claude", "other", ""}, {"hermes", "codex-acp", ""},
	} {
		cfg := Config{ACPProviders: []ACPProcess{{Name: domain.AgentProvider(test.name), Runtime: test.runtime}}}
		if got := cfg.LoginProvider(domain.AgentProvider(test.name)); string(got) != test.want {
			t.Errorf("%s running %q uses the login of %q", test.name, test.runtime, got)
		}
	}
	if (Config{}).LoginProvider(domain.ProviderCodex) != domain.ProviderCodex {
		t.Error("the built-in Codex adapter lost its login")
	}
}

func TestInvalidRuntimeSettings(t *testing.T) {
	for _, extra := range []string{`"transport":"http"`, `"transport":"STDIO"`, `"runtime":"a b"`, `"runtime":"-x"`, `"runtime":"a\u001b[2J"`, `"startup_timeout":"-1s"`, `"flags":["x"]`} {
		if _, err := loadACP("codex", `{"name":"codex","executable":"agent",`+extra+`}`); err == nil {
			t.Errorf("accepted %s", extra)
		}
	}
	if _, err := loadACP("codex", `[{"name":"codex","executable":"a"},{"name":"codex","executable":"b"}]`); err == nil {
		t.Error("accepted two runtimes under one name")
	}
}
