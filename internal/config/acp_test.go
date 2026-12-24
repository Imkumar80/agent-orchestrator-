package config

import (
	"testing"
)

func TestACPConfigurationIsExplicitAndStrict(t *testing.T) {
	for _, test := range []struct {
		name, enabled, raw string
		valid              bool
	}{
		{"configured", "codex,opencode", `{"name":"opencode","executable":"agent.exe","args":["--stdio"],"startup_timeout":"5s"}`, true},
		{"not-enabled", "codex", `{"name":"opencode","executable":"agent.exe"}`, false},
		{"codex-over-acp", "codex", `{"name":"codex","executable":"agent.exe","model":"cheap"}`, true},
		{"unknown-name", "codex", `{"name":"acp","executable":"agent.exe"}`, false},
		{"no-executable", "opencode", `{"name":"opencode"}`, false},
		{"unknown-field", "opencode", `{"name":"opencode","executable":"agent.exe","approve_all":true}`, false},
		{"bad-timeout", "opencode", `{"name":"opencode","executable":"agent.exe","drain_timeout":"-1s"}`, false},
		{"extra-json", "opencode", `{"name":"opencode","executable":"agent.exe"} {}`, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg, err := LoadFromLookup(func(key string) (string, bool) {
				switch key {
				case EnvEnabledProviders:
					return test.enabled, true
				case EnvACPConfig:
					return test.raw, true
				}
				return "", false
			})
			if test.valid {
				if err != nil || cfg.ACP == nil || cfg.ACPDefinition(cfg.ACP.Name) == nil {
					t.Fatalf("ACP configuration not loaded: %v", err)
				}
			} else if err == nil {
				t.Fatal("unsafe configuration accepted")
			}
		})
	}
}
