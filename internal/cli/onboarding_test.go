package cli

import (
	"context"
	"github.com/Imkumar80/agent-orchestrator-/internal/config"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestStartReusesOnlyMatchingDaemonWithoutTakingOwnership(t *testing.T) {
	cfg, err := config.LoadFromLookup(emptyEnv)
	if err != nil {
		t.Fatal(err)
	}
	var matching atomic.Bool
	matching.Store(true)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		identity := cfg.Identity()
		if !matching.Load() {
			identity = "other"
		}
		if r.URL.Path == "/health" {
			io.WriteString(w, `{"status":"ok"}`)
			return
		}
		io.WriteString(w, `{"identity":"`+identity+`","ready":false}`)
	}))
	defer server.Close()
	runner := Runner{Out: io.Discard, Err: io.Discard, LookupEnv: emptyEnv}
	args := []string{"--server", server.URL, "start", "--no-tui"}
	if err = runner.Run(context.Background(), args); err != nil {
		t.Fatal(err)
	}
	response, err := http.Get(server.URL + "/health")
	if err != nil {
		t.Fatal("existing daemon was stopped", err)
	}
	response.Body.Close()
	matching.Store(false)
	if runner.Run(context.Background(), args) == nil {
		t.Fatal("different daemon reused")
	}
}

func TestSetupConfirmationAndResumption(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "profile.json")
	input := strings.Join([]string{dir, "127.0.0.1:8234", filepath.Join(dir, "db.sqlite"), "skip", "no", ""}, "\n")
	var out strings.Builder
	r := Runner{In: strings.NewReader(input), Out: &out, Err: io.Discard, LookupEnv: emptyEnv}
	if err := r.Run(context.Background(), []string{"--config", path, "setup"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("saved without confirmation")
	}
	input = strings.Replace(input, "skip\nno\n", "skip\nyes\n", 1)
	r.In = strings.NewReader(input)
	if err := r.Run(context.Background(), []string{"--config", path, "setup"}); err != nil {
		t.Fatal(err)
	}
	p, err := config.ReadProfile(path)
	if err != nil || p.Workspace != dir {
		t.Fatal(p, err)
	}
	if _, err = os.Stat(p.Database); err != nil {
		t.Fatal("SQLite not initialized", err)
	}
	out.Reset()
	r.In = strings.NewReader("\n\n\nskip\nno\n")
	if err = r.Run(context.Background(), []string{"--config", path, "setup"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Resuming existing setup") {
		t.Fatal("not resumable")
	}
}

func TestSetupRetainsUnavailableProviderAsDisabledDraft(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "profile.json")
	input := strings.Join([]string{dir, "127.0.0.1:8235", filepath.Join(dir, "db.sqlite"), "codex", "builtin", filepath.Join(dir, "not-installed"), "", "no", "skip", "yes", ""}, "\n")
	r := Runner{In: strings.NewReader(input), Out: io.Discard, Err: io.Discard, LookupEnv: emptyEnv}
	if err := r.Run(context.Background(), []string{"--config", path, "setup"}); err != nil {
		t.Fatal(err)
	}
	p, err := config.ReadProfile(path)
	if err != nil || len(p.Providers) != 1 || p.Providers[0].Enabled {
		t.Fatal("unavailable provider was enabled", p, err)
	}
}
func TestDoctorNeverMakesModelRequestWithoutExplicitCostApproval(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		t.Errorf("unexpected request without cost consent: %s", r.URL.Path)
	}))
	defer server.Close()
	r := Runner{Out: io.Discard, Err: io.Discard, LookupEnv: emptyEnv}
	err := r.Run(context.Background(), []string{"--server", server.URL, "doctor", "--test-model", "codex"})
	if err == nil || calls != 0 {
		t.Fatalf("consent boundary: err=%v calls=%d", err, calls)
	}
}
func TestDoctorRejectsHealthOnlyAsFullyReady(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			io.WriteString(w, `{"status":"ok"}`)
			return
		}
		io.WriteString(w, `{"server":{"state":"healthy"},"providers":[{"name":"claude","authentication":{"state":"authentication_required"}}],"ready":false}`)
	}))
	defer server.Close()
	r := Runner{Out: io.Discard, Err: io.Discard, LookupEnv: emptyEnv}
	if r.Run(context.Background(), []string{"--server", server.URL, "doctor"}) == nil {
		t.Fatal("healthy HTTP masked provider readiness failure")
	}
}

func TestStartReportsOccupiedPortWithoutStoppingItsOwner(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()
	address := strings.TrimPrefix(server.URL, "http://")
	r := Runner{Out: io.Discard, Err: io.Discard, LookupEnv: func(k string) (string, bool) {
		if k == config.EnvHTTPAddress {
			return address, true
		}
		return "", false
	}}
	err := r.Run(context.Background(), []string{"--server", server.URL, "start", "--no-tui"})
	if err == nil || !strings.Contains(err.Error(), "port unavailable") {
		t.Fatal("port conflict not diagnosed", err)
	}
	response, err := http.Get(server.URL)
	if err != nil {
		t.Fatal("existing listener was stopped", err)
	}
	response.Body.Close()
}
