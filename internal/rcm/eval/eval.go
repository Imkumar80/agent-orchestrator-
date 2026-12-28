// Package eval runs a deterministic, scripted comparison of context handling
// strategies. No model or provider is called: the "agent" is a fixed policy.
// Every figure it produces is either counted (bytes, calls) or estimated
// (tokens = bytes/4); nothing here is provider-reported.
package eval

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
	"github.com/Imkumar80/agent-orchestrator-/internal/rcm"
	"github.com/Imkumar80/agent-orchestrator-/internal/storage/sqlite"
)

// Config is the reproducible experiment definition (JSON).
type Config struct {
	Name       string      `json:"name"`
	Seeds      []int64     `json:"seeds"`
	Tasks      []Task      `json:"tasks"`
	Conditions []Condition `json:"conditions"`
}

// Task is one scripted scenario. The agent reads Branches*FilesPerBranch files
// inside branches, MainReads files in the main context, then must report
// Questions facts that were each stored in one of those files.
type Task struct {
	ID              string `json:"id"`
	FileBytes       int    `json:"file_bytes"`
	Branches        int    `json:"branches"`
	FilesPerBranch  int    `json:"files_per_branch"`
	MainReads       int    `json:"main_reads"`
	Questions       int    `json:"questions"`
	NoteFacts       bool   `json:"note_facts"`        // agent copies each fact into its own reasoning
	Ephemeral       bool   `json:"ephemeral"`         // a second read of a file no longer returns its content
	KeepTurns       int    `json:"keep_turns"`        // Stage 2 keeps this many recent turns
	RestartBeforeQA bool   `json:"restart_before_qa"` // reopen the database before the questions
}

// Condition is one arm of the comparison.
type Condition struct {
	Name       string `json:"name"`
	Compaction string `json:"compaction"`   // none | bookmark | truncate
	Recall     string `json:"recall"`       // load | reread
	MinBytes   int    `json:"min_bytes"`    // eligibility threshold
	KeepHeadPc int    `json:"keep_head_pc"` // truncate: percent of an observation kept
}

// Run is the result of one condition on one task and seed.
type Run struct {
	Condition string `json:"condition"`
	Task      string `json:"task"`
	Seed      int64  `json:"seed"`

	ModelCalls           int    `json:"model_calls"`
	ToolCalls            int    `json:"tool_calls"`
	ReadCalls            int    `json:"read_calls"`
	LoadCalls            int    `json:"load_calls"`
	RepeatedObservations int    `json:"repeated_observations"`
	InputBytesCumulative int64  `json:"input_bytes_cumulative"`
	OutputBytes          int64  `json:"output_bytes"`
	EstInputTokens       int64  `json:"est_input_tokens"`
	EstOutputTokens      int64  `json:"est_output_tokens"`
	EstTotalTokens       int64  `json:"est_total_tokens"`
	PeakContextBytes     int    `json:"peak_context_bytes"`
	FinalContextBytes    int    `json:"final_context_bytes"`
	BookmarkCount        int64  `json:"bookmark_count"`
	BookmarkStorageBytes int64  `json:"bookmark_storage_bytes"`
	BookmarkRetrievals   int64  `json:"bookmark_retrievals"`
	RecoveryChecks       int    `json:"recovery_checks"`
	RecoveryExact        int    `json:"recovery_exact"`
	QuestionsAnswered    int    `json:"questions_answered"`
	QuestionsCorrect     int    `json:"questions_correct"`
	Success              bool   `json:"success"`
	ExecutionFailures    int    `json:"execution_failures"`
	FailureNote          string `json:"failure_note,omitempty"`
}

func est(bytes int64) int64 { return int64(math.Ceil(float64(bytes) / 4)) }

type agent struct {
	ctx     context.Context
	cond    Condition
	task    Task
	seed    int64
	dir     string
	repo    *sqlite.Repository
	mgr     *rcm.Manager
	sid     domain.SessionID
	entries []rcm.Entry
	turn    int
	seen    map[string]bool
	files   map[string]string
	facts   map[int]string
	run     Run
}

// Execute runs every task x condition x seed.
func Execute(ctx context.Context, cfg Config) ([]Run, error) {
	var out []Run
	for _, task := range cfg.Tasks {
		for _, seed := range cfg.Seeds {
			for _, cond := range cfg.Conditions {
				r, err := runOne(ctx, task, cond, seed)
				if err != nil {
					return nil, fmt.Errorf("task %s condition %s seed %d: %w", task.ID, cond.Name, seed, err)
				}
				out = append(out, r)
			}
		}
	}
	return out, nil
}

func runOne(ctx context.Context, task Task, cond Condition, seed int64) (Run, error) {
	dir, err := os.MkdirTemp("", "rcm-eval-")
	if err != nil {
		return Run{}, err
	}
	defer os.RemoveAll(dir)
	a := &agent{ctx: ctx, cond: cond, task: task, seed: seed, dir: dir, seen: map[string]bool{}, files: map[string]string{}, facts: map[int]string{},
		sid: "ses-eval", run: Run{Condition: cond.Name, Task: task.ID, Seed: seed}}
	if err := a.open(); err != nil {
		return Run{}, err
	}
	defer func() { _ = a.repo.Close() }()
	now := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	if err := a.repo.Create(ctx, domain.Session{ID: a.sid, TaskID: "task-eval", Provider: domain.ProviderCodex, Status: domain.SessionPending, CreatedAt: now, UpdatedAt: now}); err != nil {
		return Run{}, err
	}
	a.build()
	if err := a.script(); err != nil {
		a.run.ExecutionFailures++
		a.run.FailureNote = err.Error()
	}
	a.run.FinalContextBytes = rcm.Size(a.entries)
	if a.mgr.Enabled() {
		if st, err := a.mgr.Stats(ctx, a.sid); err == nil {
			a.run.BookmarkCount, a.run.BookmarkStorageBytes, a.run.BookmarkRetrievals = st.Count, st.ContentBytes, st.RetrievalCount
		}
	}
	a.run.EstInputTokens, a.run.EstOutputTokens = est(a.run.InputBytesCumulative), est(a.run.OutputBytes)
	a.run.EstTotalTokens = a.run.EstInputTokens + a.run.EstOutputTokens
	a.run.Success = a.run.ExecutionFailures == 0 && a.run.QuestionsCorrect == task.Questions
	return a.run, nil
}

func (a *agent) open() error {
	repo, err := sqlite.Open(a.ctx, sqlite.Config{Path: filepath.Join(a.dir, "eval.db")})
	if err != nil {
		return err
	}
	a.repo = repo
	min := a.cond.MinBytes
	mgr, err := rcm.NewManager(repo, rcm.Config{Enabled: a.cond.Compaction == "bookmark", MinBytes: min}, func() time.Time { return time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC) })
	a.mgr = mgr
	return err
}

// build creates the synthetic corpus: filler lines plus one FACT line per file,
// at a seed-dependent position.
func (a *agent) build() {
	n := a.task.Branches*a.task.FilesPerBranch + a.task.MainReads
	state := uint64(a.seed)*6364136223846793005 + 1442695040888963407
	next := func() uint64 { state = state*6364136223846793005 + 1442695040888963407; return state >> 11 }
	for i := 0; i < n; i++ {
		value := fmt.Sprintf("%08x", next()&0xffffffff)
		a.facts[i] = value
		var sb strings.Builder
		fact := fmt.Sprintf("FACT_%d=%s\n", i, value)
		at := int(next() % uint64(a.task.FileBytes-len(fact)-1))
		for sb.Len() < a.task.FileBytes {
			if sb.Len() >= at && !strings.Contains(sb.String(), "FACT_") {
				sb.WriteString(fact)
				continue
			}
			fmt.Fprintf(&sb, "// %016x %016x %016x\n", next(), next(), next())
		}
		a.files[path(i)] = sb.String()[:a.task.FileBytes]
		if !strings.Contains(a.files[path(i)], fact) { // the cut removed it; put it at the start
			a.files[path(i)] = fact + a.files[path(i)][:a.task.FileBytes-len(fact)]
		}
	}
}

func path(i int) string { return fmt.Sprintf("src/module_%02d.go", i) }

// call records one model call that sees the whole current context.
func (a *agent) call(emitted string) {
	a.run.ModelCalls++
	a.run.InputBytesCumulative += int64(rcm.Size(a.entries))
	a.run.OutputBytes += int64(len(emitted))
	if s := rcm.Size(a.entries); s > a.run.PeakContextBytes {
		a.run.PeakContextBytes = s
	}
}

func (a *agent) say(text string) {
	a.entries = append(a.entries, rcm.Entry{Turn: a.turn, Kind: rcm.KindReasoning, Content: text})
}

func (a *agent) read(i int, branch string) {
	p := path(i)
	a.call("read_file " + p)
	a.run.ToolCalls++
	a.run.ReadCalls++
	content := a.files[p]
	if a.seen[p] {
		a.run.RepeatedObservations++
		if a.task.Ephemeral {
			content = "<unavailable: the output of this call can no longer be reproduced>"
		}
	}
	a.seen[p] = true
	a.turn++
	a.entries = append(a.entries, rcm.Entry{Turn: a.turn, Kind: rcm.KindObservation, Tool: "read_file", ObservationID: fmt.Sprintf("read-%s-%d", p, a.run.ReadCalls), BranchID: branch, Content: content})
	if a.task.NoteFacts {
		a.say(fmt.Sprintf("noted FACT_%d=%s", i, a.facts[i]))
	} else {
		a.say("read " + p)
	}
}

func (a *agent) compactOlder() error {
	return a.compact(func(e rcm.Entry) bool { return e.BranchID == "" && e.Turn < a.turn-a.task.KeepTurns }, func() (int, error) {
		out, n, err := a.mgr.CompactOlder(a.ctx, a.sid, a.entries, a.turn, a.task.KeepTurns)
		if err == nil {
			a.entries = out
		}
		return n, err
	})
}

func (a *agent) compact(pick func(rcm.Entry) bool, bookmark func() (int, error)) error {
	switch a.cond.Compaction {
	case "bookmark":
		_, err := bookmark()
		return err
	case "truncate":
		for i, e := range a.entries {
			if e.Kind == rcm.KindObservation && pick(e) && len(e.Content) >= a.cond.MinBytes && !strings.HasPrefix(e.Content, "[summary") {
				keep := len(e.Content) * a.cond.KeepHeadPc / 100
				a.entries[i].Content = fmt.Sprintf("[summary: first %d of %d bytes kept] %s", keep, len(e.Content), e.Content[:keep])
			}
		}
	}
	return nil
}

func (a *agent) script() error {
	idx := 0
	for b := 0; b < a.task.Branches; b++ {
		id := fmt.Sprintf("b%d", b+1)
		a.call("branch " + id)
		a.say("open " + id)
		for f := 0; f < a.task.FilesPerBranch; f++ {
			a.read(idx, id)
			idx++
		}
		a.call("return_branch " + id)
		a.say("close " + id)
		err := a.compact(func(e rcm.Entry) bool { return e.BranchID == id }, func() (int, error) {
			out, n, err := a.mgr.CompactClosedBranches(a.ctx, a.sid, a.entries, map[string]bool{id: true})
			if err == nil {
				a.entries = out
			}
			return n, err
		})
		if err != nil {
			return err
		}
	}
	for m := 0; m < a.task.MainReads; m++ {
		a.read(idx, "")
		idx++
		if err := a.compactOlder(); err != nil {
			return err
		}
	}
	if a.task.RestartBeforeQA && a.cond.Compaction == "bookmark" {
		if err := a.repo.Close(); err != nil {
			return err
		}
		if err := a.open(); err != nil {
			return err
		}
	}
	total := idx
	for q := 0; q < a.task.Questions; q++ {
		i := (q*7 + 3) % total // fixed stride over all files
		if err := a.answer(i); err != nil {
			return err
		}
	}
	a.call("final answer")
	return nil
}

func (a *agent) visible(i int) (string, bool) {
	needle := fmt.Sprintf("FACT_%d=", i)
	for _, e := range a.entries {
		if e.Kind == rcm.KindObservation && rcm.IsReference(e.Content) {
			continue
		}
		if at := strings.Index(e.Content, needle); at >= 0 && len(e.Content) >= at+len(needle)+8 {
			return e.Content[at+len(needle) : at+len(needle)+8], true
		}
	}
	return "", false
}

func (a *agent) answer(i int) error {
	a.run.QuestionsAnswered++
	value, ok := a.visible(i)
	if !ok {
		a.turn++
		switch a.cond.Recall {
		case "load":
			ref := ""
			for _, e := range a.entries {
				if e.Kind == rcm.KindObservation && rcm.IsReference(e.Content) && strings.Contains(e.ObservationID, path(i)) {
					ref = e.Content
				}
			}
			if ref == "" {
				break // nothing to load; the agent has lost the fact
			}
			id, _, _ := rcm.ParseReference(ref)
			a.call(`rcm_load("` + string(id) + `")`)
			a.run.ToolCalls++
			a.run.LoadCalls++
			b, err := a.mgr.Load(a.ctx, a.sid, id)
			if err != nil {
				return err
			}
			a.run.RecoveryChecks++
			if b.Content == a.files[path(i)] {
				a.run.RecoveryExact++
			}
			a.entries = append(a.entries, rcm.Entry{Turn: a.turn, Kind: rcm.KindLoad, Content: b.Content})
		case "reread":
			a.read(i, "")
		}
		value, ok = a.visible(i)
	}
	if ok && value == a.facts[i] {
		a.run.QuestionsCorrect++
	}
	return nil
}
