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
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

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
	DisplayName    string               `json:"display_name,omitempty"`
	Installed      Fact                 `json:"installed"`
	Configuration  Fact                 `json:"configuration"`
	Authentication Fact                 `json:"authentication"`
	Session        Fact                 `json:"session"`
	Model          Fact                 `json:"model"`
	ACP            *ACPAgent            `json:"acp,omitempty"` // What a probe learned.
	CanSubmit      bool                 `json:"can_submit"`
	Ready          bool                 `json:"ready"` // Prerequisites are met. Model says whether a real task proved it.
	CheckedAt      time.Time            `json:"checked_at"`
}

// ACPAgent is what an ACP agent said about itself during a probe. ACP has no
// capability for some features, so those say what is known instead of guessing.
type ACPAgent struct {
	Runtime             string   `json:"runtime,omitempty"` // The configured label.
	Name                string   `json:"name,omitempty"`
	Version             string   `json:"version,omitempty"`
	Modes               []string `json:"modes"`
	Mode                string   `json:"mode,omitempty"` // The agent's own default.
	Models              []string `json:"models"`
	Model               string   `json:"model,omitempty"`
	ThinkingLevels      []string `json:"thinking_levels"`
	ThinkingLevel       string   `json:"thinking_level,omitempty"`
	LoadSession         bool     `json:"load_session"`
	SessionCapabilities []string `json:"session_capabilities"`
	Streaming           string   `json:"streaming"`
	Cancellation        string   `json:"cancellation"`
	Permissions         string   `json:"permissions"`
	TokenUsage          string   `json:"token_usage"`
}

const (
	baseline      = "part_of_acp_v1_not_advertised"
	notAdvertised = "not_advertised"
)

func describe(runtime string, initialization protocol.InitializeResult, session *protocol.Session) *ACPAgent {
	agent := &ACPAgent{Runtime: runtime, LoadSession: initialization.AgentCapabilities.LoadSession, Streaming: baseline, Cancellation: baseline, Permissions: baseline, TokenUsage: notAdvertised}
	if info := initialization.AgentInfo; info != nil {
		agent.Name, agent.Version = printable(info.Name), printable(info.Version)
	}
	values, current := session.Offers("mode")
	agent.Modes, agent.Mode = printables(values), printable(current)
	values, current = session.Offers("model")
	agent.Models, agent.Model = printables(values), printable(current)
	values, current = session.Offers("thought_level")
	agent.ThinkingLevels, agent.ThinkingLevel = printables(values), printable(current)
	values = nil
	for name, value := range initialization.AgentCapabilities.SessionCapabilities {
		if name != "_meta" && string(value) != "null" {
			values = append(values, name)
		}
	}
	sort.Strings(values)
	agent.SessionCapabilities = printables(values)
	return agent
}

// printable makes agent text safe to show in a terminal.
func printable(text string) string {
	text = strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, text)
	if runes := []rune(text); len(runes) > 100 {
		return string(runes[:100])
	}
	return text
}

func printables(values []string) []string {
	result := []string{}
	for _, value := range values[:min(len(values), 100)] {
		result = append(result, printable(value))
	}
	return result
}

// Label shows the name that commands accept, then the display name if there is one.
func (p Provider) Label() string { return Label(p.Name, &p) }

// Label is for listings in which readiness may be missing.
func Label(name domain.AgentProvider, p *Provider) string {
	if p == nil || p.DisplayName == "" {
		return string(name)
	}
	return string(name) + " (" + p.DisplayName + ")"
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
			if v.Configuration.State == "configured" && v.Model.State == "verified" && v.Authentication.State == "unknown" && v.Session.State == "initialized" {
				v.CanSubmit = true
			}
			v.Ready = v.CanSubmit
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
		display := ""
		if draft.ACP != nil {
			display = draft.ACP.DisplayName
		}
		r.Providers = append(r.Providers, Provider{Name: draft.Name, DisplayName: display, Installed: installed, Configuration: Fact{State: "disabled", Remediation: "Resume setup to configure and enable this provider."}, Authentication: Fact{State: "unknown"}, Session: Fact{State: "unverified"}, Model: Fact{State: "unverified"}})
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
	if definition != nil {
		v.DisplayName = definition.DisplayName
	}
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
	login := definition.LoginProvider()
	if login == "" {
		v.Authentication = Fact{State: "unknown", Detail: "No login is configured for this agent, so none was checked.", Remediation: "This agent's login cannot be checked here. Sign in with its own program; only a completed task shows that the login works."}
	}
	if login == domain.ProviderCodex {
		// The ACP bridge shares the Codex CLI's login. CODEX_PATH selects the CLI
		// it runs; without either CLI the login state stays unknown.
		if cli, cliArgs, cliErr := codex.DiagnosticCommand(definition.Environment["CODEX_PATH"]); cliErr == nil {
			v.Authentication = codexAuthentication(ctx, cli, cliArgs, environment(c, name, definition.Environment))
		}
	}
	if login == domain.ProviderClaude {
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
	if agent, unavailable, ok := acpProbe(ctx, executable, args, work, environment(c, name, definition.Environment), definition); ok {
		v.ACP = agent
		v.Session = Fact{State: "initialized", Detail: "ACP v1 initialize and native session/new succeeded; this is not model readiness."}
		if definition.AuthMethodID != "" {
			v.Authentication = Fact{State: "authenticated", Detail: "Explicitly selected, advertised ACP agent authentication method succeeded."}
		}
		if unavailable != "" {
			v.Configuration = Fact{State: "error", Remediation: "The agent does not offer the configured " + unavailable + ", so tasks would not start. Choose one that it offers."}
		}
	} else {
		v.Session = Fact{State: "error", Remediation: "Check executable arguments, ACP v1 support, workspace and provider authentication."}
	}
	v.CanSubmit = v.Configuration.State == "configured" && v.Session.State == "initialized" && v.Authentication.State == "authenticated"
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
	base, _ := providers.AgentEnvironment(c.LoginProvider(name), c.AgentEnvironment)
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

// acpProbe creates a session without prompting it. It reports what the agent
// offers and which configured choices (mode, model, thinking level) are not among them.
func acpProbe(ctx context.Context, executable string, args []string, work string, env []string, definition *config.ACPProcess) (agent *ACPAgent, unavailable string, initialized bool) {
	authMethod := definition.AuthMethodID
	p, err := (process.Supervisor{}).Start(process.Spec{Context: ctx, Executable: executable, Args: args, Directory: work, Environment: env, InteractiveStdin: true})
	if err != nil {
		return nil, "", false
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
			var initialization protocol.InitializeResult
			initialization, err = client.Initialize(ctx)
			if err == nil && authMethod != "" {
				err = client.Authenticate(ctx, authMethod)
			}
			if err == nil {
				var session *protocol.Session
				session, err = client.NewSession(ctx, protocol.SessionRequest{CWD: work})
				if ok = err == nil; ok {
					agent = describe(definition.Runtime, initialization, session)
					var missing []string
					for _, choice := range [][2]string{{"mode", definition.Mode}, {"model", definition.Model}} {
						if offered, _ := session.Offers(choice[0]); choice[1] != "" && !slices.Contains(offered, choice[1]) {
							missing = append(missing, choice[0])
						}
					}
					if definition.ThinkingLevel != "" && !slices.Contains(missing, "model") {
						// The model decides which levels exist, so select it as a task would.
						if definition.Model != "" {
							err = session.SetModel(ctx, definition.Model)
							ok = err == nil
						}
						values, current := session.Offers("thought_level")
						agent.ThinkingLevels, agent.ThinkingLevel = printables(values), printable(current)
						if !slices.Contains(values, definition.ThinkingLevel) {
							missing = append(missing, "thinking level")
						}
					}
					unavailable = strings.Join(missing, " or ")
				}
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
			return nil, "", false
		}
		select {
		case <-updatesDone:
		case <-cleanupCtx.Done():
			return nil, "", false
		}
	}
	select {
	case <-done:
	case <-cleanupCtx.Done():
		return nil, "", false
	}
	return agent, unavailable, ok && waitErr == nil && closeErr == nil && cleanup.Err == nil && (!cleanup.Authoritative || cleanup.Confirmed)
}
