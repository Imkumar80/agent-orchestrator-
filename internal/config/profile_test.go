package config

import (
	"encoding/json"
	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
	"os"
	"path/filepath"
	"testing"
)

func TestProfilePersistenceMultipleProvidersAndEnvironmentPrecedence(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	p := Profile{Version: 1, Workspace: dir, Address: "127.0.0.1:8123", Database: filepath.Join(dir, "sessions.db"), Providers: []ProviderProfile{{Name: domain.ProviderCodex, Enabled: true, Executable: "codex"}, {Name: domain.ProviderClaude, Enabled: true, Executable: "node", ACP: &ACPProcess{Name: domain.ProviderClaude, Executable: "node", Args: []string{"entry.js"}}}, {Name: domain.ProviderOpenCode, Enabled: true, Executable: "opencode", ACP: &ACPProcess{Name: domain.ProviderOpenCode, Executable: "opencode", Args: []string{"acp"}}}}}
	if err := SaveProfile(path, p); err != nil {
		t.Fatal(err)
	}
	if err := SaveProfile(path, p); err != nil {
		t.Fatal("replacement", err)
	}
	lookup, profile, err := ProfileLookup(func(k string) (string, bool) {
		switch k {
		case EnvConfigFile:
			return path, true
		case EnvHTTPAddress:
			return "127.0.0.1:9999", true
		}
		return "", false
	})
	if err != nil {
		t.Fatal(err)
	}
	c, err := LoadFromLookup(lookup)
	if err != nil {
		t.Fatal(err)
	}
	if c.HTTPAddress != "127.0.0.1:9999" || len(c.ACPProviders) != 2 || len(c.EnabledProviders) != 3 || profile.Workspace != dir {
		t.Fatalf("incorrect merged configuration: %+v", c)
	}
	lookup, _, err = ProfileLookup(func(k string) (string, bool) {
		switch k {
		case EnvConfigFile:
			return path, true
		case EnvEnabledProviders:
			return "codex", true
		}
		return "", false
	})
	if err != nil {
		t.Fatal(err)
	}
	onlyCodex, err := LoadFromLookup(lookup)
	if err != nil || len(onlyCodex.EnabledProviders) != 1 || onlyCodex.ACP != nil {
		t.Fatal("environment provider override retained disabled ACP defaults", err)
	}
	original, _ := os.ReadFile(path)
	p.Address = "0.0.0.0:8123"
	if SaveProfile(path, p) == nil {
		t.Fatal("public binding accepted")
	}
	after, _ := os.ReadFile(path)
	if string(original) != string(after) {
		t.Fatal("failed save replaced profile")
	}
}
func TestProfileRejectsMissingExplicitAndUnknownFields(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "missing.json")
	if _, _, err := ProfileLookup(func(k string) (string, bool) {
		if k == EnvConfigFile {
			return path, true
		}
		return "", false
	}); err == nil {
		t.Fatal("missing explicit file accepted")
	}
	data, _ := json.Marshal(map[string]any{"version": 1, "workspace": dir, "database": filepath.Join(dir, "db"), "address": "127.0.0.1:8080", "surprise": true})
	os.WriteFile(path, data, 0600)
	if _, err := ReadProfile(path); err == nil {
		t.Fatal("unknown field accepted")
	}
}

func TestProfileCanConnectCodexThroughACP(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "profile.json")
	bridge := filepath.Join(dir, "codex-acp")
	p := Profile{Version: 1, Workspace: dir, Address: "127.0.0.1:8123", Database: filepath.Join(dir, "sessions.db"), Providers: []ProviderProfile{{Name: domain.ProviderCodex, Enabled: true, Executable: bridge, ACP: &ACPProcess{Name: domain.ProviderCodex, Executable: bridge, Model: "cheap"}}}}
	if err := SaveProfile(path, p); err != nil {
		t.Fatal(err)
	}
	lookup, _, err := ProfileLookup(func(key string) (string, bool) { return path, key == EnvConfigFile })
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFromLookup(lookup)
	if err != nil {
		t.Fatal(err)
	}
	if d := cfg.ACPDefinition(domain.ProviderCodex); d == nil || d.Model != "cheap" || cfg.CodexExecutable != "" {
		t.Fatalf("definition = %+v, built-in executable = %q", d, cfg.CodexExecutable)
	}
}
