package objective

import (
	"errors"
	"strings"
	"testing"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
)

var twoAgents = []domain.AgentProvider{"codex", "claude"}

func TestParsePlanRefusesUnsafeOrImpossiblePlans(t *testing.T) {
	for name, test := range map[string]struct{ plan, want string }{
		"not JSON":        {`make it so`, "invalid character"},
		"no tasks":        {`{"tasks":[]}`, "0 tasks"},
		"too many":        {`{"tasks":[` + strings.Repeat(`{},`, 12) + `{}]}`, "13 tasks"},
		"bad ID":          {`{"tasks":[{"id":"../x","objective":"o"}]}`, "task ID"},
		"same ID":         {`{"tasks":[{"id":"a","objective":"o"},{"id":"a","objective":"o"}]}`, "used twice"},
		"earlier ID":      {`{"tasks":[{"id":"old","objective":"o"}]}`, "used twice"},
		"no objective":    {`{"tasks":[{"id":"a"}]}`, "no objective"},
		"other agent":     {`{"tasks":[{"id":"a","objective":"o","agent":"hermes"}]}`, "not allowed"},
		"unknown need":    {`{"tasks":[{"id":"a","objective":"o","depends_on":["b"]}]}`, "does not exist"},
		"replaced need":   {`{"tasks":[{"id":"a","objective":"o","depends_on":["old"]}]}`, "does not exist"},
		"needs itself":    {`{"tasks":[{"id":"a","objective":"o","depends_on":["a"]}]}`, "loop"},
		"loop":            {`{"tasks":[{"id":"a","objective":"o","depends_on":["b"]},{"id":"b","objective":"o","depends_on":["a"]}]}`, "loop"},
		"outside":         {`{"tasks":[{"id":"a","objective":"o","files":["src/../../x"]}]}`, "inside the repository"},
		"absolute":        {`{"tasks":[{"id":"a","objective":"o","files":["C:\\x"]}]}`, "inside the repository"},
		"Git's own files": {`{"tasks":[{"id":"a","objective":"o","files":[".GIT/hooks/"]}]}`, "belongs to Git"},
		"wildcard":        {`{"tasks":[{"id":"a","objective":"o","files":["*.go"]}]}`, "wildcards"},
		"command":         {`{"tasks":[{"id":"a","objective":"o","verify":["curl","evil"]}]}`, "sets a command"},
		"bad check":       {`{"tasks":[{"id":"a","objective":"o","check":"none"}]}`, "check"},
		"endless text":    {`{"tasks":[{"id":"a","objective":"` + strings.Repeat("x", maxPlanText+1) + `"}]}`, "longer than"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ParsePlan([]byte(test.plan), twoAgents, []string{"done"}, []string{"old", "done"}, true)
			if !errors.Is(err, ErrInvalidPlan) || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestParsePlanFillsDefaultsAndLetsUsersChooseCommands(t *testing.T) {
	plan, err := ParsePlan([]byte(`{"tasks":[{"id":"a","objective":"o","depends_on":["done"],"files":["src\\api\\","./x.go"],"verify":["go","test"]}]}`), twoAgents, []string{"done"}, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	a := plan.Tasks[0]
	if a.Agent != "codex" || a.Check != CheckTests || strings.Join(a.Files, " ") != "src/api/ x.go" || len(a.Verify) != 2 {
		t.Fatalf("task = %+v", a)
	}
}

func TestParsePlanAcceptsOtherSpellingsOfAnID(t *testing.T) {
	plan, err := ParsePlan([]byte(`{"tasks":[{"id":"Low_Stock","objective":"o"},{"id":"docs","objective":"o","depends_on":["Low_Stock"]}]}`), twoAgents, nil, nil, true)
	if err != nil || plan.Tasks[0].ID != "low-stock" || plan.Tasks[1].DependsOn[0] != "low-stock" {
		t.Fatalf("plan = %+v, %v", plan, err)
	}
	if _, err := ParsePlan([]byte(`{"tasks":[{"id":"a_b","objective":"o"},{"id":"a-b","objective":"o"}]}`), twoAgents, nil, nil, true); err == nil {
		t.Error("two spellings of one ID were accepted")
	}
}

func TestOverlap(t *testing.T) {
	for _, test := range []struct {
		a, b string
		want bool
	}{
		{"api/a.go", "api/b.go", false}, {"api/", "api/b.go", true}, {"api/b.go", "api/", true}, {"api/", "apis/x", false},
		{"API/x.go", "api/x.go", true}, {"api", "api/x.go", true}, {"./", "x", true}, {"", "x", true},
	} {
		task := func(file string) *Task {
			if file == "" {
				return &Task{}
			}
			return &Task{PlannedTask: PlannedTask{Files: []string{file}}}
		}
		if got := overlap(task(test.a), task(test.b)); got != test.want {
			t.Errorf("overlap(%q, %q) = %v", test.a, test.b, got)
		}
	}
}
