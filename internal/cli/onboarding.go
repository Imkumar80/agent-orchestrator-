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
	"slices"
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
			return "", errors.New("setup ended before it was confirmed; nothing was saved")
		}
		v := strings.TrimSpace(scanner.Text())
		if v == "" {
			v = fallback
		}
		return v, nil
	}
	// optional lets a saved value be cleared, because Enter keeps it.
	optional := func(label, current string) (string, error) {
		if current != "" {
			label += "; none clears it"
		}
		value, err := ask(label, current)
		if value == "none" {
			value = ""
		}
		return value, err
	}
	previous := p.Workspace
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
	if p.Workspace != previous {
		p.TestCommand = nil // It belongs to the previous one.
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
	if err := r.askTestCommand(ctx, &p, ask); err != nil {
		return err
	}
	suggested := r.detectAgents(ctx, p)
	for {
		next := "skip"
		if broken := unusable(p); broken != "" {
			fmt.Fprintf(r.Out, "The program of the enabled agent %s was not found. Choose %s to correct or disable it.\n", broken, broken)
			next = broken
		} else if len(enabled(p)) == 0 && suggested != "" {
			next = suggested
		}
		fmt.Fprintf(r.Out, "\nEnabled agents: %s\n", cmp.Or(strings.Join(enabled(p), ", "), "none"))
		fmt.Fprintln(r.Out, "Agents: codex, claude, or another agent that speaks ACP under a name of your own. Enter skip to finish.")
		nameText, e := ask("Provider", next)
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
		index := slices.IndexFunc(p.Providers, func(v config.ProviderProfile) bool { return v.Name == name })
		useACP := name != domain.ProviderCodex
		if !useACP {
			connection := "builtin"
			if index >= 0 && p.Providers[index].ACP != nil {
				connection = "acp"
			}
			if connection, e = ask("Codex connection (builtin/acp)", connection); e != nil {
				return e
			}
			if connection != "builtin" && connection != "acp" {
				fmt.Fprintln(r.Out, "Enter builtin or acp.")
				continue
			}
			useACP = connection == "acp"
		}
		v := newProvider(name, useACP)
		if index >= 0 && (p.Providers[index].ACP != nil) == useACP {
			v = p.Providers[index] // Keep every setting that is not asked for.
			if v.ACP != nil {
				process := *v.ACP
				v.ACP = &process
			}
		}
		binary, e := ask("Executable (absolute path or PATH name)", v.Executable)
		if e != nil {
			return e
		}
		changed := binary != v.Executable || index < 0
		var found error
		if name == domain.ProviderClaude && changed {
			var executable string
			var script []string
			if executable, script, found = claudeBridge(binary); found == nil {
				binary, v.ACP.Args = executable, script
			}
		} else if resolved, err := exec.LookPath(binary); err == nil {
			binary, _ = filepath.Abs(resolved)
		} else {
			found = err
		}
		if found != nil {
			if errors.Is(found, os.ErrPermission) {
				fmt.Fprintln(r.Out, "Executable access denied; check file permissions or terminal sandbox. This agent stays disabled.")
			} else {
				fmt.Fprintf(r.Out, "Executable not found: %v. Install it, then choose this agent again. It stays disabled.\n", found)
			}
		}
		v.Executable = binary
		if useACP {
			v.ACP.Executable = binary
			keep := "no"
			if len(v.ACP.Args) > 0 {
				if keep, e = ask("Start it with "+strings.Join(v.ACP.Args, " ")+" (yes/no)", "yes"); e != nil {
					return e
				}
			}
			if !yes(keep) {
				v.ACP.Args = nil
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
			}
			if name != domain.ProviderClaude { // Claude uses its own login program.
				fmt.Fprintln(r.Out, "An optional ACP agent auth method ID explicitly permits that advertised agent-mediated method during probes/startup; terminal auth commands are never run.")
				v.ACP.AuthMethodID, e = optional("ACP agent authentication method ID (optional; normally use external CLI login)", v.ACP.AuthMethodID)
				if e != nil {
					return e
				}
			}
			v.ACP.Model, e = optional("Model (optional; must be one the agent offers, blank keeps its default)", v.ACP.Model)
			if e != nil {
				return e
			}
			fmt.Fprintln(r.Out, policyHelp)
			policyDefault := v.ACP.PermissionPolicy
			if policyDefault == "" {
				if policyDefault = "allow_edits"; index >= 0 {
					policyDefault = "deny" // What the saved configuration does now.
				}
			}
			if policyDefault == "deny" {
				fmt.Fprintln(r.Out, "It is set to deny now. Enter allow_edits if this agent should change files.")
			}
			for {
				policy, e := ask("Permissions (allow_edits/deny)", policyDefault)
				if e != nil {
					return e
				}
				if policy == "allow_edits" || policy == "deny" {
					v.ACP.PermissionPolicy = policy
					break
				}
				fmt.Fprintln(r.Out, "Enter allow_edits or deny.")
			}
			if name == domain.ProviderClaude && v.ACP.Mode == "" {
				v.ACP.Mode = "default"
				fmt.Fprintln(r.Out, "Mode set to default. Without a mode, Claude may choose one that does not ask for permission.")
			}
		}
		v.Enabled = found == nil
		if index < 0 {
			index = len(p.Providers)
			p.Providers = append(p.Providers, v)
		} else {
			p.Providers[index] = v
		}
		usable := false
		if v.Enabled {
			fmt.Fprintln(r.Out, "Login stays in the agent's own program; do not enter keys here. Codex: codex login. Claude: claude-agent-acp --cli auth login.")
			if _, e = ask("If you are not signed in, do that in another terminal. Press Enter to check", ""); e != nil {
				return e
			}
			// Check this agent alone, so that another one cannot hide its error.
			alone := p
			alone.Providers = []config.ProviderProfile{v}
			cfg, e := profileConfig(alone)
			if e == nil {
				e = alone.Validate()
			}
			if e != nil {
				fmt.Fprintf(r.Out, "This configuration cannot be used: %v\n", e)
				v.Enabled = false
			} else {
				state := readiness.CheckProvider(ctx, cfg, name, true)
				printProvider(r.Out, state)
				v.Enabled = state.Installed.State == "installed" && state.Configuration.State == "configured"
				usable = v.Enabled && state.Session.State != "error" && (state.CanSubmit || state.Authentication.State == "unknown")
			}
		}
		if v.Enabled {
			choice := "yes"
			if !usable {
				choice = "no"
				fmt.Fprintln(r.Out, "It could not run a task yet. If you enable it anyway, correct the checks above before you use it.")
			}
			if choice, e = ask("Enable this agent (yes/no)", choice); e != nil {
				return e
			}
			v.Enabled = yes(choice)
		}
		p.Providers[index].Enabled = v.Enabled
		if !v.Enabled && nameText == suggested {
			suggested = "" // Do not offer again what was just declined or failed.
		}
	}
	if broken := unusable(p); broken != "" {
		return fmt.Errorf("setup not saved: the program of the enabled agent %s was not found; run setup again to correct or disable it", broken)
	}
	if len(enabled(p)) == 0 {
		fmt.Fprintln(r.Out, installHelp)
		return errors.New("setup not saved: no agent is enabled; an existing configuration is unchanged")
	}
	if err := p.Validate(); err != nil {
		return err
	}
	fmt.Fprintf(r.Out, "Save %s with workspace %s, server %s, database %s, test command %s and enabled agents %s? No model request has been made.\n", path, p.Workspace, p.Address, p.Database, cmp.Or(strings.Join(p.TestCommand, " "), "none"), strings.Join(enabled(p), ", "))
	confirm, err := ask("Confirm save (yes/no)", "yes")
	if err != nil {
		return err
	}
	if !yes(confirm) {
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
	fmt.Fprintf(r.Out, "Configuration saved. SQLite verified. Continue with:\n  agent-orchestrator --config \"%s\" start\nThen, in your repository (this uses tokens):\n  agent-orchestrator --config \"%s\" run --description \"...\"%s\nSetup may be rerun to add or repair agents. Disabled agents are not started.\n", path, path, map[bool]string{true: " -- TEST_COMMAND"}[len(p.TestCommand) == 0])
	return nil
}

func yes(answer string) bool {
	return strings.EqualFold(answer, "yes") || strings.EqualFold(answer, "y")
}

// askTestCommand asks for the command that run and objective use by default.
func (r Runner) askTestCommand(ctx context.Context, p *config.Profile, ask func(label, fallback string) (string, error)) error {
	root, base := p.Workspace, ""
	if found, err := git(ctx, p.Workspace, "rev-parse", "--show-toplevel"); err == nil {
		root = found
		base, _ = git(ctx, root, "rev-parse", "--verify", "HEAD")
	}
	current := strings.Join(p.TestCommand, " ")
	fallback := cmp.Or(current, detectTest(p.Workspace), "none")
	fmt.Fprintln(r.Out, "The test command decides whether an agent's work passed. It runs with your own permissions, outside any sandbox.")
	for {
		text, err := ask("Test command for this workspace (none to give it with every task)", fallback)
		if err != nil {
			return err
		}
		if text == current && current != "" {
			if problem := checkTestCommand(ctx, root, base, p.TestCommand); problem != nil {
				fmt.Fprintf(r.Out, "%v\nThe saved command is kept, but no task starts with it until this is corrected.\n", problem)
			}
			return nil
		} else if text == "none" {
			p.TestCommand = nil
			return nil
		} else if strings.ContainsAny(text, "\"'") {
			err = errors.New("quotes are not supported here, because the text is divided at spaces; put such a command in a script, write it as a list under test_command in the configuration file, or give it after -- with every task")
		} else {
			words := strings.Fields(text)
			if err = checkTestCommand(ctx, root, base, words); err == nil {
				p.TestCommand = words
			}
		}
		if err == nil {
			return nil
		}
		fmt.Fprintln(r.Out, err)
		fallback = "none"
	}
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
	verify := fs.Args()
	if len(verify) > 0 && !slices.Contains(args, "--") {
		return errors.New("unexpected doctor arguments; name a test command after --")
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
	fmt.Fprintf(r.Out, "Agent Orchestrator Doctor\n\nServer URL: %s\n", c.BaseURL())
	if _, err := c.Health(ctx); err != nil {
		if errors.Is(err, client.ErrUnreachable) && r.deployment != nil && c.BaseURL() == "http://"+r.deployment.HTTPAddress {
			// A missing agent keeps the server from starting, so check from here.
			local := readiness.Service{Config: *r.deployment}
			report := local.Report(ctx, *probe)
			report.Ready, report.Server = false, readiness.Fact{State: "not running", Remediation: "Start it once the other checks are OK."}
			report.Database = readiness.Fact{State: "unverified"}
			_ = r.printDiagnostics(ctx, report, verify)
			fmt.Fprintln(r.Out, "\nNo model calls were made.")
		}
		return fmt.Errorf("server health check failed: %w", err)
	}
	report, err := c.Diagnostics(ctx, *probe)
	if err != nil {
		return fmt.Errorf("server is alive, but operational diagnostics are unavailable: %w", err)
	}
	err = r.printDiagnostics(ctx, report, verify)
	if *test == "" {
		fmt.Fprintln(r.Out, "\nNo model calls were made.")
	}
	return err
}

// word translates the state of a check for people. ok means nothing to do.
func word(state string) (text string, ok bool) {
	switch state {
	case "installed", "configured", "authenticated", "initialized", "accessible", "valid", "healthy", "running", "verified":
		return "OK", true
	case "not_applicable":
		return "not needed", true
	case "not_installed":
		return "NOT FOUND", false
	case "authentication_required":
		return "NOT SIGNED IN", false
	case "unverified":
		return "not checked", false
	case "":
		return "UNKNOWN", false
	}
	return strings.ToUpper(state), false
}

func printCheck(w io.Writer, name string, fact readiness.Fact) {
	text, ok := word(fact.State)
	fmt.Fprintf(w, "  %-21s %s\n", name+":", text)
	if !ok && fact.Remediation != "" {
		fmt.Fprintf(w, "    Fix: %s\n", fact.Remediation)
	}
}

func printProvider(w io.Writer, p readiness.Provider) {
	fmt.Fprintf(w, "\nProvider: %s\n", p.Label())
	printCheck(w, "Binary", p.Installed)
	printCheck(w, "Configuration", p.Configuration)
	// The other checks need the program and an enabled, valid configuration.
	if p.Installed.State != "installed" || p.Configuration.State == "disabled" {
		return
	}
	printCheck(w, "Authentication", p.Authentication)
	if p.Session.State != "not_applicable" {
		printCheck(w, "Session start", p.Session)
	}
	model := "not tested"
	if p.Model.State == "verified" {
		model = "OK, a test task completed"
	}
	fmt.Fprintf(w, "  %-21s %s\n", "Live model:", model)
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
func (r Runner) printDiagnostics(ctx context.Context, report readiness.Report, test []string) error {
	fmt.Fprintln(r.Out, "\nServer:")
	printCheck(r.Out, "Running", report.Server)
	printCheck(r.Out, "Database", report.Database)
	for _, p := range report.Providers {
		printProvider(r.Out, p)
	}
	fmt.Fprintln(r.Out, "\nProject:")
	configuration := report.Configuration
	if report.Workspace.State != "accessible" {
		configuration = report.Workspace
		if configuration.State == "unknown" {
			configuration = readiness.Fact{State: "not set", Remediation: "Run 'agent-orchestrator setup' to choose a workspace, or set " + config.EnvWorkspace + "."}
		}
	}
	printCheck(r.Out, "Configuration", configuration)
	project := r.checkProject(ctx, report.WorkspaceRoot, test)
	if !report.Ready || !project {
		fmt.Fprintln(r.Out, "\nReadiness: NOT READY")
		return errors.New("not ready; correct the checks above that are not OK, then run 'agent-orchestrator doctor' again")
	}
	fmt.Fprintln(r.Out, "\nReadiness: READY\nThe prerequisites are met. This does not promise that the provider or model is available at any time.")
	return nil
}

// checkProject checks what run and objective need, without running anything.
func (r Runner) checkProject(ctx context.Context, folder string, test []string) bool {
	if _, err := exec.LookPath("git"); err != nil {
		printCheck(r.Out, "Git", readiness.Fact{State: "not_installed", Remediation: "Install Git; run, objective and accept need it."})
		return false
	}
	printCheck(r.Out, "Git", readiness.Fact{State: "installed"})
	if folder == "" {
		folder = "."
	}
	root, err := git(ctx, folder, "rev-parse", "--show-toplevel")
	base := ""
	if err == nil {
		base, err = git(ctx, root, "rev-parse", "--verify", "HEAD")
	}
	if err != nil {
		// A workspace may hold several repositories, so this is not an error.
		fmt.Fprintf(r.Out, "  %-21s %s\n", "Repository:", "none with a commit here; name one with --repo")
		root = folder
	} else {
		printCheck(r.Out, "Repository", readiness.Fact{State: "valid"})
	}
	if len(test) == 0 && r.project != nil {
		test = r.project.TestCommand
	}
	if len(test) == 0 {
		fmt.Fprintf(r.Out, "  %-21s %s\n", "Verification command:", "not set; give it after -- in run and objective, or save it with setup")
		return true
	}
	if err := checkTestCommand(ctx, root, base, test); err != nil {
		fmt.Fprintf(r.Out, "  %-21s FAILED\n%v\n", "Verification command:", err)
		return false
	}
	fmt.Fprintf(r.Out, "  %-21s OK, %s (not run)\n", "Verification command:", strings.Join(test, " "))
	return true
}
