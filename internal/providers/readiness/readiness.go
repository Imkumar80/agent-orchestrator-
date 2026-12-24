// Package readiness performs non-model provider probes through owned processes.
// It never logs raw CLI output or interprets ACP initialization as model access.
package readiness

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	protocol "github.com/Imkumar80/agent-orchestrator-/internal/acp"
	"github.com/Imkumar80/agent-orchestrator-/internal/config"
	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
	"github.com/Imkumar80/agent-orchestrator-/internal/process"
	"github.com/Imkumar80/agent-orchestrator-/internal/providers"
	"github.com/Imkumar80/agent-orchestrator-/internal/providers/codex"
)

type Fact struct {
	State       string `json:"state"`
	Detail      string `json:"detail,omitempty"`
	Remediation string `json:"remediation,omitempty"`
}
type Provider struct {
	Name           domain.AgentProvider `json:"name"`
	Installed      Fact                 `json:"installed"`
	Configuration  Fact                 `json:"configuration"`
	Authentication Fact                 `json:"authentication"`
	Session        Fact                 `json:"session"`
	Model          Fact                 `json:"model"`
	CanSubmit      bool                 `json:"can_submit"`
	Ready          bool                 `json:"ready"`
	CheckedAt      time.Time            `json:"checked_at"`
}
type Report struct {
	WorkspaceRoot string     `json:"workspace_root,omitempty"`
	Address       string     `json:"address,omitempty"`
	Identity      string     `json:"identity"`
	Server        Fact       `json:"server"`
	Database      Fact       `json:"database"`
	Configuration Fact       `json:"configuration"`
	Workspace     Fact       `json:"workspace"`
	Daemon        Fact       `json:"daemon"`
	Providers     []Provider `json:"providers"`
	Ready         bool       `json:"ready"`
}
type Service struct {
	Config        config.Config
	DatabaseCheck func(context.Context) error
	mu            sync.Mutex
	probeMu       sync.Mutex
	cached        map[domain.AgentProvider]Provider
}

func (s *Service) Report(ctx context.Context, probe bool) Report {
	if probe {
		if !s.probeMu.TryLock() {
			probe = false
		} else {
			defer s.probeMu.Unlock()
		}
	}
	r := Report{Identity: s.Config.Identity(), Server: Fact{State: "healthy"}, Configuration: Fact{State: "valid"}, Daemon: Fact{State: "running", Detail: "This process acquired the database lease before serving HTTP."}, Database: Fact{State: "unknown"}, Workspace: Fact{State: "unknown", Remediation: "Run setup to choose a workspace."}}
	r.WorkspaceRoot = s.Config.Workspace
	r.Address = s.Config.HTTPAddress
	r.Ready = len(s.Config.EnabledProviders) > 0
	if s.DatabaseCheck != nil {
		if s.DatabaseCheck(ctx) == nil {
			r.Database = Fact{State: "accessible"}
		} else {
			r.Database = Fact{State: "error", Remediation: "Check database permissions, free space and SQLite locks."}
		}
	}
	if s.Config.Workspace != "" {
		if f, err := os.Open(s.Config.Workspace); err == nil {
			_, err = f.Readdirnames(1)
			f.Close()
			if err == nil || err == io.EOF {
				r.Workspace = Fact{State: "accessible"}
			}
		}
		if r.Workspace.State != "accessible" {
			r.Workspace = Fact{State: "error", Remediation: "Choose an existing readable workspace using setup."}
		}
	}
	s.mu.Lock()
	if s.cached == nil {
		s.cached = map[domain.AgentProvider]Provider{}
	}
	s.mu.Unlock()
	for _, name := range s.Config.EnabledProviders {
		s.mu.Lock()
		v, ok := s.cached[name]
		s.mu.Unlock()
		if !ok || probe {
			v = CheckProvider(ctx, s.Config, name, probe)
			s.mu.Lock()
			if current, exists := s.cached[name]; exists {
				if !probe {
					v = current
				} else if current.Model.State == "verified" {
					v.Model = current.Model
				}
			}
			if v.Model.State == "verified" && v.Authentication.State == "unknown" && v.Session.State == "initialized" {
				v.CanSubmit = true
			}
			v.Ready = v.CanSubmit && v.Model.State == "verified"
			s.cached[name] = v
			s.mu.Unlock()
		}
		r.Providers = append(r.Providers, v)
		r.Ready = r.Ready && v.Ready
	}
	r.Ready = r.Ready && r.Database.State == "accessible" && r.Workspace.State == "accessible"
	for _, draft := range s.Config.ProviderProfiles {
		enabled := false
		for _, name := range s.Config.EnabledProviders {
			enabled = enabled || name == draft.Name
		}
		if enabled {
			continue
		}
		installed := Fact{State: "not_installed"}
		if _, err := exec.LookPath(draft.Executable); err == nil {
			installed.State = "installed"
		}
		r.Providers = append(r.Providers, Provider{Name: draft.Name, Installed: installed, Configuration: Fact{State: "disabled", Remediation: "Resume setup to configure and enable this provider."}, Authentication: Fact{State: "unknown"}, Session: Fact{State: "unverified"}, Model: Fact{State: "unverified"}})
	}
	return r
}

// ModelVerified records only an explicitly requested, successful real task.
func (s *Service) ModelVerified(name domain.AgentProvider) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.cached[name]
	if !ok {
		v = CheckProvider(context.Background(), s.Config, name, false)
		if s.cached == nil {
			s.cached = map[domain.AgentProvider]Provider{}
		}
	}
	v.Model = Fact{State: "verified", Detail: "An explicitly approved readiness task completed in this daemon."}
	if s.Config.ACPDefinition(name) != nil && v.Session.State == "unverified" {
		v.Session = Fact{State: "initialized", Detail: "Established by the explicitly approved completed task."}
	}
	v.CanSubmit = true
	v.Ready = true
	s.cached[name] = v
}

func CheckProvider(parent context.Context, c config.Config, name domain.AgentProvider, probe bool) Provider {
	v := Provider{Name: name, Installed: Fact{State: "not_installed", Remediation: "Install the provider separately or configure its absolute executable in setup."}, Configuration: Fact{State: "configured"}, Authentication: Fact{State: "unknown", Remediation: "Authenticate with the provider's own CLI, then run doctor --probe."}, Session: Fact{State: "unverified"}, Model: Fact{State: "unverified", Detail: "No automatic model request is made."}, CheckedAt: time.Now().UTC()}
	ctx, cancel := context.WithTimeout(parent, 20*time.Second)
	defer cancel()
	executable := c.CodexExecutable
	var args []string
	var err error
	definition := c.ACPDefinition(name)
	builtInCodex := name == domain.ProviderCodex && definition == nil
	if builtInCodex {
		executable, args, err = codex.DiagnosticCommand(executable)
	} else {
		if definition == nil {
			v.Configuration = Fact{State: "error", Remediation: "Configure this provider's ACP executable and arguments."}
			return v
		}
		executable, err = exec.LookPath(definition.Executable)
		args = definition.Args
	}
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			v.Installed = Fact{State: "error", Remediation: "Access to the configured executable was denied. Check file permissions or the terminal sandbox; installation has not been disproved."}
		}
		return v
	}
	v.Installed = Fact{State: "installed"}
	if !probe {
		return v
	}
	if builtInCodex {
		v.Authentication = codexAuthentication(ctx, executable, args, environment(c, name, nil))
		if v.Authentication.State == "authenticated" {
			v.Session = Fact{State: "not_applicable", Detail: "Codex starts native threads at task execution."}
			v.CanSubmit = true
		}
		return v
	}
	if name == domain.ProviderCodex {
		// The ACP bridge shares the Codex CLI's login. CODEX_PATH selects the CLI
		// it runs; without either CLI the login state stays unknown.
		if cli, cliArgs, cliErr := codex.DiagnosticCommand(definition.Environment["CODEX_PATH"]); cliErr == nil {
			v.Authentication = codexAuthentication(ctx, cli, cliArgs, environment(c, name, definition.Environment))
		}
	}
	if name == domain.ProviderClaude {
		authExecutable := ""
		authArgs := []string{"auth", "status", "--json"}
		for _, p := range c.ProviderProfiles {
			if p.Name == name {
				authExecutable = p.ClaudeCLI
			}
		}
		if authExecutable == "" {
			if filepath.Base(executable) == "claude-agent-acp" || strings.EqualFold(filepath.Base(executable), "claude-agent-acp.exe") {
				authExecutable = executable
				authArgs = append([]string{"--cli"}, authArgs...)
			} else if len(args) > 0 && strings.Contains(filepath.ToSlash(args[0]), "claude-agent-acp/dist/index.js") {
				authExecutable = executable
				authArgs = append(append(append([]string{}, args...), "--cli"), authArgs...)
			}
		}
		if authExecutable != "" {
			data, _, clean := command(ctx, authExecutable, authArgs, environment(c, name, definition.Environment))
			var status struct {
				LoggedIn *bool `json:"loggedIn"`
			}
			if clean && json.Unmarshal(data, &status) == nil && status.LoggedIn != nil {
				if *status.LoggedIn {
					v.Authentication = Fact{State: "authenticated"}
				} else {
					v.Authentication = Fact{State: "authentication_required", Remediation: "Run this adapter's bundled Claude CLI auth login. A subscription or separately funded API account may be required."}
				}
			}
		}
	}
	work := definition.Directory
	if work == "" {
		work = c.Workspace
	}
	if work == "" {
		v.Session = Fact{State: "unknown", Remediation: "Configure an explicit existing workspace."}
		return v
	}
	if acpProbe(ctx, executable, args, work, environment(c, name, definition.Environment), definition.AuthMethodID) {
		v.Session = Fact{State: "initialized", Detail: "ACP v1 initialize and native session/new succeeded; this is not model readiness."}
		if definition.AuthMethodID != "" {
			v.Authentication = Fact{State: "authenticated", Detail: "Explicitly selected, advertised ACP agent authentication method succeeded."}
		}
	} else {
		v.Session = Fact{State: "error", Remediation: "Check executable arguments, ACP v1 support, workspace and provider authentication."}
	}
	v.CanSubmit = v.Session.State == "initialized" && v.Authentication.State == "authenticated"
	return v
}

func codexAuthentication(ctx context.Context, executable string, args, env []string) Fact {
	data, ok, clean := command(ctx, executable, append(append([]string{}, args...), "login", "status"), env)
	if !clean {
		return Fact{State: "error", Remediation: "Provider probe cleanup was not confirmed; inspect owned processes."}
	}
	// Exit status alone could be an unsupported command. Require its known status text.
	statusText := strings.ToLower(strings.TrimSpace(string(data)))
	if ok && (statusText == "logged in" || strings.HasPrefix(statusText, "logged in using ")) {
		return Fact{State: "authenticated"}
	}
	if strings.HasPrefix(statusText, "not logged in") {
		return Fact{State: "authentication_required", Remediation: "Run the configured Codex CLI's login command; then doctor --probe."}
	}
	return Fact{State: "unknown", Remediation: "The configured CLI did not return a recognized login status. Verify its version and supported login status command; raw output is not displayed."}
}

// environment is what the agent itself would get, so a probe does not pass on a
// credential that is withheld from tasks.
func environment(c config.Config, name domain.AgentProvider, overrides map[string]string) []string {
	base, _ := providers.AgentEnvironment(name, c.AgentEnvironment)
	env := []string{}
	for _, entry := range base {
		key, _, _ := strings.Cut(entry, "=")
		replace := false
		for k := range overrides {
			replace = replace || strings.EqualFold(k, key)
		}
		if !replace {
			env = append(env, entry)
		}
	}
	for k, v := range overrides {
		env = append(env, k+"="+v)
	}
	return env
}

type bounded struct {
	bytes.Buffer
	overflow bool
}

func (b *bounded) Write(p []byte) (int, error) {
	n := len(p)
	if b.Len()+n > 65536 {
		b.overflow = true
		remaining := 65536 - b.Len()
		if remaining > 0 {
			b.Buffer.Write(p[:remaining])
		}
		return n, nil
	}
	return b.Buffer.Write(p)
}
func command(ctx context.Context, executable string, args, env []string) ([]byte, bool, bool) {
	p, err := (process.Supervisor{}).Start(process.Spec{Context: ctx, Executable: executable, Args: args, Environment: env})
	if err != nil {
		return nil, false, false
	}
	var output, diagnostic bounded
	done := make(chan process.ReaderResult, 2)
	go func() { _, e := io.Copy(&output, p.Stdout()); done <- process.ReaderResult{Stream: "stdout", Err: e} }()
	go func() {
		_, e := io.Copy(&diagnostic, p.Stderr())
		done <- process.ReaderResult{Stream: "stderr", Err: e}
	}()
	out, waitErr := p.Wait(ctx)
	cleanupCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if waitErr != nil {
		_ = p.Terminate()
	}
	cleanup := p.WaitCleanup(cleanupCtx)
	drain := p.Drain(cleanupCtx, done)
	closeErr := p.Close()
	clean := cleanup.Err == nil && (!cleanup.Authoritative || cleanup.Confirmed) && drain.Err == nil && closeErr == nil
	// Drain can time out on hostile children. Do not inspect a buffer still being written.
	if drain.OutputTruncated || drain.Err != nil {
		return nil, false, false
	}
	data := output.Bytes()
	if len(data) == 0 {
		data = diagnostic.Bytes()
	}
	return data, waitErr == nil && out.Succeeded && !output.overflow && !diagnostic.overflow, clean
}

type stream struct {
	p    *process.Process
	once sync.Once
	err  error
}

func (s *stream) Read(b []byte) (int, error)  { return s.p.Stdout().Read(b) }
func (s *stream) Write(b []byte) (int, error) { return s.p.Stdin().Write(b) }
func (s *stream) Close() error {
	s.once.Do(func() { s.err = s.p.CloseStdin() })
	return s.err
}
func acpProbe(ctx context.Context, executable string, args []string, work string, env []string, authMethod string) bool {
	p, err := (process.Supervisor{}).Start(process.Spec{Context: ctx, Executable: executable, Args: args, Directory: work, Environment: env, InteractiveStdin: true})
	if err != nil {
		return false
	}
	done := make(chan struct{})
	go func() { _, _ = io.Copy(io.Discard, p.Stderr()); close(done) }()
	t, err := protocol.NewTransport(&stream{p: p}, protocol.TransportConfig{})
	var client *protocol.Client
	var updatesDone chan struct{}
	ok := false
	if err == nil {
		client, err = protocol.NewClient(t, protocol.ClientConfig{Info: protocol.Implementation{Name: "orchestrator-doctor", Version: "1"}})
		if err == nil {
			updatesDone = make(chan struct{})
			go func() {
				defer close(updatesDone)
				for range client.Updates() {
				}
			}()
			_, err = client.Initialize(ctx)
			if err == nil && authMethod != "" {
				err = client.Authenticate(ctx, authMethod)
			}
			if err == nil {
				_, err = client.NewSession(ctx, protocol.SessionRequest{CWD: work})
				ok = err == nil
			}
		}
	}
	if client != nil {
		_ = client.Close()
	} else if t != nil {
		_ = t.Close()
	}
	_ = p.Terminate()
	cleanupCtx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	_, waitErr := p.Wait(cleanupCtx)
	cleanup := p.WaitCleanup(cleanupCtx)
	closeErr := p.Close()
	if client != nil {
		if err := client.WaitClosed(cleanupCtx); err != nil {
			return false
		}
		select {
		case <-updatesDone:
		case <-cleanupCtx.Done():
			return false
		}
	}
	select {
	case <-done:
	case <-cleanupCtx.Done():
		return false
	}
	return ok && waitErr == nil && closeErr == nil && cleanup.Err == nil && (!cleanup.Authoritative || cleanup.Confirmed)
}
