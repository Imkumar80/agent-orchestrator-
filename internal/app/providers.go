package app

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	protocol "github.com/Imkumar80/agent-orchestrator-/internal/acp"
	"github.com/Imkumar80/agent-orchestrator-/internal/config"
	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
	"github.com/Imkumar80/agent-orchestrator-/internal/ports"
	acpprovider "github.com/Imkumar80/agent-orchestrator-/internal/providers/acp"
	"github.com/Imkumar80/agent-orchestrator-/internal/providers/codex"
)

func configuredProvider(cfg config.Config, name domain.AgentProvider, publisher ports.EventPublisher) (ports.AgentProvider, error) {
	c := cfg.ACPDefinition(name)
	if c == nil && name == domain.ProviderCodex {
		return codex.NewProvider(codex.Config{ExecutablePath: cfg.CodexExecutable, Model: cfg.CodexModel, GoCache: agentGoCache(), MaxOutputLine: cfg.MaxMessageBytes, PassEnvironment: cfg.AgentEnvironment, Publisher: publisher})
	}
	if c == nil {
		return nil, fmt.Errorf("provider %q is enabled but no adapter is configured", name)
	}
	var durations [4]time.Duration
	for i, value := range []string{c.StartupTimeout, c.ShutdownTimeout, c.DrainTimeout, c.EventTimeout} {
		if value != "" {
			parsed, err := time.ParseDuration(value)
			if err != nil {
				return nil, fmt.Errorf("invalid ACP timeout: %w", err)
			}
			durations[i] = parsed
		}
	}
	return acpprovider.NewProvider(acpprovider.Config{Name: name, Executable: c.Executable, Args: c.Args, Directory: c.Directory, Environment: c.Environment, StartupTimeout: durations[0], ShutdownTimeout: durations[1], DrainTimeout: durations[2], EventTimeout: durations[3], Buffer: c.Buffer, MaxMessageBytes: cfg.MaxMessageBytes, PassEnvironment: cfg.AgentEnvironment, LoginProvider: c.LoginProvider(), AuthMethodID: c.AuthMethodID, LoadSessionID: protocol.SessionID(c.LoadSessionID), Model: c.Model, Mode: c.Mode, ThinkingLevel: c.ThinkingLevel, Instructions: c.Instructions, PermissionPolicy: acpprovider.PermissionPolicy(c.PermissionPolicy), Publisher: publisher})
}

// agentGoCache is shared by all agent runs and separate from the user's cache.
// An empty result leaves the agent's Go settings unchanged.
func agentGoCache() string {
	cache, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	return filepath.Join(cache, "agent-orchestrator", "agent-cache", "go-build")
}
