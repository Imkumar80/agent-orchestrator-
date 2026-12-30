package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"strings"
	"time"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
	"github.com/Imkumar80/agent-orchestrator-/internal/objective"
)

// list collects the values of a repeatable option.
type list []string

func (l *list) String() string { return strings.Join(*l, ", ") }

func (l *list) Set(value string) error {
	*l = append(*l, value)
	return nil
}

// activity describes a tool use found in a session's event, or returns "".
// Other events, such as the agent's words, are not kept.
func activity(payload json.RawMessage) (kind, text string) {
	type action struct {
		Type, Title, Command, Status string
		ExitCode                     *int `json:"exit_code"`
		Changes                      []struct{ Path string }
	}
	var event struct {
		Kind, Decision string
		ToolKind       string `json:"tool_kind"`
		Data           json.RawMessage
	}
	if json.Unmarshal(payload, &event) != nil {
		return "", ""
	}
	var a action
	switch event.Kind {
	case "permission_request":
		return "permission", strings.TrimSpace(event.ToolKind + " " + event.Decision)
	case "tool_call", "tool_call_update":
		if json.Unmarshal(event.Data, &a) != nil {
			return "", ""
		}
		kind = "tool"
	default:
		var line struct {
			Type string
			Item action
		}
		if json.Unmarshal(event.Data, &line) != nil || line.Type != "item.completed" {
			return "", ""
		}
		a, kind = line.Item, line.Item.Type
		if kind == "agent_message" || kind == "reasoning" {
			return "", ""
		}
	}
	parts := []string{a.Command + a.Title}
	for _, change := range a.Changes {
		parts = append(parts, change.Path)
	}
	parts = append(parts, a.Status)
	if a.ExitCode != nil {
		parts = append(parts, fmt.Sprintf("exit code %d", *a.ExitCode))
	}
	text = strings.Join(strings.Fields(strings.Join(parts, " ")), " ")
	if text == "" {
		return "", ""
	}
	return kind, text
}

func openFindings(o *objective.Objective) (open []*objective.Finding) {
	for _, review := range o.Reviews {
		for _, f := range review.Findings {
			if f.Status == objective.FindingOpen && f.Actionable() {
				open = append(open, f)
			}
		}
	}
	return open
}

// printReviews says how each review ended, and lists what it found.
func (r Runner) printReviews(o *objective.Objective) {
	for _, review := range o.Reviews {
		outcome := string(review.Outcome)
		if outcome == "" {
			outcome = "not finished"
		}
		about := fmt.Sprintf("commit %.12s", review.Commit)
		if review.Commit != o.Head {
			about += ", not the current work"
		}
		cost := "tokens not reported"
		if review.Attempt.Usage != nil {
			cost = review.Attempt.Usage.TotalText() + " tokens"
		}
		if review.Outcome == objective.ReviewNotRun {
			cost = "no tokens"
		} else if review.Attempt.EndedAt != nil {
			cost += ", " + review.Attempt.EndedAt.Sub(review.Attempt.StartedAt).Round(time.Second).String()
		}
		fmt.Fprintf(r.Out, "\nReview %d  %s by %s (%s; %s; model and price not reported)\n", review.Round, strings.ToUpper(strings.ReplaceAll(outcome, "_", " ")), review.Attempt.Agent, about, cost)
		if review.Reason != "" {
			fmt.Fprintf(r.Out, "  %s\n", safe(review.Reason))
		}
		if review.Answer != "" {
			fmt.Fprintf(r.Out, "  what it wrote could not be used; it is kept as unusable_answer: agent-orchestrator objective findings %s --json\n", o.ID)
		}
		if len(review.Checked) > 0 {
			fmt.Fprintf(r.Out, "  it says it read: %s\n", safe(strings.Join(review.Checked, ", ")))
		}
		if len(review.Strayed) > 0 {
			fmt.Fprintf(r.Out, "  it changed files in its own copy, which was thrown away: %s\n", safe(strings.Join(review.Strayed, ", ")))
		}
		for _, f := range review.Findings {
			first, _, _ := strings.Cut(f.Description, "\n")
			place := f.File
			if f.Line > 0 {
				place += fmt.Sprintf(":%d", f.Line)
			}
			fmt.Fprintf(r.Out, "  %-4s %-9s %-13s %-8s %s  %.160s\n", f.ID, f.Status, f.Severity, f.Kind, safe(place), safe(first))
		}
	}
}

func (r Runner) objectiveFindings(o *objective.Objective, id string, asJSON bool) error {
	if id != "" {
		f := o.Finding(id)
		if f == nil {
			return fmt.Errorf("there is no finding %q", id)
		}
		if asJSON {
			return writeJSON(r.Out, f)
		}
		line := func(name, value string) {
			if value != "" {
				fmt.Fprintf(r.Out, "%-13s%s\n", name, safe(value))
			}
		}
		line("Finding", f.ID+" ("+f.Status+")")
		line("Kind", f.Kind)
		line("Category", f.Category)
		line("Severity", f.Severity)
		line("Confidence", f.Confidence+" (the reviewer's own)")
		if f.File != "" {
			line("Where", fmt.Sprintf("%s:%d", f.File, f.Line))
		}
		line("Code", f.Quote)
		line("Problem", f.Description)
		line("Evidence", f.Evidence)
		line("Reproduce", f.Reproduction)
		line("Requirement", f.Criterion)
		line("Check by", f.Verification)
		line("Not confirmed", " "+f.Note)
		line("From task", strings.TrimSpace(f.Task+" "+string(f.Attempt)))
		line("Review", string(f.Review))
		line("Fix task", f.Fix)
		line("Answer", f.Answer)
		return nil
	}
	if asJSON {
		reviews := o.Reviews
		if reviews == nil {
			reviews = []*objective.Review{}
		}
		return writeJSON(r.Out, reviews)
	}
	if len(o.Reviews) == 0 {
		fmt.Fprintf(r.Out, "No review yet. To get one: agent-orchestrator objective review %s\n", o.ID)
		return nil
	}
	r.printReviews(o)
	return nil
}

// objectiveContext shows what an agent was given, exactly as it was sent.
func (r Runner) objectiveContext(o *objective.Objective, name string, asJSON bool) error {
	type entry struct {
		Name    string            `json:"name"`
		Attempt objective.Attempt `json:"attempt"`
	}
	var all []entry
	for i, a := range o.Planning {
		all = append(all, entry{fmt.Sprintf("plan.%d", i+1), a})
	}
	for _, t := range o.Tasks {
		for i, a := range t.Attempts {
			all = append(all, entry{fmt.Sprintf("%s.%d", t.ID, i+1), a})
		}
	}
	for _, review := range o.Reviews {
		all = append(all, entry{fmt.Sprintf("review.%d", review.Round), review.Attempt})
	}
	for _, e := range all {
		if name != "" && e.Name != name {
			continue
		}
		if asJSON && name != "" {
			return writeJSON(r.Out, e)
		}
		if asJSON {
			continue
		}
		fmt.Fprintf(r.Out, "%s (%s, %d bytes)\n", e.Name, e.Attempt.Agent, len(e.Attempt.Prompt))
		for _, part := range e.Attempt.Context {
			fmt.Fprintf(r.Out, "  %-10s %6d bytes  %s", part.Level, part.Bytes, part.Name)
			if len(part.Sources) > 0 {
				fmt.Fprintf(r.Out, ": %s", strings.Join(part.Sources, ", "))
			}
			if part.Note != "" {
				fmt.Fprintf(r.Out, " (%s)", part.Note)
			}
			fmt.Fprintln(r.Out)
		}
		if name != "" {
			fmt.Fprintf(r.Out, "\n%s\n", safe(e.Attempt.Prompt))
			return nil
		}
	}
	if name != "" {
		return fmt.Errorf("no agent was started as %q; without --of all are listed", name)
	}
	if asJSON {
		return writeJSON(r.Out, all)
	}
	return nil
}

const objectiveMemoryUsage = `usage: agent-orchestrator objective memory [--repo DIR] <command>

  list [--all] [--json]   Show this project's memories and unfinished findings
  show ID [--json]        Show one with its source
  add --kind KIND --content TEXT [--always] [--file PATH]... [--replaces ID]
                          Add one. KIND is semantic (a fact), procedural (a rule)
                          or prospective (something left to do)
  approve ID [--always]   Use a proposed one from now on
  reject ID               Do not use a proposed one
  archive ID              Stop using one

Agents can only propose. Rules, and facts with --always, go to every agent of this
project; the rest only to tasks that they seem related to.`

func (r Runner) objectiveMemory(ctx context.Context, store *objective.Store, args []string) error {
	outer := flag.NewFlagSet("objective memory", flag.ContinueOnError)
	outer.SetOutput(r.Err)
	outer.Usage = func() { fmt.Fprintln(r.Out, objectiveMemoryUsage) }
	repo := outer.String("repo", ".", "git repository")
	if err := outer.Parse(args); errors.Is(err, flag.ErrHelp) {
		return nil
	} else if err != nil {
		return err
	}
	if outer.NArg() == 0 {
		return errors.New(objectiveMemoryUsage)
	}
	root, err := git(ctx, *repo, "rev-parse", "--show-toplevel")
	if err != nil {
		return fmt.Errorf("use this command inside a Git repository, or name one with --repo: %w", err)
	}
	head, err := git(ctx, root, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return err
	}
	project := objective.Project(ctx, root)
	command, args := outer.Arg(0), outer.Args()[1:]
	fs := flag.NewFlagSet("objective memory "+command, flag.ContinueOnError)
	fs.SetOutput(r.Err)
	fs.Usage = outer.Usage
	var all, asJSON, always bool
	var kind, content, replaces string
	var files list
	needsID := true
	switch command {
	case "list":
		needsID = false
		fs.BoolVar(&all, "all", false, "include rejected and archived ones")
		fs.BoolVar(&asJSON, "json", false, "print JSON")
	case "show":
		fs.BoolVar(&asJSON, "json", false, "print JSON")
	case "add":
		needsID = false
		fs.StringVar(&kind, "kind", "", "semantic, procedural or prospective")
		fs.StringVar(&content, "content", "", "what to remember")
		fs.StringVar(&replaces, "replaces", "", "the memory that this is a new version of")
		fs.BoolVar(&always, "always", false, "give it to every agent of this project")
		fs.Var(&files, "file", "a file it is about; it is marked once that file changes (repeatable)")
	case "approve":
		fs.BoolVar(&always, "always", false, "give it to every agent of this project")
	case "reject", "archive":
	default:
		return fmt.Errorf("unknown memory command %q\n%s", command, objectiveMemoryUsage)
	}
	id := ""
	if needsID && len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		id, args = args[0], args[1:]
	}
	if err := fs.Parse(args); errors.Is(err, flag.ErrHelp) {
		return nil
	} else if err != nil {
		return err
	}
	if needsID && id == "" || fs.NArg() > 0 {
		return errors.New(objectiveMemoryUsage)
	}
	memories, err := store.Memories(ctx, project)
	if err != nil {
		return err
	}
	find := func(id string) *objective.Memory {
		for i := range memories {
			if memories[i].ID == id {
				return &memories[i]
			}
		}
		return nil
	}
	type listed struct {
		objective.Memory
		Outdated string `json:"maybe_outdated,omitempty"`
	}
	print := func(m objective.Memory) {
		use := "when related"
		if m.Always {
			use = "always"
		}
		fmt.Fprintf(r.Out, "%s  %-11s %-8s %-12s %s\n", m.ID, m.Kind, m.Status, use, safe(strings.ReplaceAll(m.Content, "\n", " ")))
		if why := m.Outdated(ctx, root, head); why != "" {
			fmt.Fprintf(r.Out, "                  MAY BE OUTDATED: %s\n", safe(why))
		}
	}
	switch command {
	case "list":
		found := []listed{}
		for _, m := range memories {
			if all || m.Status == objective.MemoryActive || m.Status == objective.MemoryProposed {
				found = append(found, listed{m, m.Outdated(ctx, root, head)})
			}
		}
		history, err := store.History(ctx, project)
		if err != nil {
			return err
		}
		var left []string
		for _, o := range history {
			if o.Status != objective.Accepted {
				continue
			}
			for _, f := range openFindings(o) {
				first, _, _ := strings.Cut(f.Description, "\n")
				left = append(left, fmt.Sprintf("%s/%s  %s  %s", o.ID, f.ID, f.Severity, first))
			}
		}
		if asJSON {
			return writeJSON(r.Out, map[string]any{"memories": found, "open_findings_of_accepted_work": left})
		}
		if len(found)+len(left) == 0 {
			fmt.Fprintln(r.Out, "Nothing is remembered for this project yet.")
		}
		for _, m := range found {
			print(m.Memory)
		}
		if len(left) > 0 {
			fmt.Fprintln(r.Out, "\nAccepted with these findings still open:")
			for _, line := range left {
				fmt.Fprintf(r.Out, "%.200s\n", safe(line))
			}
		}
		return nil
	case "show":
		m := find(id)
		if m == nil {
			return fmt.Errorf("this project has no memory %q", id)
		}
		if asJSON {
			return writeJSON(r.Out, listed{*m, m.Outdated(ctx, root, head)})
		}
		print(*m)
		for _, line := range [][2]string{{"From", m.Source.By}, {"Objective", m.Source.Objective}, {"Attempt", m.Source.Attempt}, {"Quote", m.Source.Quote}, {"Files", strings.Join(m.Files, ", ")},
			{"Commit", m.Commit}, {"Reason", m.Reason}, {"Confidence", fmt.Sprint(m.Confidence)}, {"Version", fmt.Sprint(m.Version)}, {"Replaces", m.Replaces},
			{"Created", m.CreatedAt.Local().Format(time.DateTime)}, {"Updated", m.UpdatedAt.Local().Format(time.DateTime)}} {
			if line[1] != "" {
				fmt.Fprintf(r.Out, "  %-11s%s\n", line[0], safe(line[1]))
			}
		}
		return nil
	case "add":
		m := objective.Memory{Project: project, Kind: kind, Content: content, Always: always, Status: objective.MemoryActive, Confidence: 1, Source: objective.Source{By: "you"}, Files: files, Replaces: replaces}
		if len(files) > 0 {
			m.Commit = head
		}
		for _, name := range files {
			if _, err := git(ctx, root, "cat-file", "-e", head+":"+name); err != nil {
				return fmt.Errorf("%s is not in the last commit; write its path from the top of the repository, with /", name)
			}
		}
		if replaces != "" {
			old := find(replaces)
			if old == nil || old.Status != objective.MemoryActive {
				return fmt.Errorf("this project has no active memory %q", replaces)
			}
			m.Version = old.Version + 1
		}
		if m, err = store.Remember(ctx, m); err != nil {
			return err
		}
		print(m)
		return nil
	}
	m, err := store.Decide(ctx, project, id, map[string]string{"approve": objective.MemoryActive, "reject": objective.MemoryRejected, "archive": objective.MemoryArchived}[command], always)
	if err != nil {
		return err
	}
	print(m)
	return nil
}

// objectiveReviewStep applies the commands that act on reviewed work. again says
// whether the objective has to run now.
func objectiveReviewStep(o *objective.Objective, command string, findings []string, agent, reason string) (note string, again bool, err error) {
	switch command {
	case "review":
		if o.Status != objective.Verified {
			return "", false, fmt.Errorf("objective %s is %s; it can be reviewed once it is verified", o.ID, o.Status)
		}
		if agent != "" {
			o.Reviewer = domain.AgentProvider(agent)
		}
		o.ReviewAsked, o.Status = true, objective.Running
		return "asked for a review", true, nil
	case "fix":
		t, err := o.Fix(findings, domain.AgentProvider(agent))
		if err != nil {
			return "", false, err
		}
		o.Status = objective.Running
		return fmt.Sprintf("asked %s to fix %s", t.Agent, strings.Join(t.Fixes, ", ")), true, nil
	default:
		if len(findings) == 0 || strings.TrimSpace(reason) == "" {
			return "", false, errors.New("name the finding and say why it needs no fix: dismiss ID --finding F1 --reason TEXT")
		}
		for _, id := range findings {
			if err := o.Dismiss(id, reason); err != nil {
				return "", false, err
			}
		}
		return fmt.Sprintf("dismissed %s: %s", strings.Join(findings, ", "), reason), false, nil
	}
}
