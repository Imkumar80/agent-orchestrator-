package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
)

const EnvConfigFile = "ORCHESTRATOR_CONFIG"
const EnvWorkspace = "ORCHESTRATOR_WORKSPACE"

// Profile contains deployment settings, never credentials. Authentication remains
// owned by each provider's supported login mechanism.
type Profile struct {
	Version   int               `json:"version"`
	Workspace string            `json:"workspace"`
	Address   string            `json:"address"`
	Database  string            `json:"database"`
	Providers []ProviderProfile `json:"providers"`
}
type ProviderProfile struct {
	Name       domain.AgentProvider `json:"name"`
	Enabled    bool                 `json:"enabled"`
	Executable string               `json:"executable"`
	ACP        *ACPProcess          `json:"acp,omitempty"`
	// ClaudeCLI may name the native Claude executable bundled with an ACP adapter.
	ClaudeCLI string `json:"claude_cli,omitempty"`
}

func DefaultProfilePath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "agent-orchestrator", "config.json"), nil
}
func ReadProfile(path string) (Profile, error) {
	var p Profile
	f, err := os.Open(path)
	if err != nil {
		return p, err
	}
	defer f.Close()
	d := json.NewDecoder(io.LimitReader(f, 1<<20))
	d.DisallowUnknownFields()
	if err = d.Decode(&p); err != nil {
		return p, errors.New("invalid setup profile JSON")
	}
	if d.Decode(new(any)) != io.EOF {
		return p, errors.New("profile must contain one JSON object")
	}
	return p, p.Validate()
}
func (p Profile) Validate() error {
	if p.Version != 1 {
		return errors.New("unsupported setup profile version")
	}
	if !filepath.IsAbs(p.Workspace) || !filepath.IsAbs(p.Database) {
		return errors.New("workspace and database must be absolute paths")
	}
	host, port, err := net.SplitHostPort(p.Address)
	number, portErr := strconv.Atoi(port)
	if err != nil || portErr != nil || number < 1 || number > 65535 {
		return errors.New("daemon address must be host:port")
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return errors.New("setup requires a numeric loopback address")
	}
	seen := map[domain.AgentProvider]bool{}
	for _, v := range p.Providers {
		if err := v.Name.Validate(); err != nil {
			return err
		}
		if seen[v.Name] {
			return errors.New("duplicate profile provider")
		}
		seen[v.Name] = true
		if v.Executable == "" {
			return errors.New("provider executable is required")
		}
		if v.Name != domain.ProviderCodex || v.ACP != nil {
			if v.ACP == nil || v.ACP.Name != v.Name || v.ACP.Executable != v.Executable {
				return errors.New("ACP profile identity does not match provider")
			}
			raw, _ := json.Marshal(v.ACP)
			if _, err := parseACP(string(raw), []domain.AgentProvider{v.Name}); err != nil {
				return err
			}
		}
	}
	return nil
}

// SaveProfile writes a private replacement only after the caller's confirmation.
// A failed replacement leaves the previous profile intact.
func SaveProfile(path string, p Profile) error {
	if err := p.Validate(); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".setup-*.json")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(append(data, '\n'))
	}
	if err == nil {
		err = f.Sync()
	}
	err = errors.Join(err, f.Close())
	if err != nil {
		return err
	}
	return os.Rename(name, path)
}

// ProfileLookup preserves environment precedence. Explicit missing profiles fail;
// a missing default profile preserves the original environment-only deployment.
func ProfileLookup(lookup func(string) (string, bool)) (func(string) (string, bool), *Profile, error) {
	if lookup == nil {
		return nil, nil, errors.New("configuration environment lookup is nil")
	}
	path, explicit := lookup(EnvConfigFile)
	if !explicit {
		// Use the injected environment for deterministic embedding/tests as well
		// as normal CLI use; never accidentally load a different user's profile.
		base := ""
		if runtime.GOOS == "windows" {
			base, _ = lookup("APPDATA")
		} else {
			base, _ = lookup("XDG_CONFIG_HOME")
			if base == "" {
				if home, ok := lookup("HOME"); ok {
					base = filepath.Join(home, ".config")
				}
			}
		}
		if base == "" {
			return lookup, nil, nil
		}
		path = filepath.Join(base, "agent-orchestrator", "config.json")
	}
	p, err := ReadProfile(path)
	if errors.Is(err, os.ErrNotExist) && !explicit {
		return lookup, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("read setup profile: %w", err)
	}
	values := map[string]string{EnvHTTPAddress: p.Address, EnvDatabasePath: p.Database, EnvWorkspace: p.Workspace}
	names := []string{}
	definitions := []ACPProcess{}
	for _, v := range p.Providers {
		if v.Enabled {
			names = append(names, string(v.Name))
		}
	}
	effective := strings.Join(names, ",")
	if override, ok := lookup(EnvEnabledProviders); ok {
		effective = override
	}
	selected := map[string]bool{}
	for _, name := range strings.Split(effective, ",") {
		selected[strings.ToLower(strings.TrimSpace(name))] = true
	}
	for _, v := range p.Providers {
		if !selected[string(v.Name)] {
			continue
		}
		if v.ACP == nil {
			values[EnvCodexExecutable] = v.Executable
		} else {
			definitions = append(definitions, *v.ACP)
		}
	}
	values[EnvEnabledProviders] = strings.Join(names, ",")
	if len(definitions) > 0 {
		raw, _ := json.Marshal(definitions)
		values[EnvACPConfig] = string(raw)
	}
	return func(key string) (string, bool) {
		if v, ok := lookup(key); ok {
			return v, true
		}
		v, ok := values[key]
		return v, ok
	}, &p, nil
}

// Identity matches a daemon to deployment settings without returning paths or environment values.
func (c Config) Identity() string {
	database, _ := filepath.Abs(c.SQLitePath)
	workspace := ""
	if c.Workspace != "" {
		workspace, _ = filepath.Abs(c.Workspace)
	}
	b, _ := json.Marshal(struct {
		Config    Config
		Database  string
		Workspace string
	}{c, database, workspace})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
