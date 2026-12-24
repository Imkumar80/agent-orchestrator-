package cli

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestRunRefusesAnUnknownProviderBeforeCreatingAWorktree(t *testing.T) {
	repo := runTestRepository(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/providers" {
			fmt.Fprint(w, `{"providers":[{"name":"codex","available":true},{"name":"hermes","available":false},{"name":"my-agent","available":true,"readiness":{"display_name":"Mine"}}]}`)
			return
		}
		if r.Method == http.MethodPost {
			t.Error("a task was submitted")
		}
		fmt.Fprint(w, `{"status":"ok"}`)
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for name, want := range map[string]string{"my-agnt": "is not enabled", "hermes": "is not enabled", "my agent": "invalid provider name"} {
		err := Runner{Out: io.Discard, Err: io.Discard, LookupEnv: emptyEnv}.Run(ctx, []string{"--server", server.URL, "run", "--repo", repo, "--provider", name, "--description", "x", "--", "true"})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	command := exec.Command("git", "worktree", "list")
	command.Dir = repo
	if trees, err := command.Output(); err != nil || strings.Count(string(trees), "\n") != 1 {
		t.Errorf("worktrees: %s, %v", trees, err)
	}
	var out strings.Builder
	if err := (Runner{Out: &out, Err: io.Discard, LookupEnv: emptyEnv}).Run(context.Background(), []string{"--server", server.URL, "provider", "list"}); err != nil || !strings.Contains(out.String(), "my-agent (Mine)") {
		t.Errorf("list: %v\n%s", err, out.String())
	}
}
