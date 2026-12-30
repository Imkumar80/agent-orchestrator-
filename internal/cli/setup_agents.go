package cli

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/Imkumar80/agent-orchestrator-/internal/config"
	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
	"github.com/Imkumar80/agent-orchestrator-/internal/providers/readiness"
)

const installHelp = `No usable agent is configured, so no objective could start. Install one, sign in with its own program, then run setup again:
  Codex:  npm install -g @openai/codex, then: codex login
  Claude: npm install -g @agentclientprotocol/claude-agent-acp, then: claude-agent-acp --cli auth login`

const policyHelp = `Permissions for this agent:
  allow_edits  approve edits of single files inside the task's folder; refuse shell commands and everything else
  deny         refuse every request; most agents then cannot change any file
Your own review and 'accept' stay necessary with both.`

// claudeBridge finds the program that connects Claude. npm installs a shell shim
// on Windows, which cannot be supervised, so Node.js is started directly.
func claudeBridge(name string) (executable string, args []string, err error) {
	path, err := exec.LookPath(name)
	if err != nil {
		return "", nil, err
	}
	if path, err = filepath.Abs(path); err != nil {
		return "", nil, err
	}
	if extension := strings.ToLower(filepath.Ext(path)); runtime.GOOS != "windows" || extension != ".cmd" && extension != ".bat" {
		return path, nil, nil
	}
	folder, entry := filepath.Dir(path), filepath.Join("@agentclientprotocol", "claude-agent-acp", "dist", "index.js")
	for _, script := range []string{filepath.Join(folder, "node_modules", entry), filepath.Join(folder, "..", entry)} {
		if _, err := os.Stat(script); err == nil {
			node, err := exec.LookPath("node")
			if err != nil {
				return "", nil, fmt.Errorf("the Claude bridge needs Node.js: %w", err)
			}
			node, err = filepath.Abs(node)
			return node, []string{filepath.Clean(script)}, err
		}
	}
	return "", nil, fmt.Errorf("%s does not belong to an npm installation of claude-agent-acp", path)
}

// newProvider is the configuration that setup starts from for a new agent.
func newProvider(name domain.AgentProvider, acp bool) config.ProviderProfile {
	v := config.ProviderProfile{Name: name, Executable: string(name)}
	if !acp {
		return v
	}
	v.ACP = &config.ACPProcess{Name: name, StartupTimeout: "60s", ShutdownTimeout: "15s", DrainTimeout: "5s"}
	switch name {
	case domain.ProviderCodex:
		v.Executable = "codex-acp"
	case domain.ProviderClaude:
		v.Executable = "claude-agent-acp"
		// Without a mode, Claude may choose one that asks for no permissions.
		v.ACP.Runtime, v.ACP.Login, v.ACP.Mode = "claude-agent-acp", "claude", "default"
		v.ACP.Environment = map[string]string{"CLAUDE_AGENT_ACP_PROTOCOL": "v1"}
		if native, err := exec.LookPath("claude"); err == nil && (runtime.GOOS != "windows" || strings.EqualFold(filepath.Ext(native), ".exe")) {
			if native, err = filepath.Abs(native); err == nil {
				v.ACP.Environment["CLAUDE_CODE_EXECUTABLE"] = native
			}
		}
	}
	return v
}

// detectAgents looks for Codex and Claude without calling a model, and returns
// the one to offer first: one that is signed in, or else one that is installed.
func (r Runner) detectAgents(ctx context.Context, p config.Profile) string {
	usable, installed := "", ""
	fmt.Fprintln(r.Out, "\nLooking for installed agents. No model is called.")
	for _, name := range []domain.AgentProvider{domain.ProviderCodex, domain.ProviderClaude} {
		v := newProvider(name, name == domain.ProviderClaude)
		found := false
		if name == domain.ProviderClaude {
			var err error
			if v.Executable, v.ACP.Args, err = claudeBridge(v.Executable); err == nil {
				v.ACP.Executable, found = v.Executable, true
			}
		} else if _, err := exec.LookPath(v.Executable); err == nil {
			found = true
		}
		if !found {
			text := "not found"
			if _, err := exec.LookPath("claude"); err == nil && name == domain.ProviderClaude {
				text = "the claude program is installed, but not the bridge that connects it: npm install -g @agentclientprotocol/claude-agent-acp"
			}
			fmt.Fprintf(r.Out, "  %-7s %s\n", name, text)
			continue
		}
		v.Enabled = true
		p.Providers = []config.ProviderProfile{v}
		state := readiness.Provider{}
		if cfg, err := profileConfig(p); err == nil {
			state = readiness.CheckProvider(ctx, cfg, name, true)
		}
		login, _ := word(state.Authentication.State)
		if login == "OK" {
			login = "signed in"
		}
		fmt.Fprintf(r.Out, "  %-7s installed, login: %s\n", name, strings.ToLower(login))
		if installed == "" {
			installed = string(name)
		}
		if state.CanSubmit && usable == "" {
			usable = string(name)
		}
	}
	if usable != "" {
		return usable
	}
	return installed
}

// unusable names the first enabled agent whose program is missing. The server
// would not start with it.
func unusable(p config.Profile) string {
	for _, v := range p.Providers {
		if v.Enabled {
			if _, err := exec.LookPath(v.Executable); err != nil {
				return string(v.Name)
			}
		}
	}
	return ""
}

func enabled(p config.Profile) (names []string) {
	for _, v := range p.Providers {
		if v.Enabled {
			names = append(names, string(v.Name))
		}
	}
	return names
}
