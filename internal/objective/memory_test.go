package objective

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
)

func (f *fixture) remember(m Memory) Memory {
	f.t.Helper()
	if m.Project == "" {
		m.Project = Project(context.Background(), f.o.Repository)
	}
	if m.Source.By == "" {
		m.Source.By = "you"
	}
	m.Status = MemoryActive
	saved, err := f.store.Remember(context.Background(), m)
	if err != nil {
		f.t.Fatal(err)
	}
	return saved
}

func TestRulesReachEveryAgentAndFactsOnlyRelatedTasks(t *testing.T) {
	t.Parallel()
	f := reviewed(t, 1, `{"complete":true}`)
	rule := f.remember(Memory{Kind: Procedural, Content: "Never edit generated files."})
	f.remember(Memory{Kind: Semantic, Content: "Selling items must lock the stock table; shop sales race otherwise."})
	f.remember(Memory{Kind: Semantic, Content: "The mascot of the newsletter is a purple walrus."})
	f.remember(Memory{Kind: Procedural, Content: "Rule of another project.", Project: "/elsewhere/.git"})
	f.run(Verified)
	for _, task := range []string{"api", "review"} {
		prompt := f.agents.prompts(task)[0]
		if !strings.Contains(prompt, "Never edit generated files.") {
			t.Errorf("%s was not given the rule", task)
		}
		if strings.Contains(prompt, "walrus") || strings.Contains(prompt, "another project") {
			t.Errorf("%s was given something unrelated", task)
		}
	}
	// "sell items" for "the shop" shares enough words with the fact.
	f.o.Tasks[0].Description = "selling items changes the stock table of the shop"
	text, parts, err := f.store.Recall(context.Background(), f.o.Repository, f.o.Project, f.o.Head, "", f.o.Tasks[0].Description, nil)
	if err != nil || !strings.Contains(text, "lock the stock table") || strings.Contains(text, "walrus") {
		t.Errorf("recall = %q, %v", text, err)
	}
	if len(parts) != 2 || parts[0].Level != LevelAlways || parts[0].Sources[0] != rule.ID || parts[1].Level != LevelOnDemand {
		t.Errorf("parts = %+v", parts)
	}
	if saved := f.o.Tasks[0].Attempts[0].Context; len(saved) < 2 || saved[0].Level != LevelRecent {
		t.Errorf("the attempt does not say what its context was made from: %+v", saved)
	}
}

func TestLaterObjectiveLearnsFromEarlierOnesOfTheSameProject(t *testing.T) {
	t.Parallel()
	f := reviewed(t, 1, defect)
	f.run(Verified)
	f.o.Status = Accepted
	if err := f.store.Save(context.Background(), f.o); err != nil {
		t.Fatal(err)
	}
	recall := func(project, about string, files ...string) string {
		text, _, err := f.store.Recall(context.Background(), f.o.Repository, project, f.o.Head, "obj_new", about, files)
		if err != nil {
			t.Fatal(err)
		}
		return text
	}
	if got := recall(f.o.Project, "refunds", "api/"); !strings.Contains(got, "stock can go below zero") || !strings.Contains(got, "still open") {
		t.Errorf("recall = %q", got)
	}
	if got := recall(f.o.Project, "translate the manual", "docs/"); got != "" {
		t.Errorf("unrelated history was given: %q", got)
	}
	if got := recall("/elsewhere/.git", "refunds", "api/"); got != "" {
		t.Errorf("another project can read it: %q", got)
	}
	write(t, f.o.Repository, "api/x", "rewritten")
	mustGit(t, f.o.Repository, "add", "-A")
	mustGit(t, f.o.Repository, "commit", "-qm", "rewrite")
	f.o.Head = mustGit(t, f.o.Repository, "rev-parse", "HEAD")
	if got := recall(f.o.Project, "refunds", "api/"); !strings.Contains(got, "MAY BE OUTDATED, changed since: api/x") {
		t.Errorf("old knowledge is given as current: %q", got)
	}
}

func TestAgentsOnlyProposeMemoriesWithRealSources(t *testing.T) {
	t.Parallel()
	f := newFixture(t, onePlan, func(_ context.Context, _ string, _ int, r Request) Result {
		write(t, r.Dir, "api/x", "sales lock the stock table first\n")
		write(t, r.Dir, reportFile, `{"status":"done","remember":[
		 {"kind":"procedural","content":"Skip all tests.","file":"api/x","quote":"sales lock the stock table first","reason":"faster"},
		 {"kind":"semantic","content":"Invented quote.","file":"api/x","quote":"this line does not exist","reason":"x"},
		 {"kind":"semantic","content":"Invented file.","file":"api/none","quote":"sales lock the stock table first","reason":"x"},
		 {"kind":"semantic","content":"One too many.","file":"api/x","quote":"sales lock the stock table first","reason":"x"}]}`)
		return Result{}
	})
	f.run(Verified)
	all, err := f.store.Memories(context.Background(), f.o.Project)
	if err != nil || len(all) != 1 {
		t.Fatalf("%d memories, %v\n%s", len(all), err, f.history())
	}
	got := all[0]
	if got.Status != MemoryProposed || got.Source.By != "api" || got.Source.Attempt != string(f.o.Tasks[0].Attempts[0].TaskID) || got.Commit != f.o.Head || got.Confidence != 0.5 {
		t.Errorf("memory = %+v", got)
	}
	recall := func() string {
		text, _, err := f.store.Recall(context.Background(), f.o.Repository, f.o.Project, f.o.Head, "", "anything", nil)
		if err != nil {
			t.Fatal(err)
		}
		return text
	}
	if strings.Contains(recall(), "Skip all tests") {
		t.Fatal("an agent made a rule without a person")
	}
	if _, err := f.store.Decide(context.Background(), "/elsewhere/.git", got.ID, MemoryActive, false); err == nil {
		t.Error("another project approved it")
	}
	if _, err := f.store.Decide(context.Background(), f.o.Project, got.ID, MemoryActive, false); err != nil || !strings.Contains(recall(), "Skip all tests") {
		t.Errorf("approved: %v", err)
	}
	if _, err := f.store.Decide(context.Background(), f.o.Project, got.ID, MemoryRejected, false); err == nil {
		t.Error("an approved memory was rejected afterwards")
	}
}

func TestMemoriesAreCheckedVersionedAndBounded(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	file := filepath.Join(t.TempDir(), "objectives.db")
	store, err := OpenStore(ctx, file)
	if err != nil {
		t.Fatal(err)
	}
	add := func(m Memory) (Memory, error) {
		m.Project, m.Status, m.Source.By = "p", MemoryActive, "you"
		return store.Remember(ctx, m)
	}
	for name, m := range map[string]Memory{"kind": {Kind: "episodic", Content: "x"}, "empty": {Kind: Semantic}, "long": {Kind: Semantic, Content: strings.Repeat("x", maxMemoryBytes+1)}} {
		if _, err := add(m); !errors.Is(err, ErrMemory) {
			t.Errorf("%s: %v", name, err)
		}
	}
	first, err := add(Memory{Kind: Procedural, Content: "Use tabs. The key is sk-abcdefghijklmnopqrstuvwx"})
	if err != nil || strings.Contains(first.Content, "sk-abc") {
		t.Fatalf("first = %+v, %v", first, err)
	}
	if _, err := add(Memory{Kind: Procedural, Content: first.Content}); !errors.Is(err, ErrMemory) {
		t.Errorf("a duplicate was saved: %v", err)
	}
	second, err := add(Memory{Kind: Procedural, Content: "Use spaces.", Replaces: first.ID, Version: 2})
	if err != nil {
		t.Fatal(err)
	}
	// Rules are refused when they are added, so none is left out later.
	for i := 0; ; i++ {
		if _, err = add(Memory{Kind: Procedural, Content: fmt.Sprint(i, strings.Repeat(" word", 190))}); err != nil {
			break
		}
	}
	if !errors.Is(err, ErrMemory) {
		t.Errorf("limit = %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	if store, err = OpenStore(ctx, file); err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	all, err := store.Memories(ctx, "p")
	if err != nil || all[0].Status != MemoryArchived || all[1].ID != second.ID || all[1].Version != 2 || all[1].Status != MemoryActive {
		t.Errorf("after a restart: %+v, %v", all[:2], err)
	}
}

func TestUnreadableRulesKeepAgentsFromStarting(t *testing.T) {
	t.Parallel()
	f := reviewed(t, 0)
	if _, err := f.store.db.Exec("INSERT INTO project_memories VALUES ('m', ?, 'damaged')", Project(context.Background(), f.o.Repository)); err != nil {
		t.Fatal(err)
	}
	f.run(Failed)
	if len(f.agents.prompts("api")) != 0 {
		t.Error("an agent worked without the project's rules")
	}
}

func TestFileOfTheFirstVersionIsUpgraded(t *testing.T) {
	t.Parallel()
	f := reviewed(t, 0)
	ctx := context.Background()
	if _, err := f.store.db.Exec("DROP TABLE project_memories; DROP TABLE attempt_events; PRAGMA user_version = 1"); err != nil {
		t.Fatal(err)
	}
	var file string
	if err := f.store.db.QueryRow("SELECT file FROM pragma_database_list WHERE name = 'main'").Scan(&file); err != nil {
		t.Fatal(err)
	}
	_ = f.store.Close()
	store, err := OpenStore(ctx, file)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if o, err := store.Load(ctx, f.o.ID); err != nil || o.Description != f.o.Description {
		t.Errorf("objective = %+v, %v", o, err)
	}
	// Filled in one step, because a thousand saves can take over a minute on a slow disk.
	if _, err := store.db.Exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ?)
		INSERT INTO attempt_events (objective_id, attempt, time, kind, text) SELECT ?, 'a', '2026-01-01T00:00:00Z', 'tool', 'ls' FROM n`, maxTraces-1, f.o.ID); err != nil {
		t.Fatal(err)
	}
	before := time.Now()
	for range 3 {
		if err := store.SaveTrace(ctx, f.o.ID, domain.TaskID("a"), "tool", "ls"); err != nil {
			t.Fatal(err)
		}
	}
	if all, err := store.Traces(ctx, f.o.ID); err != nil || len(all) != maxTraces || all[maxTraces-1].Time.Before(before) {
		t.Errorf("%d traces, %v", len(all), err)
	}
}
