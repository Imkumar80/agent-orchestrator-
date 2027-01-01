package cli

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/Imkumar80/agent-orchestrator-/internal/cli/client"
	"github.com/Imkumar80/agent-orchestrator-/internal/objective"
)

// safe escapes what could control the terminal. Unlike JSON, this text can also
// contain plain control characters.
func safe(text string) string {
	var b strings.Builder
	for _, r := range text {
		if r < ' ' && r != '\n' && r != '\t' {
			fmt.Fprintf(&b, `\u%04x`, r)
		} else {
			b.WriteRune(r)
		}
	}
	return client.TerminalSafe([]byte(b.String()))
}

func (r Runner) printPlan(o *objective.Objective) {
	fmt.Fprintf(r.Out, "\nPlan for: %s\nTested with: %s\n", safe(o.Description), safe(strings.Join(o.Test, " ")))
	for _, t := range o.Tasks {
		if t.Status == objective.TaskSuperseded {
			continue
		}
		fmt.Fprintf(r.Out, "\n%s (%s, %s)\n  %s\n", t.ID, t.Agent, t.Status, safe(t.Objective))
		line := func(name, value string) {
			if value != "" {
				fmt.Fprintf(r.Out, "  %-11s%s\n", name, safe(value))
			}
		}
		line("Details:", t.Description)
		line("After:", strings.Join(t.DependsOn, ", "))
		files := strings.Join(t.Files, ", ")
		if files == "" {
			files = "not stated, so it runs alone"
		}
		line("Files:", files)
		line("Done when:", strings.Join(t.Acceptance, "; "))
		if t.Check == objective.CheckFinal {
			line("Tests:", "only at the end, together with later tasks")
		}
		line("Command:", strings.Join(t.Verify, " "))
	}
}

func (r Runner) objectiveList(ctx context.Context, store *objective.Store) error {
	all, err := store.List(ctx)
	if err != nil {
		return err
	}
	if len(all) == 0 {
		fmt.Fprintln(r.Out, "No objectives.")
		return nil
	}
	fmt.Fprintf(r.Out, "%-18s %-18s %-9s %18s  %s\n", "OBJECTIVE", "STATUS", "TASKS", "TOKENS", "DESCRIPTION")
	for _, o := range all {
		m := o.Measure(nil)
		fmt.Fprintf(r.Out, "%-18s %-18s %-9s %18s  %.60s\n", o.ID, o.Status, fmt.Sprintf("%d/%d", m.Integrated, m.Tasks), m.Usage.TotalText(), safe(o.Description))
	}
	return nil
}

// objectiveShow keeps an agent's claims, test results and integration apart.
func (r Runner) objectiveShow(ctx context.Context, store *objective.Store, o *objective.Objective, asJSON bool) error {
	events, err := store.Events(ctx, o.ID)
	if err != nil {
		return err
	}
	m := o.Measure(events)
	if asJSON {
		return writeJSON(r.Out, map[string]any{"objective": o, "events": events, "metrics": m})
	}
	fmt.Fprintf(r.Out, "Objective  %s\nStatus     %s\n", o.ID, o.Status)
	if o.Reason != "" {
		fmt.Fprintf(r.Out, "Reason     %s\n", safe(o.Reason))
	}
	fmt.Fprintf(r.Out, "Branch     %s\n", o.Branch())
	r.printPlan(o)

	fmt.Fprintf(r.Out, "\n%-16s %-12s %-8s %-13s %-10s %-13s %s\n", "TASK", "STATUS", "ATTEMPTS", "AGENT ENDED", "TESTS", "INTEGRATION", "FILES")
	for _, t := range o.Tasks {
		ended, tests, integration := "-", "-", "-"
		if n := len(t.Attempts); n > 0 {
			last := t.Attempts[n-1]
			ended, tests, integration = last.Outcome, last.Verification, last.Integration
			if ended == "" {
				ended = "working"
			}
		}
		fmt.Fprintf(r.Out, "%-16s %-12s %-8d %-13s %-10s %-13s %d\n", t.ID, t.Status, len(t.Attempts), ended, tests, integration, len(t.Changed))
	}
	for _, t := range o.Tasks {
		note := func(name, text string) {
			if text != "" {
				fmt.Fprintf(r.Out, "%s: %s: %s\n", t.ID, name, safe(text))
			}
		}
		if t.Status != objective.TaskSuperseded && t.Status != objective.TaskFailed {
			note("problem", t.Error)
		}
		note("files outside its plan", strings.Join(t.Unowned, ", "))
		note("the agent says", t.Summary)
		if t.Status == objective.TaskRunning && len(t.Attempts) > 0 {
			if id := t.Attempts[len(t.Attempts)-1].SessionID; id != "" {
				note("watch it", "agent-orchestrator session logs "+string(id))
			}
		}
	}
	if o.Head != o.Base {
		if stat, err := git(ctx, o.Repository, "diff", "--stat", o.Base, o.Head); err == nil {
			fmt.Fprintln(r.Out, "\nIntegrated changes:")
			for _, line := range strings.Split(stat, "\n") {
				fmt.Fprintln(r.Out, safe(line))
			}
		}
		if names, err := git(ctx, o.Repository, "diff", "--name-only", "--diff-filter=a", o.Base, o.Head); err == nil {
			for _, name := range strings.Split(names, "\n") {
				if testPath.MatchString(name) {
					fmt.Fprintf(r.Out, "WARNING: an existing test file was changed: %s\n", safe(name))
				}
			}
		}
	}
	r.printFailures(o)
	r.printReviews(o)
	tested := "no commit"
	if o.VerifiedCommit != "" {
		tested = fmt.Sprintf("commit %.12s", o.VerifiedCommit)
		if o.VerifiedCommit != o.Head {
			tested += ", but newer work was integrated since"
		}
	}
	fmt.Fprintf(r.Out, "\nTests passed on  %s\nReview           %s\nTokens           %s", tested, o.ReviewState(), tokensText(o))
	for name, tokens := range m.AgentTokens {
		fmt.Fprintf(r.Out, "; %s %d", name, tokens)
	}
	budget := "none"
	if o.Options.Budget > 0 {
		budget = fmt.Sprint(o.Options.Budget)
	}
	fmt.Fprintf(r.Out, "\nBudget           %s\nRetries          %d (%d tokens)\nFailed tests     %d; failed integrations %d\nWorking time     %s\nYour decisions   %d\n",
		budget, m.Retries, m.RetryTokens, m.TestsFailed, m.IntegrationFailed, (time.Duration(m.Seconds) * time.Second).String(), m.Interventions)
	if m.Usage.Estimated {
		fmt.Fprintln(r.Out, "Some of these token counts are estimates, because an agent did not report a total.")
	}
	return nil
}
