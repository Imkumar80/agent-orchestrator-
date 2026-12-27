package cli

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/Imkumar80/agent-orchestrator-/internal/app"
	"github.com/Imkumar80/agent-orchestrator-/internal/cli/client"
	"github.com/Imkumar80/agent-orchestrator-/internal/cli/tui"
	"github.com/Imkumar80/agent-orchestrator-/internal/config"
	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
	"github.com/Imkumar80/agent-orchestrator-/internal/providers/readiness"
	"github.com/Imkumar80/agent-orchestrator-/internal/storage/sqlite"
)

func (r Runner) setup(ctx context.Context, args []string) error {
	if len(args) > 0 {
		return errors.New("usage: agent-orchestrator [--config PATH] setup")
	}
	path := r.profilePath
	if path == "" {
		path, _ = r.LookupEnv(config.EnvConfigFile)
	}
	if path == "" {
		var err error
		path, err = config.DefaultProfilePath(r.LookupEnv)
		if err != nil {
			return err
		}
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	p := config.Profile{Version: 1, Workspace: cwd, Address: config.DefaultHTTPAddress, Database: filepath.Join(filepath.Dir(path), "sessions.db")}
	if old, e := config.ReadProfile(path); e == nil {
		p = old
		fmt.Fprintln(r.Out, "Resuming existing setup. Existing provider entries are retained unless you replace them.")
	} else if !errors.Is(e, os.ErrNotExist) {
		return fmt.Errorf("existing profile cannot be loaded; preserve it and choose another --config path: %w", e)
	}
	fmt.Fprintln(r.Out, "Welcome to Agent Orchestrator. Go owns task lifecycle and persistence; separately installed agents execute tasks. No agent is installed and no credentials are collected by this wizard.")
	fmt.Fprintf(r.Out, "Detected %s/%s. Dependencies: Go=%s Node=%s. A built binary does not require Go to run.\n", runtime.GOOS, runtime.GOARCH, dependency("go"), dependency("node"))
	scanner := bufio.NewScanner(r.In)
	if closer, ok := r.In.(io.ReadCloser); ok {
		stop := context.AfterFunc(ctx, func() { _ = closer.Close() })
		defer stop()
	}
	scanner.Buffer(make([]byte, 1024), 64<<10)
	ask := func(label, fallback string) (string, error) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		fmt.Fprintf(r.Out, "%s [%s]: ", label, fallback)
		if !scanner.Scan() {
			if err := scanner.Err(); err != nil {
				return "", err
			}
			return "", io.EOF
		}
		v := strings.TrimSpace(scanner.Text())
		if v == "" {
			v = fallback
		}
		return v, nil
	}
	p.Workspace, err = ask("Workspace (existing directory)", p.Workspace)
	if err != nil {
		return err
	}
	p.Workspace, err = filepath.Abs(p.Workspace)
	if err != nil {
		return err
	}
	info, err := os.Stat(p.Workspace)
	if err != nil || !info.IsDir() {
		return errors.New("workspace must be an existing directory")
	}
	p.Address, err = ask("Daemon loopback host:port", p.Address)
	if err != nil {
		return err
	}
	p.Database, err = ask("SQLite database path", p.Database)
	if err != nil {
		return err
	}
	p.Database, err = filepath.Abs(p.Database)
	if err != nil {
		return err
	}
	if err := p.Validate(); err != nil {
		return err
	}
	for {
		fmt.Fprintln(r.Out, "Providers: codex (built in, or ACP), claude/opencode/hermes/openclaw or a name of your own (configured ACP subprocess; runtime compatibility must be verified separately). Enter skip to finish or save an incomplete setup.")
		nameText, e := ask("Provider", "skip")
		if e != nil {
			return e
		}
		if nameText == "skip" {
			break
		}
		name, e := domain.ParseAgentProvider(nameText)
		if e != nil {
			fmt.Fprintln(r.Out, "Invalid provider name; use lowercase letters, digits and single dashes, starting with a letter.")
			continue
		}
		defaultExecutable := nameText
		if name == domain.ProviderClaude {
			defaultExecutable = "claude-agent-acp"
		}
		useACP := name != domain.ProviderCodex
		if !useACP {
			connection, e := ask("Codex connection (builtin/acp)", "builtin")
			if e != nil {
				return e
			}
			if useACP = connection == "acp"; useACP {
				defaultExecutable = "codex-acp"
			}
		}
		binary, e := ask("Executable (absolute path or PATH name)", defaultExecutable)
		if e != nil {
			return e
		}
		resolved, e := exec.LookPath(binary)
		if e != nil {
			if errors.Is(e, os.ErrPermission) {
				fmt.Fprintln(r.Out, "Executable access denied; check file permissions or terminal sandbox. Keeping a disabled draft; installation is unknown.")
			} else {
				fmt.Fprintln(r.Out, "Executable not installed/found. Install it separately, or resume setup later.")
			}
		}
		if e == nil {
			binary, _ = filepath.Abs(resolved)
		}
		v := config.ProviderProfile{Name: name, Enabled: e == nil, Executable: binary}
		if useACP {
			v.ACP = &config.ACPProcess{Name: name, Executable: binary, Directory: p.Workspace, StartupTimeout: "60s", ShutdownTimeout: "15s", DrainTimeout: "5s"}
			fmt.Fprintln(r.Out, "Enter each non-secret ACP argument separately; blank finishes. For npm adapters use node.exe and the absolute JS entry point as one argument. Shell shims are not supported.")
			for {
				arg, e := ask("Argument", "")
				if e != nil {
					return e
				}
				if arg == "" {
					break
				}
				v.ACP.Args = append(v.ACP.Args, arg)
			}
			fmt.Fprintln(r.Out, "An optional ACP agent auth method ID explicitly permits that advertised agent-mediated method during probes/startup; terminal auth commands are never run.")
			v.ACP.AuthMethodID, e = ask("ACP agent authentication method ID (optional; normally use external CLI login)", "")
			if e != nil {
				return e
			}
			v.ACP.Model, e = ask("Model (optional; must be one the agent offers, blank keeps its default)", "")
			if e != nil {
				return e
			}
			if name == domain.ProviderClaude {
				v.ACP.Environment = map[string]string{"CLAUDE_AGENT_ACP_PROTOCOL": "v1"}
				v.ClaudeCLI, e = ask("Native bundled Claude CLI path (optional)", "")
				if e != nil {
					return e
				}
			}
		}
		replaced := false
		for i := range p.Providers {
			if p.Providers[i].Name == name {
				p.Providers[i] = v
				replaced = true
			}
		}
		if !replaced {
			p.Providers = append(p.Providers, v)
		}
		fmt.Fprintln(r.Out, "Authentication remains in the provider's own CLI. Codex: configured CLI login; Claude: native bundled CLI auth login. Other ACP agents: follow their installed version's official login instructions. Do not enter keys here.")
		_, e = ask("Complete login in another terminal, then Enter to check (unavailable/unknown providers can be saved and resumed)", "")
		if e != nil {
			return e
		}
		cfg, e := profileConfig(p)
		if e == nil {
			state := readiness.CheckProvider(ctx, cfg, name, true)
			printProvider(r.Out, state)
		} else {
			fmt.Fprintln(r.Out, "Provider saved as a draft; configuration is incomplete.")
		}
		defaultEnabled := "no"
		if v.Enabled {
			defaultEnabled = "yes"
		}
		choice, e := ask("Enable this provider on next server start? (yes/no)", defaultEnabled)
		if e != nil {
			return e
		}
		for i := range p.Providers {
			if p.Providers[i].Name == name {
				p.Providers[i].Enabled = v.Enabled && choice == "yes"
			}
		}
	}
	if err := p.Validate(); err != nil {
		return err
	}
	fmt.Fprintf(r.Out, "Save %s with workspace %s, daemon %s, database %s and %d provider entries? No model request has been made.\n", path, p.Workspace, p.Address, p.Database, len(p.Providers))
	yes, err := ask("Confirm save (yes/no)", "no")
	if err != nil {
		return err
	}
	if yes != "yes" {
		fmt.Fprintln(r.Out, "Setup not saved; existing configuration is unchanged.")
		return nil
	}
	if err = config.SaveProfile(path, p); err != nil {
		return err
	}
	db, err := sqlite.Open(ctx, sqlite.Config{Path: p.Database})
	if err != nil {
		return fmt.Errorf("profile saved; SQLite initialization failed, fix its path/permissions and resume setup: %w", err)
	}
	if err = db.Close(); err != nil {
		return err
	}
	fmt.Fprintf(r.Out, "Configuration saved. SQLite verified. Continue with:\n  agent-orchestrator --config \"%s\" start\nSetup may be rerun to add or repair providers. Disabled providers are not started.\n", path)
	return nil
}
func dependency(name string) string {
	if path, err := exec.LookPath(name); err == nil {
		return path
	}
	return "not found"
}
func profileConfig(p config.Profile) (config.Config, error) {
	names := []string{}
	c := config.Config{HTTPAddress: p.Address, SQLitePath: p.Database, Workspace: p.Workspace, ProviderProfiles: p.Providers, GracefulShutdown: 15 * time.Second, MemoryEnabled: true, MemoryContextMaxBytes: 4000}
	for _, v := range p.Providers {
		if !v.Enabled {
			continue
		}
		names = append(names, string(v.Name))
		c.EnabledProviders = append(c.EnabledProviders, v.Name)
		if v.ACP == nil {
			c.CodexExecutable = v.Executable
		} else {
			c.ACPProviders = append(c.ACPProviders, *v.ACP)
		}
	}
	if len(names) == 0 {
		return c, errors.New("no enabled providers; resume setup after installing one")
	}
	if len(c.ACPProviders) > 0 {
		c.ACP = &c.ACPProviders[0]
	}
	return c, nil
}

func (r Runner) start(ctx context.Context, c *client.Client, url string, args []string) error {
	fs := flag.NewFlagSet("start", flag.ContinueOnError)
	fs.SetOutput(r.Err)
	headless := fs.Bool("no-tui", false, "serve without launching the terminal UI")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("unexpected start arguments")
	}
	if r.deployment == nil {
		return errors.New("invalid deployment; run setup")
	}
	cfg := *r.deployment
	check, cancel := context.WithTimeout(ctx, 3*time.Second)
	existing, err := c.Diagnostics(check, false)
	cancel()
	if err == nil {
		if existing.Identity != cfg.Identity() {
			return errors.New("a different daemon is using this endpoint; select its matching profile or another port")
		}
		fmt.Fprintln(r.Out, "Connected to matching existing daemon; it remains independently owned.")
		if err = r.doctorOptions(ctx, c, []string{"--probe"}); err != nil {
			fmt.Fprintln(r.Out, err)
		}
		if *headless {
			return nil
		}
		return tui.Run(ctx, c, url, Version)
	}
	// Bind preflight diagnoses port conflicts; app still owns the actual listener and DB lease.
	if url != "http://"+cfg.HTTPAddress {
		return fmt.Errorf("start would check %s, but its server would listen on %s; set ORCHESTRATOR_SERVER_URL=http://%s", url, cfg.HTTPAddress, cfg.HTTPAddress)
	}
	l, err := net.Listen("tcp", cfg.HTTPAddress)
	if err != nil {
		return fmt.Errorf("daemon port unavailable; check an existing server or change setup host/port: %w", err)
	}
	_ = l.Close()
	serverCtx, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan error, 1)
	go func() { done <- app.RunWithConfig(serverCtx, cfg) }()
	deadline := time.NewTimer(30 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(40 * time.Millisecond)
	defer tick.Stop()
	for {
		healthCtx, cancel := context.WithTimeout(ctx, time.Second)
		report, e := c.Diagnostics(healthCtx, false)
		cancel()
		if e == nil {
			if report.Identity != cfg.Identity() {
				stop()
				<-done
				return errors.New("another daemon acquired this endpoint during startup")
			}
			break
		}
		select {
		case e := <-done:
			return fmt.Errorf("server startup failed: %w", e)
		case <-ctx.Done():
			stop()
			return <-done
		case <-deadline.C:
			stop()
			<-done
			return errors.New("server readiness timeout; inspect startup logs")
		case <-tick.C:
		}
	}
	fmt.Fprintln(r.Out, "Server ready; startup recovery and database lease acquisition completed.")
	if e := r.doctorOptions(ctx, c, []string{"--probe"}); e != nil {
		fmt.Fprintln(r.Out, e)
	}
	if *headless {
		select {
		case e := <-done:
			return e
		case <-ctx.Done():
			stop()
			return <-done
		}
	}
	uiErr := tui.Run(ctx, c, url, Version)
	stop()
	shutdownErr := <-done
	return errors.Join(uiErr, shutdownErr)
}
func (r Runner) doctorOptions(ctx context.Context, c *client.Client, args []string) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(r.Err)
	probe := fs.Bool("probe", true, "check provider authentication and ACP session setup without a model prompt; false uses cached evidence")
	test := fs.String("test-model", "", "explicit model readiness task for provider NAME (may incur charges)")
	confirm := fs.Bool("confirm-cost", false, "approve this real model request and possible charges")
	work := fs.String("workdir", "", "readiness test workspace")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("unexpected doctor arguments")
	}
	if *test != "" {
		if !*confirm {
			return errors.New("model readiness requires --confirm-cost; this submits a real task and may incur charges")
		}
		if *work == "" && r.deployment != nil {
			*work = r.deployment.Workspace
		}
		name := domain.AgentProvider(*test)
		if err := name.Validate(); err != nil {
			return err
		}
		fmt.Fprintln(r.Out, "Explicitly approved model readiness task: possible provider charges; no tools/files requested.")
		response, err := c.TestModel(ctx, name, *work)
		if err != nil {
			return err
		}
		fmt.Fprintf(r.Out, "Readiness session: %s\n", response.Session.ID)
		wait, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		tick := time.NewTicker(100 * time.Millisecond)
		defer tick.Stop()
		for {
			session, err := c.GetSession(wait, response.Session.ID)
			if err != nil {
				return err
			}
			if session.Status.Terminal() {
				if session.Status != domain.SessionCompleted {
					_, _ = c.RecordModelTest(wait, session.ID)
					return fmt.Errorf("readiness task ended %s; inspect session %s", session.Status, session.ID)
				}
				verified, err := c.RecordModelTest(wait, session.ID)
				if err != nil || !verified {
					return errors.New("readiness evidence was not accepted by this daemon")
				}
				break
			}
			select {
			case <-wait.Done():
				return fmt.Errorf("readiness wait ended; task may still be running; inspect/cancel %s", response.Session.ID)
			case <-tick.C:
			}
		}
	}
	if !*probe {
		return r.doctor(ctx, c)
	}
	health, err := c.Health(ctx)
	if err != nil {
		return fmt.Errorf("server health check failed: %w", err)
	}
	fmt.Fprintf(r.Out, "Health: %s\n", health.Status)
	report, err := c.Diagnostics(ctx, true)
	if err != nil {
		return err
	}
	return r.printDiagnostics(report)
}
func printProvider(w io.Writer, p readiness.Provider) {
	fmt.Fprintf(w, "%s: executable=%s configuration=%s auth=%s session=%s model=%s ready=%t\n", p.Label(), p.Installed.State, p.Configuration.State, p.Authentication.State, p.Session.State, p.Model.State, p.Ready)
	for _, v := range []readiness.Fact{p.Installed, p.Configuration, p.Authentication, p.Session, p.Model} {
		if v.Remediation != "" {
			fmt.Fprintln(w, "  "+v.Remediation)
		}
	}
	if a := p.ACP; a != nil {
		list := func(values []string) string {
			if len(values) == 0 {
				return "none advertised"
			}
			return strings.Join(values, ", ")
		}
		fmt.Fprintf(w, "  Agent: %s %s (runtime label: %s)\n", cmp.Or(a.Name, "did not identify itself"), a.Version, cmp.Or(a.Runtime, "none"))
		fmt.Fprintf(w, "  Modes: %s (agent default: %s)\n", list(a.Modes), cmp.Or(a.Mode, "unknown"))
		fmt.Fprintf(w, "  Models: %s (agent default: %s)\n", list(a.Models), cmp.Or(a.Model, "unknown"))
		fmt.Fprintf(w, "  Thinking levels: %s (agent default: %s)\n", list(a.ThinkingLevels), cmp.Or(a.ThinkingLevel, "unknown"))
		fmt.Fprintf(w, "  Load session: %t; session capabilities: %s\n", a.LoadSession, list(a.SessionCapabilities))
		fmt.Fprintln(w, "  Streaming, cancellation and permission requests are part of ACP v1 but not advertised; token usage is not advertised. Only a real task shows whether they work.")
	}
}
func (r Runner) printDiagnostics(report readiness.Report) error {
	fmt.Fprintf(r.Out, "Server=%s Database=%s Configuration=%s Workspace=%s Daemon=%s\n", report.Server.State, report.Database.State, report.Configuration.State, report.Workspace.State, report.Daemon.State)
	for _, p := range report.Providers {
		printProvider(r.Out, p)
	}
	if !report.Ready {
		return errors.New("system readiness not fully verified; resolve diagnostics or explicitly approve a model test")
	}
	return nil
}
