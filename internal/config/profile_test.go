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

func TestProfileFolderPerSystem(t *testing.T) {
	const mac = "/Library/Application Support"
	for _, test := range []struct {
		name, system string
		env          map[string]string
		folder       string
		saves        bool // Setup refuses to save in the other cases.
	}{
		{"mac", "darwin", map[string]string{"HOME": "/Users/u"}, "/Users/u" + mac, true},
		{"mac ignores XDG", "darwin", map[string]string{"HOME": "/Users/u", "XDG_CONFIG_HOME": "/x"}, "/Users/u" + mac, true},
		{"mac without home", "darwin", nil, "", false},
		{"mac with empty home", "darwin", map[string]string{"HOME": ""}, "", false},
		{"windows", "windows", map[string]string{"APPDATA": "C:/Users/u/AppData/Roaming", "HOME": "/h", "XDG_CONFIG_HOME": "/x"}, "C:/Users/u/AppData/Roaming", true},
		{"windows without APPDATA", "windows", map[string]string{"HOME": "/h"}, "", false},
		{"windows with empty APPDATA", "windows", map[string]string{"APPDATA": ""}, "", false},
		{"linux", "linux", map[string]string{"HOME": "/home/u"}, "/home/u/.config", true},
		{"linux XDG", "linux", map[string]string{"HOME": "/home/u", "XDG_CONFIG_HOME": "/x"}, "/x", true},
		{"linux empty XDG", "linux", map[string]string{"HOME": "/home/u", "XDG_CONFIG_HOME": ""}, "/home/u/.config", true},
		{"linux relative XDG", "linux", map[string]string{"HOME": "/home/u", "XDG_CONFIG_HOME": "x"}, "x", false},
		{"linux empty home", "linux", map[string]string{"HOME": ""}, ".config", false},
		{"linux without home", "linux", nil, "", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			folder, err := profileFolder(test.system, func(k string) (string, bool) { v, ok := test.env[k]; return v, ok })
			if filepath.ToSlash(folder) != test.folder || (err == nil) != test.saves {
				t.Errorf("folder = %q, error = %v, want %q and saving allowed: %t", folder, err, test.folder, test.saves)
			}
		})
	}
}

// profileHome makes dir the user's home on every system.
func profileHome(dir string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		if k == "HOME" || k == "APPDATA" {
			return dir, true
		}
		return "", false
	}
}

func TestDefaultProfileIsReadWhereItIsSaved(t *testing.T) {
	dir := t.TempDir()
	for system, want := range map[string]string{
		"darwin":  "Library/Application Support/agent-orchestrator/config.json",
		"linux":   ".config/agent-orchestrator/config.json",
		"windows": "agent-orchestrator/config.json",
	} {
		path, err := defaultProfilePath(system, profileHome(dir))
		if err != nil || path != filepath.Join(dir, filepath.FromSlash(want)) {
			t.Fatalf("%s: path = %q, %v", system, path, err)
		}
		saved := Profile{Version: 1, Workspace: dir, Address: "127.0.0.1:8124", Database: filepath.Join(dir, system+".db")}
		if err := SaveProfile(path, saved); err != nil {
			t.Fatal(err)
		}
		_, read, err := profileLookup(system, profileHome(dir))
		if err != nil || read == nil || read.Database != saved.Database {
			t.Errorf("%s: read %+v, %v", system, read, err)
		}
		// An explicit path wins over that profile.
		other := filepath.Join(dir, system+"-other.json")
		saved.Database = filepath.Join(dir, "other.db")
		if err := SaveProfile(other, saved); err != nil {
			t.Fatal(err)
		}
		_, read, err = profileLookup(system, func(k string) (string, bool) {
			if k == EnvConfigFile {
				return other, true
			}
			return profileHome(dir)(k)
		})
		if err != nil || read == nil || read.Database != saved.Database {
			t.Errorf("%s: explicit path: read %+v, %v", system, read, err)
		}
	}
}
