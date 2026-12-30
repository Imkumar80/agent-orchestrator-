// Package objective coordinates several agents working towards one engineering
// objective: a graph of tasks, run in separate git worktrees, integrated one at
// a time and tested together. It knows nothing about specific agents; callers
// provide them through the Agents interface.
package objective

import (
	"time"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
)

// Status is the state of a whole objective.
type Status string

const (
	Planning         Status = "planning"
	AwaitingApproval Status = "awaiting_approval" // The plan needs a person's approval.
	Running          Status = "running"
	Reviewing        Status = "reviewing" // Verified; an independent review is under way.
	Paused           Status = "paused"    // Stopped with work left; Reason says why.
	Failed           Status = "failed"    // Some task or the final test failed.
	Verified         Status = "verified"  // Everything is integrated and the tests passed.
	Accepted         Status = "accepted"
	Rejected         Status = "rejected"
	Cancelled        Status = "cancelled"
)

// Ended reports whether nothing more can happen to the objective.
func (s Status) Ended() bool { return s == Accepted || s == Rejected || s == Cancelled }

// TaskStatus is the state of one task. That an agent finished is only recorded
// in its Attempt; it never makes a task verified or integrated.
type TaskStatus string

const (
	TaskPending    TaskStatus = "pending"
	TaskRunning    TaskStatus = "running"
	TaskStopped    TaskStatus = "stopped"    // Interrupted on purpose; its work is kept.
	TaskUncertain  TaskStatus = "uncertain"  // The agent's fate is unknown; a person must decide.
	TaskReady      TaskStatus = "ready"      // Commit is checked and waits to be integrated.
	TaskIntegrated TaskStatus = "integrated" // Commit is part of the integration branch.
	TaskFailed     TaskStatus = "failed"
	TaskBlocked    TaskStatus = "blocked"    // A task it depends on failed.
	TaskSuperseded TaskStatus = "superseded" // Replaced by a revised plan.
)

// Checks say when a task's changes can be tested.
const (
	CheckTests = "tests" // The tests must pass once this task is done.
	CheckFinal = "final" // They can only pass after later tasks, so test at the end.
)

// Plan is a proposed division of an objective into tasks.
type Plan struct {
	Tasks []PlannedTask `json:"tasks"`
}

// PlannedTask is one unit of work for one agent.
type PlannedTask struct {
	ID          string               `json:"id"`
	Objective   string               `json:"objective"`
	Description string               `json:"description,omitempty"`
	DependsOn   []string             `json:"depends_on,omitempty"`
	Agent       domain.AgentProvider `json:"agent,omitempty"`
	// Files are the files, or directories ending in "/", that the task owns. A
	// task without any never runs beside another one.
	Files      []string `json:"files,omitempty"`
	Acceptance []string `json:"acceptance,omitempty"`
	Check      string   `json:"check,omitempty"`
	// Verify replaces the objective's test command for this task. Only plans
	// written by the user may set it, because it runs with the user's permissions.
	Verify []string `json:"verify,omitempty"`
}

// Task is a planned task with its execution state.
type Task struct {
	PlannedTask
	Status   TaskStatus `json:"status"`
	Error    string     `json:"error,omitempty"`
	Attempts []Attempt  `json:"attempts,omitempty"`
	// Tries counts the attempts that used up the limit.
	Tries   int      `json:"tries"`
	Commit  string   `json:"commit,omitempty"`
	Changed []string `json:"changed_files,omitempty"`
	// Unowned are changed files that the plan did not give to this task.
	Unowned []string `json:"unowned_files,omitempty"`
	// Tested means that the tests passed on Commit.
	Tested bool `json:"tested"`
	// Summary is what the agent reported. It is a claim, not evidence.
	Summary string `json:"agent_summary,omitempty"`
	// Feedback tells the next attempt why the last one was not accepted.
	Feedback string `json:"feedback,omitempty"`
	// Generation numbers the worktree. A retry after an uncertain attempt gets a
	// new one, because the earlier agent may still be writing to the old one.
	Generation int `json:"generation,omitempty"`
	// Fixes are the review findings that this task has to resolve.
	Fixes []string `json:"fixes,omitempty"`
	// Remember are memories that its agent proposed, until they are checked.
	Remember []proposal `json:"remember,omitempty"`
	// TestOutput is the end of the output of its last passing test.
	TestOutput string `json:"test_output,omitempty"`
}

// Attempt keeps the separate results of one agent execution.
type Attempt struct {
	TaskID    domain.TaskID        `json:"task_id"`
	Agent     domain.AgentProvider `json:"agent"`
	SessionID domain.SessionID     `json:"session_id,omitempty"`
	Continues domain.SessionID     `json:"continues,omitempty"`
	Prompt    string               `json:"prompt"`
	// Context lists what Prompt was assembled from.
	Context   []Part     `json:"context,omitempty"`
	StartedAt time.Time  `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at,omitempty"`
	// Outcome is the final session status, "not_started" or "unknown".
	Outcome      string             `json:"agent_outcome,omitempty"`
	Usage        *domain.TokenUsage `json:"usage"` // null when not reported.
	Refusals     int                `json:"refused_permissions,omitempty"`
	Staged       bool               `json:"changes_staged"`
	Verification string             `json:"verification"` // "passed", "failed", "deferred" or "not_run".
	Integration  string             `json:"integration"`  // "integrated", "conflict", "tests_failed" or "not_run".
	Reason       string             `json:"reason,omitempty"`
}

// Objective is everything needed to show, resume and finish the work.
type Objective struct {
	ID          string                 `json:"id"`
	Description string                 `json:"description"`
	Repository  string                 `json:"repository"`
	Base        string                 `json:"base_commit"`
	Head        string                 `json:"integration_commit"`
	Worktrees   string                 `json:"worktree_root"`
	Agents      []domain.AgentProvider `json:"agents"`
	Test        []string               `json:"test_command"`
	TestTimeout time.Duration          `json:"test_timeout_ns"`
	// AgentTimeout stops one agent execution; 0 means no limit.
	AgentTimeout time.Duration `json:"agent_timeout_ns,omitempty"`
	Options      Options       `json:"options"`
	Status       Status        `json:"status"`
	Reason       string        `json:"reason,omitempty"`
	Tasks        []*Task       `json:"tasks,omitempty"`
	Planning     []Attempt     `json:"planning_attempts,omitempty"`
	Replans      int           `json:"replans"`
	// Revise says why the plan must be revised before anything else runs.
	Revise  string `json:"revise,omitempty"`
	Repairs int    `json:"repairs"`
	// VerifiedCommit is the last commit on which the full tests passed.
	VerifiedCommit string      `json:"verified_commit,omitempty"`
	LastTest       *TestRecord `json:"last_test,omitempty"`
	// Reviewer looks at the verified work; empty means the last of Agents.
	Reviewer domain.AgentProvider `json:"reviewer,omitempty"`
	Reviews  []*Review            `json:"reviews,omitempty"`
	// ReviewAsked means that a person wants a review beyond the automatic ones.
	ReviewAsked bool `json:"review_asked,omitempty"`
	// Project separates the memories of different repositories.
	Project   string        `json:"project,omitempty"`
	CreatedAt time.Time     `json:"created_at"`
	UpdatedAt time.Time     `json:"updated_at"`
	Worked    time.Duration `json:"worked_ns"`
}

// Options are the limits a person sets for an objective.
type Options struct {
	Parallel int   `json:"parallel"`
	Attempts int   `json:"attempts"` // For each task.
	Replans  int   `json:"replans"`
	Repairs  int   `json:"repairs"`
	Budget   int64 `json:"budget"`            // Total tokens; 0 means no limit.
	Reviews  int   `json:"reviews,omitempty"` // Automatic reviews; 0 means none.
}

// Branch is the integration branch. "agent-orchestrator accept" merges it.
func (o *Objective) Branch() string { return "agent/" + o.ID }

func (o *Objective) task(id string) *Task {
	for _, t := range o.Tasks {
		if t.ID == id {
			return t
		}
	}
	return nil
}

// Usage adds up all attempts, including planning. Known is false when at least
// one attempt did not report its total tokens.
func (o *Objective) Usage() (total domain.TokenUsage, known bool) {
	known = true
	add := func(attempts []Attempt) {
		for _, a := range attempts {
			if a.Usage != nil {
				total = total.Add(*a.Usage)
				known = known && !a.Usage.Estimated
			} else if a.Outcome != "" && a.Outcome != "not_started" {
				known = false
			}
		}
	}
	add(o.Planning)
	for _, t := range o.Tasks {
		add(t.Attempts)
	}
	for _, r := range o.Reviews {
		add([]Attempt{r.Attempt})
	}
	return total, known
}

// Metrics summarises how well the coordination went.
type Metrics struct {
	Tasks             int               `json:"tasks"`
	Integrated        int               `json:"tasks_integrated"`
	Failed            int               `json:"tasks_failed"`
	Attempts          int               `json:"attempts"`
	Retries           int               `json:"retries"`
	TestsPassed       int               `json:"verifications_passed"`
	TestsFailed       int               `json:"verifications_failed"`
	IntegrationFailed int               `json:"integration_failures"`
	Interventions     int               `json:"human_interventions"`
	Seconds           int               `json:"working_seconds"`
	Usage             domain.TokenUsage `json:"usage"`
	UsageKnown        bool              `json:"usage_complete"`
	RetryTokens       int64             `json:"retry_tokens"`
	Reviews           int               `json:"reviews"`
	ReviewTokens      int64             `json:"review_tokens"`
	AgentTokens       map[string]int64  `json:"tokens_by_agent"`
}

// Measure computes the metrics from the recorded state and events.
func (o *Objective) Measure(events []Event) Metrics {
	m := Metrics{Seconds: int(o.Worked.Seconds()), AgentTokens: map[string]int64{}}
	m.Usage, m.UsageKnown = o.Usage()
	count := func(attempts []Attempt, planning bool) {
		for i, a := range attempts {
			if a.Usage == nil {
				continue
			}
			m.AgentTokens[string(a.Agent)] += a.Usage.Total()
			if i > 0 && !planning {
				m.RetryTokens += a.Usage.Total()
			}
		}
	}
	count(o.Planning, true)
	for _, t := range o.Tasks {
		if t.Status != TaskSuperseded {
			m.Tasks++
		}
		switch t.Status {
		case TaskIntegrated:
			m.Integrated++
		case TaskFailed:
			m.Failed++
		}
		count(t.Attempts, false)
		m.Attempts += len(t.Attempts)
		m.Retries += max(0, len(t.Attempts)-1)
		for _, a := range t.Attempts {
			switch a.Verification {
			case "passed":
				m.TestsPassed++
			case "failed":
				m.TestsFailed++
			}
			if a.Integration == "conflict" || a.Integration == "tests_failed" {
				m.IntegrationFailed++
			}
		}
	}
	for _, r := range o.Reviews {
		count([]Attempt{r.Attempt}, false)
		if r.Outcome != ReviewNotRun {
			m.Reviews++
		}
		if r.Attempt.Usage != nil {
			m.ReviewTokens += r.Attempt.Usage.Total()
		}
	}
	for _, e := range events {
		if e.Kind == KindHuman {
			m.Interventions++
		}
	}
	return m
}
