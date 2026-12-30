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
	newComputer(t, "codex")
	dir := t.TempDir()
	path := filepath.Join(dir, "profile.json")
	input := strings.Join([]string{dir, "127.0.0.1:8234", filepath.Join(dir, "db.sqlite"), "none", "codex", "", "", "", "", "skip", "no", ""}, "\n")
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
	r.In = strings.NewReader("\n\n\n\nskip\nno\n")
	if err = r.Run(context.Background(), []string{"--config", path, "setup"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Resuming existing setup") {
		t.Fatal("not resumable")
	}
}

func TestSetupRetainsUnavailableProviderAsDisabledDraft(t *testing.T) {
	newComputer(t, "claude-agent-acp")
	dir := t.TempDir()
	path := filepath.Join(dir, "profile.json")
	input := strings.Join([]string{dir, "127.0.0.1:8235", filepath.Join(dir, "db.sqlite"), "none", "codex", "builtin", filepath.Join(dir, "not-installed")}, "\n") + strings.Repeat("\n", 20)
	r := Runner{In: strings.NewReader(input), Out: io.Discard, Err: io.Discard, LookupEnv: emptyEnv}
	if err := r.Run(context.Background(), []string{"--config", path, "setup"}); err != nil {
		t.Fatal(err)
	}
	p, err := config.ReadProfile(path)
	if err != nil || len(p.Providers) != 2 || p.Providers[0].Enabled || !p.Providers[1].Enabled {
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

func TestCommandsSayHowToStartAnUnreachableServer(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	server.Close()
	for _, command := range [][]string{
		{"doctor"}, {"provider", "list"}, {"session", "list"}, {"session", "logs", "ses_1"},
		{"task", "create", "--description", "x"}, {"memory", "search", "--query", "x"},
	} {
		err := Runner{Out: io.Discard, Err: io.Discard, LookupEnv: emptyEnv}.Run(context.Background(), append([]string{"--server", server.URL}, command...))
		if err == nil || strings.Count(err.Error(), "agent-orchestrator serve") != 1 || !strings.Contains(err.Error(), server.URL) {
			t.Errorf("%v: error = %v", command, err)
		}
	}
}

func TestStartSaysHowToMatchTheServerAddress(t *testing.T) {
	r := Runner{Out: io.Discard, Err: io.Discard, LookupEnv: func(k string) (string, bool) {
		if k == config.EnvHTTPAddress {
			return "127.0.0.1:1", true
		}
		return "", false
	}}
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()
	err := r.Run(context.Background(), []string{"--server", server.URL, "start", "--no-tui"})
	if err == nil || !strings.Contains(err.Error(), "ORCHESTRATOR_SERVER_URL=http://127.0.0.1:1") {
		t.Fatalf("error = %v", err)
	}
}

func TestSetupRefusesABadAddressBeforeAskingForProviders(t *testing.T) {
	dir := t.TempDir()
	var out strings.Builder
	r := Runner{In: strings.NewReader(dir + "\n8081\n\nskip\nyes\n"), Out: &out, Err: io.Discard, LookupEnv: emptyEnv}
	err := r.Run(context.Background(), []string{"--config", filepath.Join(dir, "profile.json"), "setup"})
	if err == nil || !strings.Contains(err.Error(), "host:port") || strings.Contains(out.String(), "Provider [") {
		t.Fatalf("error = %v\n%s", err, &out)
	}
}

func TestRunAndAcceptOutsideARepositorySayWhereToRun(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			io.WriteString(w, `{"status":"ok"}`)
			return
		}
		io.WriteString(w, `{"providers":[{"name":"codex","available":true}]}`)
	}))
	defer server.Close()
	dir := t.TempDir()
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(dir))
	for _, command := range [][]string{{"run", "--description", "x", "--repo", dir, "--", "true"}, {"accept", "--repo", dir, "task_1"}} {
		err := Runner{Out: io.Discard, Err: io.Discard, LookupEnv: emptyEnv}.Run(context.Background(), append([]string{"--server", server.URL}, command...))
		if err == nil || !strings.Contains(err.Error(), "--repo") || !strings.Contains(err.Error(), "not a git repository") {
			t.Errorf("%v: error = %v", command, err)
		}
	}
}

func TestSetupSavesWhereOtherCommandsRead(t *testing.T) {
	newComputer(t, "codex")
	home, workspace := t.TempDir(), t.TempDir()
	env := map[string]string{"HOME": home, "APPDATA": home}
	lookup := func(k string) (string, bool) { v, ok := env[k]; return v, ok }
	setup := func(address string, args ...string) {
		t.Helper()
		input := workspace + "\n" + address + strings.Repeat("\n", 20)
		r := Runner{In: strings.NewReader(input), Out: io.Discard, Err: io.Discard, LookupEnv: lookup}
		if err := r.Run(context.Background(), append(args, "setup")); err != nil {
			t.Fatal(err)
		}
	}
	setup("127.0.0.1:8236")
	if _, profile, err := config.ProfileLookup(lookup); err != nil || profile == nil || profile.Address != "127.0.0.1:8236" {
		t.Fatalf("profile = %+v, %v", profile, err)
	}
	// Both ways to name another profile leave the default one alone.
	setup("127.0.0.1:8237", "--config", filepath.Join(home, "flag.json"))
	env[config.EnvConfigFile] = filepath.Join(home, "variable.json")
	setup("127.0.0.1:8238")
	delete(env, config.EnvConfigFile)
	for path, want := range map[string]string{"flag.json": "127.0.0.1:8237", "variable.json": "127.0.0.1:8238"} {
		if profile, err := config.ReadProfile(filepath.Join(home, path)); err != nil || profile.Address != want {
			t.Errorf("%s: %+v, %v", path, profile, err)
		}
	}
	if _, profile, err := config.ProfileLookup(lookup); err != nil || profile == nil || profile.Address != "127.0.0.1:8236" {
		t.Errorf("default profile = %+v, %v", profile, err)
	}
}
