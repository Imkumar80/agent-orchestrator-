package app_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"github.com/Imkumar80/agent-orchestrator-/internal/app"
	"github.com/Imkumar80/agent-orchestrator-/internal/cli"
	"github.com/Imkumar80/agent-orchestrator-/internal/cli/client"
	"github.com/Imkumar80/agent-orchestrator-/internal/config"
	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func init() {
	app.SessionLogs = func(ctx context.Context, server, session string, out io.Writer) error {
		r := cli.Runner{Out: out, Err: io.Discard, LookupEnv: func(string) (string, bool) { return "", false }}
		return r.Run(ctx, []string{"--server", server, "session", "logs", session})
	}
}

func TestOnboardingControlledACPAgent(t *testing.T) {
	if os.Getenv("ORCH_ONBOARDING_AGENT") != "1" {
		return
	}
	scanner := bufio.NewScanner(os.Stdin)
	work := ""
	for scanner.Scan() {
		var request struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(scanner.Bytes(), &request) != nil {
			os.Exit(2)
		}
		var result any
		switch request.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": 1, "agentCapabilities": map[string]any{}, "authMethods": []any{}}
		case "session/new":
			var p struct {
				CWD string `json:"cwd"`
			}
			json.Unmarshal(request.Params, &p)
			work = p.CWD
			result = map[string]any{"sessionId": "native-onboarding-controlled"}
		case "session/prompt":
			if strings.Contains(string(request.Params), "create controlled marker") {
				if os.WriteFile(filepath.Join(work, "result.txt"), []byte("ONBOARDING_OK"), 0600) != nil {
					os.Exit(3)
				}
			}
			fmt.Fprintln(os.Stdout, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"native-onboarding-controlled","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"controlled response"}}}}`)
			result = map[string]any{"stopReason": "end_turn"}
		default:
			continue
		}
		b, _ := json.Marshal(result)
		fmt.Fprintf(os.Stdout, "{\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":%s}\n", request.ID, b)
	}
	os.Exit(0)
}

// Controlled subprocess acceptance, not live OpenCode/Claude model evidence.
func TestOnboardingProfileDaemonDiagnosticsTaskAndWorkspace(t *testing.T) {
	dir := t.TempDir()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := l.Addr().String()
	l.Close()
	path := filepath.Join(dir, "profile.json")
	definition := config.ACPProcess{Name: domain.ProviderOpenCode, Executable: os.Args[0], Args: []string{"-test.run=^TestOnboardingControlledACPAgent$"}, Directory: dir, Environment: map[string]string{"ORCH_ONBOARDING_AGENT": "1", "GORACE": "atexit_sleep_ms=0"}}
	p := config.Profile{Version: 1, Workspace: dir, Address: address, Database: filepath.Join(dir, "sessions.db"), Providers: []config.ProviderProfile{{Name: domain.ProviderOpenCode, Enabled: true, Executable: os.Args[0], ACP: &definition}}}
	if err := config.SaveProfile(path, p); err != nil {
		t.Fatal(err)
	}
	t.Setenv(config.EnvConfigFile, path)
	for _, key := range []string{config.EnvACPConfig, config.EnvEnabledProviders, config.EnvHTTPAddress, config.EnvDatabasePath, config.EnvWorkspace} {
		t.Setenv(key, "")
		os.Unsetenv(key)
	}
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- (cli.Runner{Out: io.Discard, Err: io.Discard}).Run(ctx, []string{"start", "--no-tui"}) }()
	defer func() {
		stop()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(40 * time.Second):
			t.Error("daemon shutdown did not finish")
		}
	}()
	api, _ := client.New("http://" + address)
	check, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		if _, err := api.Health(check); err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("startup: %v", err)
		case <-check.Done():
			t.Fatal(check.Err())
		case <-tick.C:
		}
	}
	report, err := api.Diagnostics(check, true)
	// Startup runs its own probe. A request that overlaps it is answered without
	// probing, so ask again until a probe result is available.
	for err == nil && report.Providers[0].Session.State == "unverified" {
		select {
		case <-check.Done():
			t.Fatal(check.Err())
		case <-tick.C:
		}
		report, err = api.Diagnostics(check, true)
	}
	if err != nil {
		t.Fatal(err)
	}
	if report.Ready || report.Database.State != "accessible" || report.Workspace.State != "accessible" || report.Providers[0].Session.State != "initialized" {
		t.Fatalf("incorrect non-model readiness: %+v", report)
	}
	accepted, err := api.TestModel(check, domain.ProviderOpenCode, dir)
	if err != nil {
		t.Fatal(err)
	}
	waitCompleted := func(id domain.SessionID) {
		t.Helper()
		for {
			session, err := api.GetSession(check, id)
			if err != nil {
				t.Fatal(err)
			}
			if session.Status.Terminal() {
				if session.Status != domain.SessionCompleted {
					t.Fatalf("unexpected status %s", session.Status)
				}
				return
			}
			select {
			case <-check.Done():
				t.Fatal(check.Err())
			case <-tick.C:
			}
		}
	}
	waitCompleted(accepted.Session.ID)
	verified, err := api.RecordModelTest(check, accepted.Session.ID)
	if err != nil || !verified {
		t.Fatal("explicit controlled readiness result not accepted", err)
	}
	response, err := api.CreateTask(check, domain.Task{ID: "controlled-output", Description: "create controlled marker", Provider: domain.ProviderOpenCode, WorkingDirectory: dir})
	if err != nil {
		t.Fatal(err)
	}
	waitCompleted(response.Session.ID)
	result, err := api.InspectWorkspace(check, "result.txt")
	if err != nil || result.Text != "ONBOARDING_OK" {
		t.Fatal(result, err)
	}
	if _, err := api.InspectWorkspace(check, "../outside"); err == nil {
		t.Fatal("outside workspace inspection accepted")
	}
	report, err = api.Diagnostics(check, false)
	if err != nil || !report.Ready {
		t.Fatal("explicit readiness not recorded", report, err)
	}
	if response.Session.ID == domain.SessionID(response.Session.NativeProviderSessionID) {
		t.Fatal("canonical/native identity conflated")
	}
}

func TestServerSaysHowToChangeABusyPort(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	env := map[string]string{
		config.EnvHTTPAddress: busy.Addr().String(), config.EnvDatabasePath: filepath.Join(t.TempDir(), "sessions.db"), config.EnvCodexExecutable: os.Args[0],
	}
	cfg, err := config.LoadFromLookup(func(k string) (string, bool) { v, ok := env[k]; return v, ok })
	if err != nil {
		t.Fatal(err)
	}
	err = app.RunWithConfig(context.Background(), cfg)
	if err == nil || !strings.Contains(err.Error(), config.EnvHTTPAddress) || !strings.Contains(err.Error(), "agent-orchestrator setup") {
		t.Fatalf("error = %v", err)
	}
}
