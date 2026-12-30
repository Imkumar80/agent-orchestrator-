package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Imkumar80/agent-orchestrator-/internal/app"
	"github.com/Imkumar80/agent-orchestrator-/internal/cli/client"
	"github.com/Imkumar80/agent-orchestrator-/internal/cli/tui"
	"github.com/Imkumar80/agent-orchestrator-/internal/config"
	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
	"github.com/Imkumar80/agent-orchestrator-/internal/providers/readiness"
)

const Version = "0.1.0"

type Runner struct {
	Out, Err    io.Writer
	In          io.Reader
	LookupEnv   func(string) (string, bool)
	runServer   func(context.Context) error
	deployment  *config.Config
	profilePath string
}

func (r Runner) Run(ctx context.Context, args []string) error {
	if r.Out == nil {
		r.Out = os.Stdout
	}
	if r.Err == nil {
		r.Err = os.Stderr
	}
	if r.LookupEnv == nil {
		r.LookupEnv = os.LookupEnv
	}
	if r.In == nil {
		r.In = os.Stdin
	}
	if len(args) > 0 && args[0] == "--config" {
		if len(args) < 2 {
			return errors.New("--config requires a path")
		}
		r.profilePath = args[1]
		base := r.LookupEnv
		path := r.profilePath
		r.LookupEnv = func(k string) (string, bool) {
			if k == config.EnvConfigFile {
				return path, true
			}
			return base(k)
		}
		args = args[2:]
	}
	if len(args) > 0 && args[0] == "setup" {
		return r.setup(ctx, args[1:])
	}
	lookup, profile, profileErr := config.ProfileLookup(r.LookupEnv)
	if profileErr != nil && len(args) > 0 && args[0] != "help" && args[0] != "--help" && args[0] != "-h" && args[0] != "--version" && args[0] != "version" {
		return profileErr
	}
	if profileErr == nil {
		r.LookupEnv = lookup
		cfg, err := config.LoadFromLookup(lookup)
		if err != nil && len(args) > 0 && args[0] != "help" && args[0] != "--help" && args[0] != "-h" && args[0] != "version" && args[0] != "--version" {
			return err
		}
		if err == nil {
			if profile != nil {
				cfg.ProviderProfiles = profile.Providers
			}
			r.deployment = &cfg
		}
	}
	server := client.DefaultBaseURL
	if profile != nil && r.deployment != nil {
		server = "http://" + r.deployment.HTTPAddress
	}
	if value, ok := r.LookupEnv("ORCHESTRATOR_SERVER_URL"); ok && strings.TrimSpace(value) != "" {
		server = strings.TrimSpace(value)
	}
	if len(args) > 0 && args[0] == "--server" {
		if len(args) < 2 {
			return errors.New("--server requires a URL")
		}
		server = args[1]
		args = args[2:]
	} else if len(args) > 0 && strings.HasPrefix(args[0], "--server=") {
		server = strings.TrimPrefix(args[0], "--server=")
		args = args[1:]
	}
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		r.printHelp()
		return nil
	}
	if args[0] == "--version" || args[0] == "version" {
		fmt.Fprintf(r.Out, "agent-orchestrator %s\n", Version)
		return nil
	}
	if args[0] == "serve" {
		return r.serve(ctx, args[1:])
	}
	if args[0] == "accept" {
		return r.accept(ctx, args[1:])
	}
	apiClient, err := client.New(server)
	if err != nil {
		return err
	}
	if token, ok := r.LookupEnv(config.EnvAPIToken); ok {
		apiClient.SetToken(token)
	}
	switch args[0] {
	case "start":
		return r.start(ctx, apiClient, server, args[1:])
	case "run":
		return r.run(ctx, apiClient, args[1:])
	case "objective":
		return r.objective(ctx, apiClient, args[1:])
	case "task":
		return r.task(ctx, apiClient, args[1:])
	case "session":
		return r.session(ctx, apiClient, args[1:])
	case "provider":
		return r.provider(ctx, apiClient, args[1:])
	case "memory":
		return r.memory(ctx, apiClient, args[1:])
	case "doctor":
		return r.doctorOptions(ctx, apiClient, args[1:])
	case "tui":
		if len(args) != 1 {
			return errors.New("usage: agent-orchestrator tui")
		}
		return tui.Run(ctx, apiClient, server, Version)
	default:
		r.printHelp()
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func (r Runner) serve(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(r.Err)
	fs.Usage = func() {
		fmt.Fprintln(r.Out, "Usage: agent-orchestrator serve")
		fmt.Fprintln(r.Out, "Start the orchestration HTTP server.")
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected serve argument %q", fs.Arg(0))
	}
	if r.runServer != nil {
		return r.runServer(ctx)
	}
	if r.deployment != nil {
		return app.RunWithConfig(ctx, *r.deployment)
	}
	return app.Run(ctx)
}

func (r Runner) printHelp() {
	fmt.Fprintln(r.Out, `Agent Orchestrator

Usage: agent-orchestrator [--config PATH] [--server URL] <command>

Commands:
  setup                         Guided provider and local deployment setup
  start                         Start/check daemon, run doctor and launch TUI
  serve                         Start the orchestration HTTP server
  run                           Run a task in a git worktree, then test the result
  accept TASK_ID                Merge the result of a run and remove its worktree
  objective start               Divide a larger goal between agents (see objective --help)
  task create                   Create and start a task
  session get <session_id>      Show a session
  session cancel <session_id>  Interrupt a session
  session list                  List sessions
  session logs <session_id>     Stream live session events
  provider list                 Show provider availability
  memory create                 Store a memory record
  memory get <memory_id>        Show a memory record
  memory search                 Search memories
  memory archive <memory_id>    Archive a memory
  memory delete <memory_id>     Delete a memory explicitly
  doctor [--probe=false]         Check server and provider readiness without a model request
  doctor --test-model NAME --confirm-cost  Explicit real model test (possible charges)
  tui                           Open the interactive terminal dashboard
  version                       Show CLI version

Server URL: --server URL or ORCHESTRATOR_SERVER_URL (default http://127.0.0.1:8080)
Events are live-only and cannot be replayed after disconnection or restart.`)
}

func (r Runner) task(ctx context.Context, c *client.Client, args []string) error {
	if len(args) == 0 || args[0] != "create" {
		return errors.New("usage: agent-orchestrator task create --description TEXT [--provider NAME] [--workdir DIR] [--json]")
	}
	fs := flag.NewFlagSet("task create", flag.ContinueOnError)
	fs.SetOutput(r.Err)
	description := fs.String("description", "", "task description")
	provider := fs.String("provider", "codex", "agent provider")
	workdir := fs.String("workdir", ".", "working directory")
	jsonOutput := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected task create argument %q", fs.Arg(0))
	}
	if strings.TrimSpace(*description) == "" {
		return errors.New("--description is required")
	}
	name, err := domain.ParseAgentProvider(*provider)
	if err != nil {
		return err
	}
	abs, err := filepath.Abs(*workdir)
	if err != nil {
		return fmt.Errorf("resolve working directory: %w", err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return fmt.Errorf("inspect working directory: %w", err)
	}
	if !info.IsDir() {
		return errors.New("--workdir must point to a directory")
	}
	id, err := client.NewTaskID()
	if err != nil {
		return err
	}
	task := domain.Task{ID: id, Description: *description, Provider: name, WorkingDirectory: abs, CreatedAt: time.Now().UTC()}
	resp, err := c.CreateTask(ctx, task)
	if err != nil {
		return startFailure(ctx, c, task.ID, err)
	}
	if *jsonOutput {
		return writeJSON(r.Out, resp)
	}
	fmt.Fprintln(r.Out, "Task accepted. Execution may still be in progress.")
	fmt.Fprintf(r.Out, "\nSession ID : %s\nProvider   : %s\nStatus     : %s\n\nStream events:\nagent-orchestrator session logs %s\n", resp.Session.ID, resp.Session.Provider, resp.Session.Status, resp.Session.ID)
	return nil
}

func (r Runner) session(ctx context.Context, c *client.Client, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: agent-orchestrator session <get|cancel|list|logs>")
	}
	switch args[0] {
	case "list":
		if len(args) > 2 {
			return errors.New("usage: agent-orchestrator session list [--json]")
		}
		items, err := c.ListSessions(ctx)
		if err != nil {
			return err
		}
		if len(args) > 1 && args[1] == "--json" {
			return writeJSON(r.Out, items)
		}
		if len(args) > 1 {
			return fmt.Errorf("unknown session list option %q", args[1])
		}
		if len(items) == 0 {
			fmt.Fprintln(r.Out, "No sessions.")
			return nil
		}
		fmt.Fprintf(r.Out, "%-28s %-10s %-20s %s\n", "SESSION ID", "PROVIDER", "STATUS", "UPDATED")
		for _, item := range items {
			fmt.Fprintf(r.Out, "%-28s %-10s %-20s %s\n", item.ID, item.Provider, item.Status, item.UpdatedAt.Local().Format(time.RFC3339))
		}
		return nil
	case "get":
		if len(args) < 2 || len(args) > 3 || (len(args) == 3 && args[2] != "--json") {
			return errors.New("usage: agent-orchestrator session get <session_id> [--json]")
		}
		s, err := c.GetSession(ctx, domain.SessionID(args[1]))
		if err != nil {
			return err
		}
		if len(args) == 3 {
			return writeJSON(r.Out, s)
		}
		fmt.Fprintf(r.Out, "Session: %s\n\nProvider     %s\nStatus       %s\nCreated      %s\nUpdated      %s\n", s.ID, s.Provider, s.Status, s.CreatedAt.Format(time.RFC3339), s.UpdatedAt.Format(time.RFC3339))
		if s.Error != nil {
			fmt.Fprintf(r.Out, "Error        %s\n", s.Error.Message)
		}
		if s.Usage != nil {
			fmt.Fprintf(r.Out, "Tokens       %s\n", usageText(*s.Usage))
		}
		if s.Status.Terminal() {
			fmt.Fprintln(r.Out, "\nThis session is terminal.")
		}
		return nil
	case "cancel":
		if len(args) < 2 || len(args) > 3 || (len(args) == 3 && args[2] != "--json") {
			return errors.New("usage: agent-orchestrator session cancel <session_id> [--json]")
		}
		result, err := c.CancelSession(ctx, domain.SessionID(args[1]))
		if err != nil {
			return err
		}
		if len(args) == 3 {
			return writeJSON(r.Out, result)
		}
		if result.AlreadyTerminal {
			fmt.Fprintf(r.Out, "Session %s is already terminal (%s).\n", result.Session.ID, result.Session.Status)
		} else {
			fmt.Fprintf(r.Out, "Cancellation accepted for session %s; current status: %s. Provider acknowledgment: %s. Acceptance records the request, not termination.\n", result.Session.ID, result.Session.Status, acknowledgmentLabel(result.ProviderAcknowledgmentStatus))
		}
		return nil
	case "logs":
		if len(args) != 2 {
			return errors.New("usage: agent-orchestrator session logs <session_id>")
		}
		fmt.Fprintln(r.Err, "Streaming live events; events are not replayable. Press Ctrl+C to stop.")
		err := c.StreamEvents(ctx, domain.SessionID(args[1]), func(event client.Event) error {
			stamp := event.Timestamp
			if stamp.IsZero() {
				stamp = time.Now()
			}
			payload := strings.TrimSpace(client.TerminalSafe(event.Payload))
			if payload != "" && payload != "null" {
				fmt.Fprintf(r.Out, "[%s] %s %s\n", stamp.Local().Format("15:04:05"), event.Type, payload)
			} else {
				fmt.Fprintf(r.Out, "[%s] %s\n", stamp.Local().Format("15:04:05"), event.Type)
			}
			return nil
		})
		if err == nil {
			fmt.Fprintln(r.Out, "Event stream ended.")
		}
		return err
	default:
		return fmt.Errorf("unknown session command %q", args[0])
	}
}

func acknowledgmentLabel(status string) string {
	if status == "" {
		return "unknown"
	}
	return status
}

func (r Runner) provider(ctx context.Context, c *client.Client, args []string) error {
	if len(args) < 1 || args[0] != "list" || len(args) > 2 || (len(args) == 2 && args[1] != "--json") {
		return errors.New("usage: agent-orchestrator provider list [--json]")
	}
	items, err := c.ListProviders(ctx)
	if err != nil {
		return err
	}
	if len(args) > 1 && args[1] == "--json" {
		return writeJSON(r.Out, items)
	}
	for _, item := range items {
		status := "unavailable (not configured)"
		if item.Available {
			status = "registered; readiness unverified"
			if item.Readiness != nil {
				status = fmt.Sprintf("registered; auth=%s session=%s model=%s ready=%t", item.Readiness.Authentication.State, item.Readiness.Session.State, item.Readiness.Model.State, item.Readiness.Ready)
			}
		}
		fmt.Fprintf(r.Out, "%-10s %s\n", readiness.Label(item.Name, item.Readiness), status)
	}
	return nil
}

func (r Runner) doctor(ctx context.Context, c *client.Client) error {
	fmt.Fprintf(r.Out, "Server URL: %s\n", c.BaseURL())
	response, err := c.Health(ctx)
	if err != nil {
		return fmt.Errorf("server health check failed: %w", err)
	}
	fmt.Fprintf(r.Out, "Health: %s\n", response.Status)
	report, err := c.Diagnostics(ctx, false)
	if err != nil {
		return fmt.Errorf("server is alive, but operational diagnostics are unavailable: %w", err)
	}
	return r.printDiagnostics(report)
}

func (r Runner) memory(ctx context.Context, c *client.Client, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: agent-orchestrator memory <create|get|search|archive|delete>")
	}
	switch args[0] {
	case "create":
		fs := flag.NewFlagSet("memory create", flag.ContinueOnError)
		fs.SetOutput(r.Err)
		scope := fs.String("scope", "global", "global, task, or session scope")
		scopeID := fs.String("scope-id", "", "task or session ID for scoped memories")
		kind := fs.String("type", "semantic", "working, episodic, or semantic")
		content := fs.String("content", "", "memory content")
		summary := fs.String("summary", "", "short summary")
		source := fs.String("source", "user", "user, agent, tool, or system")
		confidence := fs.Float64("confidence", 1, "confidence from 0 to 1")
		importance := fs.Int("importance", 3, "importance from 1 to 5")
		tags := fs.String("tags", "", "comma-separated tags")
		metadata := fs.String("metadata", "{}", "JSON object metadata")
		expiresIn := fs.Duration("expires-in", 0, "working memory lifetime, for example 24h")
		jsonOutput := fs.Bool("json", false, "print JSON")
		if err := fs.Parse(args[1:]); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil
			}
			return err
		}
		if fs.NArg() > 0 {
			return fmt.Errorf("unexpected argument %q", fs.Arg(0))
		}
		if strings.TrimSpace(*content) == "" {
			return errors.New("--content is required")
		}
		if !json.Valid([]byte(*metadata)) {
			return errors.New("--metadata must be valid JSON")
		}
		var expiry *time.Time
		if *expiresIn != 0 {
			if *expiresIn < 0 {
				return errors.New("--expires-in must be positive")
			}
			value := time.Now().UTC().Add(*expiresIn)
			expiry = &value
		}
		request := client.MemoryCreateRequest{Scope: domain.MemoryScope(*scope), ScopeID: *scopeID, Type: domain.MemoryType(*kind), Content: *content, Summary: *summary, Source: domain.MemorySource(*source), Confidence: *confidence, Importance: *importance, Tags: splitCSV(*tags), Metadata: json.RawMessage(*metadata), ExpiresAt: expiry}
		value, err := c.CreateMemory(ctx, request)
		if err != nil {
			return err
		}
		if *jsonOutput {
			return writeJSON(r.Out, value)
		}
		fmt.Fprintf(r.Out, "Memory stored.\n\nMemory ID  : %s\nScope      : %s\nType       : %s\nImportance : %d\n", value.ID, value.Scope, value.Type, value.Importance)
		return nil
	case "get":
		if len(args) < 2 || len(args) > 3 || (len(args) == 3 && args[2] != "--json") {
			return errors.New("usage: agent-orchestrator memory get <memory_id> [--json]")
		}
		value, err := c.GetMemory(ctx, domain.MemoryID(args[1]))
		if err != nil {
			return err
		}
		if len(args) == 3 {
			return writeJSON(r.Out, value)
		}
		fmt.Fprintf(r.Out, "Memory: %s\n\nScope      %s %s\nType       %s\nSource     %s\nImportance %d\nConfidence %.2f\nCreated    %s\nUpdated    %s\nContent:\n%s\n", value.ID, value.Scope, value.ScopeID, value.Type, value.Source, value.Importance, value.Confidence, value.CreatedAt.Format(time.RFC3339), value.UpdatedAt.Format(time.RFC3339), value.Content)
		return nil
	case "search":
		fs := flag.NewFlagSet("memory search", flag.ContinueOnError)
		fs.SetOutput(r.Err)
		query := fs.String("query", "", "lexical search terms")
		scope := fs.String("scope", "", "optional scope filter")
		scopeID := fs.String("scope-id", "", "scope identifier")
		kind := fs.String("type", "", "optional memory type")
		tags := fs.String("tags", "", "required tags, comma-separated")
		minImportance := fs.Int("min-importance", 0, "minimum importance")
		limit := fs.Int("limit", 10, "maximum results")
		jsonOutput := fs.Bool("json", false, "print JSON")
		if err := fs.Parse(args[1:]); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil
			}
			return err
		}
		if fs.NArg() > 0 {
			return fmt.Errorf("unexpected argument %q", fs.Arg(0))
		}
		filter := domain.MemorySearchQuery{Query: *query, Scope: domain.MemoryScope(*scope), ScopeID: *scopeID, MinImportance: *minImportance, Limit: *limit, Tags: splitCSV(*tags)}
		if *kind != "" {
			filter.Types = []domain.MemoryType{domain.MemoryType(*kind)}
		}
		results, err := c.SearchMemories(ctx, filter)
		if err != nil {
			return err
		}
		if *jsonOutput {
			return writeJSON(r.Out, results)
		}
		if len(results) == 0 {
			fmt.Fprintln(r.Out, "No matching memories.")
			return nil
		}
		for _, result := range results {
			fmt.Fprintf(r.Out, "[%d] %s (%s/%s, importance %d)\n%s\n", result.Score, result.Memory.ID, result.Memory.Scope, result.Memory.Type, result.Memory.Importance, result.Memory.Summary)
			if result.Memory.Summary == "" {
				fmt.Fprintln(r.Out, result.Memory.Content)
			}
			fmt.Fprintf(r.Out, "  Why: %s\n\n", strings.Join(result.Reasons, ", "))
		}
		return nil
	case "archive":
		if len(args) != 2 {
			return errors.New("usage: agent-orchestrator memory archive <memory_id>")
		}
		value, err := c.ArchiveMemory(ctx, domain.MemoryID(args[1]))
		if err != nil {
			return err
		}
		fmt.Fprintf(r.Out, "Archived memory %s.\n", value.ID)
		return nil
	case "delete":
		if len(args) != 2 {
			return errors.New("usage: agent-orchestrator memory delete <memory_id>")
		}
		if err := c.DeleteMemory(ctx, domain.MemoryID(args[1])); err != nil {
			return err
		}
		fmt.Fprintf(r.Out, "Deleted memory %s.\n", args[1])
		return nil
	default:
		return fmt.Errorf("unknown memory command %q", args[0])
	}
}

func splitCSV(value string) []string {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	parts := strings.Split(value, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if item := strings.TrimSpace(part); item != "" {
			out = append(out, item)
		}
	}
	return out
}

func writeJSON(out io.Writer, value any) error {
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}
