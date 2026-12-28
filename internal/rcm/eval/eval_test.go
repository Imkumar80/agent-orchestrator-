package eval

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

func loadConfig(t *testing.T) Config {
	t.Helper()
	raw, err := os.ReadFile("../../../docs/rcm/eval/config.json")
	if err != nil {
		t.Fatal(err)
	}
	var cfg Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	cfg.Seeds = cfg.Seeds[:2]
	return cfg
}

func TestRunsAreDeterministic(t *testing.T) {
	cfg := loadConfig(t)
	a, err := Execute(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := Execute(context.Background(), cfg)
	if !reflect.DeepEqual(a, b) {
		t.Fatal("two runs of the same config differ")
	}
}

func TestBookmarkArmKeepsSuccessAndRecoversExactly(t *testing.T) {
	runs, err := Execute(context.Background(), loadConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	peak := map[string]map[string]int{}
	for _, r := range runs {
		if r.ExecutionFailures != 0 {
			t.Fatalf("%+v", r)
		}
		if r.Condition == "B_bookmark_load" {
			if !r.Success || r.RecoveryChecks != r.RecoveryExact || r.BookmarkCount == 0 {
				t.Fatalf("bookmark arm: %+v", r)
			}
		}
		if r.Condition == "A_baseline" && (!r.Success || r.BookmarkCount != 0) {
			t.Fatalf("baseline: %+v", r)
		}
		if peak[r.Task] == nil {
			peak[r.Task] = map[string]int{}
		}
		peak[r.Task][r.Condition] += r.PeakContextBytes
	}
	for task, p := range peak {
		if p["B_bookmark_load"] >= p["A_baseline"] {
			t.Fatalf("%s: bookmark peak context %d is not below baseline %d", task, p["B_bookmark_load"], p["A_baseline"])
		}
	}
}
