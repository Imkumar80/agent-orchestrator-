package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Imkumar80/agent-orchestrator-/internal/cli/client"
	"github.com/Imkumar80/agent-orchestrator-/internal/config"
	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
	"github.com/Imkumar80/agent-orchestrator-/internal/objective"
	"github.com/Imkumar80/agent-orchestrator-/internal/storage/sqlite"
)

const objectiveUsage = `usage: agent-orchestrator objective <command>

  start --description TEXT [options] [-- TEST_COMMAND [ARGS...]]
                     Plan an objective and show the plan. Nothing else runs yet
  approve ID [--assign TASK=AGENT]
                     Approve the plan and run it, optionally with other agents
  show ID [--json]   Show the plan, progress, token use and what needs you
  log ID [--activity]
                     Show the history, or the tools that the agents used
  context ID [--of NAME] [--json]
                     List what each agent was given, or show one in full
  list               List objectives
  resume ID [--retry TASK] [--budget TOKENS]
                     Continue a stopped objective, or start failed tasks again
  replan ID --reason TEXT
                     Ask for a new plan for the unfinished tasks, or for changes
                     to a verified result
  review ID [--agent NAME]
                     Let an agent review the verified result
  findings ID [--finding F1] [--json]
                     Show the reviews, or one finding in full
  fix ID [--finding F1]... [--agent NAME]
                     Have findings fixed: all open defects, or the named ones
  dismiss ID --finding F1 --reason TEXT
                     Record that a finding needs no fix
  memory             What later objectives of a project should know
  cancel ID          Stop it. Its work is kept
  accept ID          Merge the verified result into the current branch
  reject ID          Delete its worktrees and branches

Without TEST_COMMAND, the one that setup saved for this repository is used.
TEST_COMMAND runs the agents' code with your own permissions, outside any sandbox.`

const objectiveStartUsage = "usage: agent-orchestrator objective start --description TEXT [--agents NAME,NAME] [--plan FILE] [--yes] [--repo DIR] [--parallel N] [--attempts N] [--budget TOKENS] [--replans N] [--repairs N] [--reviews N] [--reviewer NAME] [--test-timeout DURATION] [--agent-timeout DURATION] [-- TEST_COMMAND [ARGS...]]"

func objectiveFolder() (string, error) {
	cache, err := os.UserCacheDir()
	return filepath.Join(cache, "agent-orchestrator"), err
}

func (r Runner) objective(ctx context.Context, c *client.Client, args []string) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprintln(r.Out, objectiveUsage)
		return nil
	}
	folder, err := objectiveFolder()
	if err != nil {
		return err
	}
	store, err := objective.OpenStore(ctx, filepath.Join(folder, "objectives.db"))
	if err != nil {
		return err
	}
	defer store.Close()
	command, args := args[0], args[1:]
	switch command {
	case "start":
		return r.objectiveStart(ctx, c, store, args)
	case "list":
		return r.objectiveList(ctx, store)
	case "memory":
		return r.objectiveMemory(ctx, store, args)
	case "approve", "show", "log", "resume", "replan", "cancel", "accept", "reject", "review", "findings", "fix", "dismiss", "context":
	default:
		return fmt.Errorf("unknown objective command %q\n%s", command, objectiveUsage)
	}

	fs := flag.NewFlagSet("objective "+command, flag.ContinueOnError)
	fs.SetOutput(r.Err)
	fs.Usage = func() { fmt.Fprintln(r.Out, objectiveUsage) }
	var retry []string
	var asJSON, tools bool
	var agent, of string
	var findings list
	var budget int64 = -1
	var reason string
	assign := map[string]string{}
	switch command {
	case "approve":
		fs.Func("assign", "TASK=AGENT: let another allowed agent do a task (repeatable)", func(text string) error {
			task, agent, ok := strings.Cut(text, "=")
			if !ok {
				return errors.New("use TASK=AGENT")
			}
			assign[task] = agent
			return nil
		})
	case "show":
		fs.BoolVar(&asJSON, "json", false, "print JSON")
	case "log":
		fs.BoolVar(&tools, "activity", false, "show the tools that the agents used")
	case "context":
		fs.StringVar(&of, "of", "", "one agent's work, as listed without this option")
		fs.BoolVar(&asJSON, "json", false, "print JSON")
	case "review":
		fs.StringVar(&agent, "agent", "", "the reviewer (default: the one chosen at the start)")
	case "findings":
		fs.Var(&findings, "finding", "show only this one, in full")
		fs.BoolVar(&asJSON, "json", false, "print JSON")
	case "fix":
		fs.Var(&findings, "finding", "a finding to fix (repeatable)")
		fs.StringVar(&agent, "agent", "", "who fixes it (default: the agent whose task it was)")
	case "dismiss":
		fs.Var(&findings, "finding", "a finding that needs no fix (repeatable)")
		fs.StringVar(&reason, "reason", "", "why not")
	case "resume":
		fs.Func("retry", "failed or uncertain task to start again (repeatable)", func(id string) error { retry = append(retry, id); return nil })
		fs.Int64Var(&budget, "budget", -1, "new total token budget (0: no limit)")
	case "replan":
		fs.StringVar(&reason, "reason", "", "what the new plan should do differently")
	}
	// The ID may come before or after the options.
	id := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		id, args = args[0], args[1:]
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if id == "" && fs.NArg() == 1 {
		id = fs.Arg(0)
	} else if id == "" || fs.NArg() > 0 {
		return errors.New(objectiveUsage)
	}
	o, err := store.Load(ctx, id)
	if err != nil {
		return err
	}
	switch command {
	case "show":
		return r.objectiveShow(ctx, store, o, asJSON)
	case "findings":
		if len(findings) > 1 {
			return errors.New("name one finding")
		}
		return r.objectiveFindings(o, findings.String(), asJSON)
	case "context":
		return r.objectiveContext(o, of, asJSON)
	case "log":
		if tools {
			traces, err := store.Traces(ctx, id)
			for _, t := range traces {
				fmt.Fprintf(r.Out, "%s  %s  %-18s %s\n", t.Time.Local().Format("15:04:05"), t.Attempt, t.Kind, safe(t.Text))
			}
			return err
		}
		events, err := store.Events(ctx, id)
		for _, event := range events {
			r.logEvent(event)
		}
		return err
	case "cancel":
		if o.Status.Ended() || o.Status == objective.Verified {
			return fmt.Errorf("objective %s is %s; use reject to delete its work", id, o.Status)
		}
		if err := store.RequestCancel(ctx, id); err != nil {
			return err
		}
	}

	// Everything below changes the objective, so only one process may do it.
	lock, err := lockObjective(folder, id)
	if errors.Is(err, sqlite.ErrDatabaseLocked) {
		if command == "cancel" {
			fmt.Fprintf(r.Out, "Asked the process that runs %s to stop. Follow it with 'agent-orchestrator objective show %s'.\n", id, id)
			return nil
		}
		return fmt.Errorf("another command is working on %s", id)
	}
	if err != nil {
		return err
	}
	defer lock.Close()
	if o, err = store.Load(ctx, id); err != nil { // It may have changed before the lock.
		return err
	}
	human := func(text string) objective.Event {
		return objective.Event{Time: time.Now().UTC(), Kind: objective.KindHuman, Message: text}
	}
	switch command {
	case "cancel":
		return r.cancelIdle(ctx, c, store, o, human("cancelled"))
	case "reject":
		if o.Status == objective.Accepted || o.Status == objective.Rejected {
			return fmt.Errorf("objective %s is already %s", id, o.Status)
		}
		if err := stopLeftovers(ctx, c, o, true); err != nil {
			return err
		}
		if err := o.Clean(ctx, false); err != nil {
			return fmt.Errorf("some of its work could not be deleted; try again: %w", err)
		}
		o.Status, o.Reason = objective.Rejected, ""
		fmt.Fprintf(r.Out, "Rejected %s and deleted its worktrees and branches. Your own branch was not changed.\n", id)
		return store.Save(ctx, o, human("rejected"))
	case "accept":
		return r.objectiveAccept(ctx, store, o, human("accepted"))
	}

	// The program may have been removed since the objective was created.
	if command == "approve" || command == "resume" || command == "replan" || command == "fix" {
		if err := checkTestCommand(ctx, o.Repository, "", o.Test); err != nil {
			return notStarted("Objective execution", err)
		}
	}
	if command == "review" || command == "fix" || command == "dismiss" {
		if agent != "" {
			name, err := domain.ParseAgentProvider(agent)
			if err != nil {
				return err
			}
			agent = string(name)
		}
		note, again, err := objectiveReviewStep(o, command, findings, agent, reason)
		if err != nil {
			return err
		}
		if again { // Nothing is saved if it could not start anyway.
			if err := checkAgents(ctx, c, o.AgentsNeeded()); err != nil {
				return err
			}
		}
		if err := store.Save(ctx, o, human(note)); err != nil || !again {
			return err
		}
		return r.runObjective(ctx, c, store, o)
	}
	if o.Status.Ended() || o.Status == objective.Verified && command != "replan" {
		return fmt.Errorf("objective %s is %s", id, o.Status)
	}
	switch command {
	case "approve":
		if o.Status != objective.AwaitingApproval {
			return fmt.Errorf("objective %s has no plan that waits for approval; it is %s", id, o.Status)
		}
		note := "approved the plan"
		for task, agent := range assign {
			if err := o.Assign(task, domain.AgentProvider(agent)); err != nil {
				return err
			}
			note += fmt.Sprintf(", %s for %s", agent, task)
		}
		o.Status = objective.Running
		if err := store.Save(ctx, o, human(note)); err != nil {
			return err
		}
	case "replan":
		if strings.TrimSpace(reason) == "" {
			return errors.New("--reason is required")
		}
		o.Ask(reason)
		if err := store.Save(ctx, o, human("asked for a new plan: "+reason)); err != nil {
			return err
		}
	case "resume":
		if o.Status == objective.AwaitingApproval {
			return fmt.Errorf("the plan of %s needs your approval first: agent-orchestrator objective approve %s", id, id)
		}
		note := "resumed"
		for _, name := range retry {
			if err := o.Retry(name); err != nil {
				return err
			}
			note += ", retrying " + name
		}
		if budget >= 0 {
			o.Options.Budget = budget
			note += fmt.Sprintf(", budget %d", budget)
		}
		if err := store.Save(ctx, o, human(note)); err != nil {
			return err
		}
	}
	return r.runObjective(ctx, c, store, o)
}

func lockObjective(folder, id string) (*os.File, error) {
	folder = filepath.Join(folder, "objectives")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return nil, err
	}
	return sqlite.LockDatabase(filepath.Join(folder, id))
}

func (r Runner) objectiveStart(ctx context.Context, c *client.Client, store *objective.Store, args []string) error {
	fs := flag.NewFlagSet("objective start", flag.ContinueOnError)
	fs.SetOutput(r.Err)
	fs.Usage = func() { fmt.Fprintln(r.Out, objectiveStartUsage) }
	description := fs.String("description", "", "the objective")
	agents := fs.String("agents", "codex", "agents that may be used, separated by commas; the first one plans")
	planFile := fs.String("plan", "", "use the plan in this JSON file instead of asking an agent")
	yes := fs.Bool("yes", false, "run the first plan without asking; revised plans still need approval")
	repo := fs.String("repo", ".", "git repository")
	testTimeout := fs.Duration("test-timeout", 30*time.Minute, "stop the test command after this long (0: no limit)")
	agentTimeout := fs.Duration("agent-timeout", 30*time.Minute, "stop an agent that works on one task for this long (0: no limit)")
	var options objective.Options
	fs.IntVar(&options.Parallel, "parallel", 3, "maximum agents at the same time")
	fs.IntVar(&options.Attempts, "attempts", 3, "maximum attempts for each task")
	fs.IntVar(&options.Replans, "replans", 1, "how often agents may ask for a new plan")
	fs.IntVar(&options.Repairs, "repairs", 1, "maximum repair tasks after a failed final test")
	fs.IntVar(&options.Reviews, "reviews", 0, "let an agent review the verified work, and again after fixes, at most this often")
	reviewer := fs.String("reviewer", "", "the agent that reviews (default: the last of --agents)")
	fs.Int64Var(&options.Budget, "budget", 0, "stop once this many tokens are used in total (0: no limit)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	test := fs.Args()
	if strings.TrimSpace(*description) == "" || len(test) == 0 && (r.project == nil || len(r.project.TestCommand) == 0) {
		return errors.New(objectiveStartUsage)
	}
	if options.Parallel < 1 || options.Attempts < 1 || options.Replans < 0 || options.Repairs < 0 || options.Reviews < 0 || options.Budget < 0 || *testTimeout < 0 || *agentTimeout < 0 {
		return errors.New("--parallel and --attempts must be at least 1; the other limits must not be negative")
	}
	var names []domain.AgentProvider
	for _, text := range strings.Split(*agents, ",") {
		name, err := domain.ParseAgentProvider(text)
		if err != nil {
			return err
		}
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	var reviews domain.AgentProvider
	if *reviewer != "" {
		name, err := domain.ParseAgentProvider(*reviewer)
		if err != nil {
			return err
		}
		if reviews = name; options.Reviews == 0 {
			return errors.New("--reviewer needs --reviews")
		}
	}
	if err := checkAgents(ctx, c, (&objective.Objective{Agents: names, Reviewer: reviews}).AgentsNeeded()); err != nil {
		return err
	}
	root, err := git(ctx, *repo, "rev-parse", "--show-toplevel")
	if err != nil {
		return fmt.Errorf("use this command inside a Git repository, or name one with --repo: %w", err)
	}
	base, err := git(ctx, root, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return fmt.Errorf("the repository needs at least one commit: %w", err)
	}
	if dirty, err := git(ctx, root, "status", "--porcelain"); err != nil {
		return err
	} else if dirty != "" {
		fmt.Fprintln(r.Err, "warning: uncommitted changes are not included; the agents start from the last commit")
	}
	worktrees, err := config.WorktreeRoot()
	if err != nil {
		return err
	}
	var plan objective.Plan
	if *planFile != "" {
		data, err := os.ReadFile(*planFile)
		if err != nil {
			return err
		}
		if plan, err = objective.ParsePlan(data, names, nil, nil, false); err != nil {
			return err
		}
	}
	if len(test) == 0 {
		if test = r.projectTest(root); test == nil {
			return fmt.Errorf("setup saved a test command only for %s; name one for this repository after --", r.project.Workspace)
		}
	}
	if err := checkTestCommand(ctx, root, base, test); err != nil {
		return notStarted("Objective execution", err)
	}
	for _, t := range plan.Tasks {
		if len(t.Verify) == 0 {
			continue
		}
		// Another task may create a script that it names, so paths are not checked.
		if err := checkTestCommand(ctx, root, "", t.Verify); err != nil {
			return notStarted("Objective execution", fmt.Errorf("task %s: %w", t.ID, err))
		}
	}
	id, err := objective.NewID()
	if err != nil {
		return err
	}
	folder, err := objectiveFolder()
	if err != nil {
		return err
	}
	lock, err := lockObjective(folder, id)
	if err != nil {
		return err
	}
	defer lock.Close()
	o := &objective.Objective{
		ID: id, Description: *description, Repository: root, Base: base, Head: base, Worktrees: worktrees, Agents: names, Reviewer: reviews, Project: objective.Project(ctx, root),
		Test: test, TestTimeout: *testTimeout, AgentTimeout: *agentTimeout, Options: options, Status: objective.Planning, CreatedAt: time.Now().UTC(),
	}
	created := objective.Event{Time: o.CreatedAt, Kind: objective.KindHuman, Message: "created the objective"}
	if err := store.Save(ctx, o, created); err != nil {
		return err
	}
	fmt.Fprintf(r.Out, "Objective %s\n", id)
	engine := r.engine(ctx, c, store)
	if *planFile != "" {
		engine.Adopt(o, plan)
	} else if err := engine.Plan(ctx, o); err != nil {
		return err
	}
	if *yes && o.Status == objective.AwaitingApproval {
		r.printPlan(o)
		o.Status = objective.Running
		if err := store.Save(ctx, o, objective.Event{Time: time.Now().UTC(), Kind: objective.KindHuman, Message: "approved the first plan with --yes"}); err != nil {
			return err
		}
		return r.runObjective(ctx, c, store, o)
	}
	return r.objectiveResult(o)
}

func checkAgents(ctx context.Context, c *client.Client, names []domain.AgentProvider) error {
	healthCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if _, err := c.Health(healthCtx); err != nil {
		return fmt.Errorf("server at %s is unreachable; start it with 'agent-orchestrator serve'", c.BaseURL())
	}
	for _, name := range names {
		available, _, err := lookUp(ctx, c, name)
		if err != nil {
			return err
		}
		if !available {
			return fmt.Errorf("provider %q is not enabled on the server; see 'agent-orchestrator provider list'", name)
		}
	}
	return nil
}

// runObjective plans or works until the objective is finished or needs a person.
func (r Runner) runObjective(ctx context.Context, c *client.Client, store *objective.Store, o *objective.Objective) error {
	if err := checkAgents(ctx, c, o.AgentsNeeded()); err != nil {
		return err
	}
	planning := o.Revise != "" || len(o.Tasks) == 0
	if err := stopLeftovers(ctx, c, o, planning); err != nil {
		return err
	}
	engine := r.engine(ctx, c, store)
	var err error
	if planning {
		err = engine.Plan(ctx, o)
	} else {
		fmt.Fprintln(r.Err, "note: the test command runs the agents' code with your permissions, outside any sandbox")
		err = engine.Run(ctx, o)
	}
	if err != nil {
		return fmt.Errorf("objective %s stopped: %w", o.ID, err)
	}
	return r.objectiveResult(o)
}

// printFailures names the agent and session behind each failure.
func (r Runner) printFailures(o *objective.Objective) {
	show := func(name string, attempts []objective.Attempt, reason string) {
		if len(attempts) == 0 {
			return
		}
		last := attempts[len(attempts)-1]
		session := ""
		if last.SessionID != "" {
			session = ", session " + string(last.SessionID)
		}
		fmt.Fprintf(r.Out, "\nFailed: %s\nProvider: %s%s\n%s\n", name, last.Agent, session, safe(cmp.Or(reason, last.Reason)))
	}
	if len(o.Tasks) == 0 {
		show("planning", o.Planning, "")
	}
	for _, t := range o.Tasks {
		if t.Status == objective.TaskFailed {
			show("task "+t.ID, t.Attempts, t.Error)
		}
	}
}

// objectiveResult shows what a person has to do next. A failed or stopped
// objective is an error, so scripts notice it.
func (r Runner) objectiveResult(o *objective.Objective) error {
	switch o.Status {
	case objective.AwaitingApproval:
		r.printPlan(o)
		fmt.Fprintf(r.Out, "\nNothing runs before you approve it.\nTo run it:   agent-orchestrator objective approve %s\nTo change it: agent-orchestrator objective replan %s --reason \"...\"\nTo drop it:  agent-orchestrator objective reject %s\n", o.ID, o.ID, o.ID)
		return nil
	case objective.Verified:
		usage, known := o.Usage()
		folder, err := objectiveFolder()
		if err != nil {
			return err
		}
		// accept reads the run log to see that the work passed.
		record := runRecord{
			Time: o.CreatedAt, TaskID: domain.TaskID(o.ID), Repository: o.Repository, Commit: o.Base, Description: o.Description, Provider: o.Agents[0],
			Attempts: 1, Seconds: int(o.Worked.Seconds()), TotalTokens: usage.Total(), NewInput: usage.InputTokens - usage.CachedInputTokens,
			CachedInput: usage.CachedInputTokens, OutputTokens: usage.OutputTokens, TokensKnown: known, Passed: true,
		}
		if err := appendRunRecord(filepath.Join(folder, "runs.jsonl"), record); err != nil {
			return err
		}
		reviewed := ""
		if len(o.Reviews) > 0 || o.Options.Reviews > 0 {
			r.printReviews(o)
			reviewed = "Review    " + o.ReviewState() + "\n"
			if open := len(openFindings(o)); open > 0 {
				reviewed += fmt.Sprintf("          %d finding(s) are open. Read them:  agent-orchestrator objective findings %s\n          Have them fixed: agent-orchestrator objective fix %s\n", open, o.ID, o.ID)
			}
		}
		fmt.Fprintf(r.Out, "\nResult    VERIFIED, not merged\nTokens    %s\n%sTo review: git diff %.12s %s\nTo keep:   agent-orchestrator objective accept %s\nTo change: agent-orchestrator objective replan %s --reason \"...\"\nTo drop:   agent-orchestrator objective reject %s\n", tokensText(o), reviewed, o.Base, o.Branch(), o.ID, o.ID, o.ID)
		return nil
	default:
		r.printFailures(o)
		fmt.Fprintf(r.Out, "\nResult    %s\nTokens    %s\nDetails:   agent-orchestrator objective show %s\n", strings.ToUpper(string(o.Status)), tokensText(o), o.ID)
		return fmt.Errorf("objective %s is %s: %s", o.ID, o.Status, safe(o.Reason))
	}
}

func tokensText(o *objective.Objective) string {
	usage, known := o.Usage()
	if known {
		return usage.Text()
	}
	return usage.Text() + ", some not reported"
}

func (r Runner) objectiveAccept(ctx context.Context, store *objective.Store, o *objective.Objective, decision objective.Event) error {
	if o.Status != objective.Verified {
		return fmt.Errorf("objective %s is %s; only a verified one can be accepted", o.ID, o.Status)
	}
	head, err := git(ctx, o.Repository, "rev-parse", "--verify", "refs/heads/"+o.Branch())
	if err != nil {
		return err
	}
	if head != o.VerifiedCommit {
		return fmt.Errorf("%s changed after it was verified (%.12s, now %.12s), so it was not merged", o.Branch(), o.VerifiedCommit, head)
	}
	if open := len(openFindings(o)); open > 0 {
		fmt.Fprintf(r.Err, "warning: you are accepting this with %d open review finding(s)\n", open)
	}
	if err := r.accept(ctx, []string{"--repo", o.Repository, o.ID}); err != nil {
		return err
	}
	o.Status, o.Reason = objective.Accepted, ""
	if err := store.Save(ctx, o, decision); err != nil {
		return err
	}
	if err := o.Clean(ctx, false); err != nil {
		fmt.Fprintf(r.Err, "warning: the work was merged, but some leftovers could not be deleted: %v\n", err)
	}
	return nil
}

// cancelIdle cancels an objective that no process is working on. An agent that a
// crashed process left behind is stopped too.
func (r Runner) cancelIdle(ctx context.Context, c *client.Client, store *objective.Store, o *objective.Objective, decision objective.Event) error {
	if o.Status.Ended() {
		fmt.Fprintf(r.Out, "Objective %s is %s.\n", o.ID, o.Status)
		return nil
	}
	if err := stopLeftovers(ctx, c, o, true); err != nil {
		return err
	}
	if o.OnlyReviewLeft() {
		o.SkipReview("you cancelled it")
		fmt.Fprintf(r.Out, "Cancelled the review or fix of %s. The work itself is verified and waits for your decision.\n", o.ID)
		return errors.Join(store.Save(ctx, o, decision), store.ClearCancel(ctx, o.ID))
	}
	o.Status, o.Reason = objective.Cancelled, "you cancelled it; its work is kept until you reject it"
	fmt.Fprintf(r.Out, "Cancelled %s. Its work is kept until you use 'agent-orchestrator objective reject %s'.\n", o.ID, o.ID)
	return store.Save(ctx, o, decision)
}

// stopLeftovers stops agents that may still run although nobody waits for them.
// open includes those that resuming would otherwise go back to.
func stopLeftovers(ctx context.Context, c *client.Client, o *objective.Objective, open bool) error {
	attempts := slices.Clone(o.Planning)
	for _, t := range o.Tasks {
		attempts = append(attempts, t.Attempts...)
	}
	for _, review := range o.Reviews {
		if review.Attempt.TaskID != "" {
			attempts = append(attempts, review.Attempt)
		}
	}
	for _, a := range attempts {
		if a.Outcome != "unknown" && (a.Outcome != "" || !open) {
			continue
		}
		if err := c.StopTask(ctx, a.TaskID); err != nil {
			return fmt.Errorf("an agent may still be working on %s, and the server could not confirm that it stopped; start the server and try again: %w", o.ID, err)
		}
	}
	return nil
}

func (r Runner) engine(ctx context.Context, c *client.Client, store *objective.Store) *objective.Engine {
	return &objective.Engine{Store: store, Agents: serverAgents{ctx, c}, Log: r.logEvent, Poll: runPollInterval,
		Test: func(ctx context.Context, dir string, command []string, timeout time.Duration) objective.TestResult {
			output, timedOut, err := runTest(ctx, io.Discard, dir, command, timeout)
			var exit *exec.ExitError
			switch {
			case err == nil:
				return objective.TestResult{Passed: true, Output: output}
			case timedOut:
				return objective.TestResult{Output: output, Err: fmt.Errorf("it took longer than %s; --test-timeout sets the limit", timeout)}
			case !errors.As(err, &exit):
				return objective.TestResult{Output: output, Err: err}
			}
			return objective.TestResult{Output: dropProgress(output)}
		}}
}

func (r Runner) logEvent(event objective.Event) {
	name := event.Task
	if name == "" {
		name = "-"
	}
	if event.Kind == objective.KindHuman {
		name = "you"
	}
	fmt.Fprintf(r.Out, "%s  %-16s %s\n", event.Time.Local().Format("15:04:05"), name, safe(event.Message))
}

// serverAgents runs agents through the server's API, whatever their provider.
type serverAgents struct {
	ctx context.Context
	c   *client.Client
}

func (s serverAgents) Continues(name domain.AgentProvider) bool {
	_, continues, err := lookUp(s.ctx, s.c, name)
	return err == nil && continues
}

func (s serverAgents) Run(ctx context.Context, request objective.Request) objective.Result {
	response, err := s.c.CreateTask(ctx, domain.Task{
		ID: request.TaskID, Description: request.Prompt, Provider: request.Agent, WorkingDirectory: request.Dir,
		CreatedAt: request.CreatedAt, ContinueSessionID: request.Continue,
	})
	if err != nil {
		result := objective.Result{Outcome: "unknown", Err: err}
		var answered *client.APIError
		switch {
		case errors.Is(err, client.ErrUnreachable):
			result.Outcome, result.Err = "not_started", fmt.Errorf("%w: %w", objective.ErrNoServer, err)
		case errors.As(err, &answered):
			result.Outcome, result.SessionID = "not_started", answered.SessionID
			result.Err = startFailure(ctx, s.c, request.TaskID, err)
		default:
			// The server may have started it, so try to stop it. What it did until
			// then is not known.
			result.Err = startFailure(ctx, s.c, request.TaskID, err)
		}
		return result
	}
	id := response.Session.ID
	request.Started(id)
	refusals := countRefusals(ctx, s.c, id, func(payload json.RawMessage) {
		if kind, text := activity(payload); kind != "" && request.Seen != nil {
			request.Seen(kind, text)
		}
	})
	session, stopped, _, err := waitForSession(ctx, s.c, id, request.Used)
	result := objective.Result{SessionID: id, Stopped: stopped || ctx.Err() != nil}
	if err != nil && ctx.Err() != nil {
		session, err = s.settled(ctx, id)
	}
	result.Refusals = refusals()
	if err != nil {
		result.Outcome, result.Err = "unknown", err
		return result
	}
	result.Outcome, result.Usage = string(session.Status), session.Usage
	if session.Error != nil {
		result.Err = errors.New(session.Error.Message)
	}
	return result
}

// settled waits until a session whose cancellation was requested has ended.
func (s serverAgents) settled(ctx context.Context, id domain.SessionID) (domain.Session, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	for {
		session, err := s.c.GetSession(ctx, id)
		if err == nil && session.Status.Terminal() {
			return session, nil
		}
		select {
		case <-time.After(runPollInterval):
		case <-ctx.Done():
			return session, fmt.Errorf("session %s was asked to stop, but that was not confirmed", id)
		}
	}
}
