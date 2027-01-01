package app

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Imkumar80/agent-orchestrator-/internal/cli/client"
	"github.com/Imkumar80/agent-orchestrator-/internal/config"
	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
)

// TestServerProcess runs the real application in a process that tests can kill.
func TestServerProcess(t *testing.T) {
	if os.Getenv("ORCH_SERVER_PROCESS") != "1" {
		return
	}
	if err := Run(context.Background()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

// TestHardeningAgent is a fake ACP agent. The prompt selects its behaviour. A
// file per agent process grows for as long as the process lives.
func TestHardeningAgent(t *testing.T) {
	if os.Getenv("ORCH_HARDENING_AGENT") != "1" {
		return
	}
	go func() {
		for {
			file, err := os.OpenFile(filepath.Join(os.Getenv("ORCH_AGENT_DIR"), fmt.Sprint(os.Getpid())), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
			if err == nil {
				_, _ = file.WriteString(".")
				_ = file.Close()
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	out := json.NewEncoder(os.Stdout)
	var writing sync.Mutex
	send := func(message map[string]any) {
		writing.Lock()
		defer writing.Unlock()
		message["jsonrpc"] = "2.0"
		_ = out.Encode(message)
	}
	reply := func(id json.RawMessage, result any) {
		send(map[string]any{"id": id, "result": result})
	}
	native := fmt.Sprintf("native-%d", os.Getpid())
	in := bufio.NewReader(os.Stdin)
	var pending json.RawMessage
	stubborn := false
	for {
		line, err := in.ReadBytes('\n')
		if err != nil {
			if stubborn {
				select {} // Outlives its input, as a busy agent would.
			}
			os.Exit(0)
		}
		var request struct {
			ID     json.RawMessage
			Method string
			Params json.RawMessage
		}
		_ = json.Unmarshal(line, &request)
		switch request.Method {
		case "initialize":
			delay, _ := time.ParseDuration(os.Getenv("ORCH_AGENT_DELAY"))
			time.Sleep(delay)
			reply(request.ID, map[string]any{"protocolVersion": 1})
		case "session/new":
			reply(request.ID, map[string]any{"sessionId": native})
		case "session/prompt":
			switch {
			case bytes.Contains(request.Params, []byte("leaks keys")):
				leakKeys(func(text string) {
					send(map[string]any{"method": "session/update", "params": map[string]any{"sessionId": native, "update": map[string]any{
						"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": text}}}})
				})
				send(map[string]any{"id": request.ID, "error": map[string]any{"code": -32000, "message": "refused: " + hiddenKey}})
			case bytes.Contains(request.Params, []byte("stubborn")):
				stubborn = true
			case bytes.Contains(request.Params, []byte("hang")):
				pending = request.ID
			case workName.Match(request.Params):
				pending = request.ID
				go func() {
					work(string(workName.Find(request.Params)), func(text string) {
						send(map[string]any{"method": "session/update", "params": map[string]any{"sessionId": native, "update": map[string]any{
							"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": text}}}})
					})
					reply(request.ID, map[string]any{"stopReason": "end_turn"})
				}()
			default:
				reply(request.ID, map[string]any{"stopReason": "end_turn"})
			}
		case "session/cancel":
			if pending != nil {
				reply(pending, map[string]any{"stopReason": "cancelled"})
			}
		}
	}
}

type testServer struct {
	*client.Client
	base, dir, workspace string
	env                  []string
	process              *exec.Cmd
	output               *bytes.Buffer
}

func newTestServer(t *testing.T, settings map[string]string, agentDelay time.Duration) *testServer {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	_ = listener.Close()
	root := t.TempDir()
	s := &testServer{base: "http://" + address, dir: filepath.Join(root, "agents"), workspace: filepath.Join(root, "workspace")}
	for _, dir := range []string{s.dir, s.workspace} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	definition, _ := json.Marshal(config.ACPProcess{
		Name: domain.ProviderOpenCode, Executable: os.Args[0], Args: []string{"-test.run=^TestHardeningAgent$"},
		Environment: map[string]string{
			"ORCH_HARDENING_AGENT": "1", "ORCH_SERVER_PROCESS": "", "ORCH_AGENT_DIR": s.dir,
			"ORCH_AGENT_DELAY": agentDelay.String(), "GORACE": "atexit_sleep_ms=0",
		},
		StartupTimeout: "2m", ShutdownTimeout: "500ms", DrainTimeout: "500ms",
	})
	values := map[string]string{
		"ORCH_SERVER_PROCESS": "1", config.EnvHTTPAddress: address, config.EnvDatabasePath: filepath.Join(root, "app.db"),
		config.EnvEnabledProviders: "opencode", config.EnvMemoryEnabled: "false", config.EnvACPConfig: string(definition),
		config.EnvWorkspace: s.workspace,
	}
	for key, value := range settings {
		values[key] = value
	}
	s.env = os.Environ()
	for key, value := range values {
		s.env = append(s.env, key+"="+value)
	}
	if s.Client, err = client.New(s.base); err != nil {
		t.Fatal(err)
	}
	s.start(t)
	t.Cleanup(func() {
		s.kill() // It has ended, so its log is complete.
		if t.Failed() {
			t.Logf("log of the last server:\n%s", s.output)
		}
	})
	return s
}

func (s *testServer) command() (*exec.Cmd, *bytes.Buffer) {
	output := &bytes.Buffer{}
	cmd := exec.Command(os.Args[0], "-test.run=^TestServerProcess$")
	cmd.Env, cmd.Stdout, cmd.Stderr = s.env, output, output
	cmd.WaitDelay = time.Second
	return cmd, output
}

func (s *testServer) start(t *testing.T) {
	t.Helper()
	s.process, s.output = s.command()
	if err := s.process.Start(); err != nil {
		t.Fatal(err)
	}
	eventually(t, 10*time.Second, "the server to answer", func() bool {
		_, err := s.Health(context.Background())
		return err == nil
	})
}

func (s *testServer) kill() {
	_ = s.process.Process.Kill()
	_ = s.process.Wait()
}

func (s *testServer) task(id, description string) domain.Task {
	return domain.Task{ID: domain.TaskID(id), Description: description, Provider: domain.ProviderOpenCode, WorkingDirectory: s.workspace, CreatedAt: time.Now().UTC()}
}

func (s *testServer) create(t *testing.T, id, description string) domain.SessionID {
	t.Helper()
	response, err := s.CreateTask(context.Background(), s.task(id, description))
	if err != nil {
		t.Fatal(err)
	}
	return response.Session.ID
}

func (s *testServer) ended(t *testing.T, id domain.SessionID) domain.Session {
	t.Helper()
	var session domain.Session
	eventually(t, 15*time.Second, "the session to end", func() bool {
		session, _ = s.GetSession(context.Background(), id)
		return session.Status.Terminal()
	})
	return session
}

func (s *testServer) agentsStarted() int {
	entries, _ := os.ReadDir(s.dir)
	return len(entries)
}

func (s *testServer) agentsAlive() bool {
	size := func() (total int64) {
		entries, _ := os.ReadDir(s.dir)
		for _, entry := range entries {
			if info, err := os.Stat(filepath.Join(s.dir, entry.Name())); err == nil {
				total += info.Size()
			}
		}
		return total
	}
	before := size()
	time.Sleep(300 * time.Millisecond)
	return size() != before
}

func eventually(t *testing.T, limit time.Duration, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(limit); !done(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func assertAPIError(t *testing.T, err error, status int, code string) {
	t.Helper()
	var answered *client.APIError
	if !errors.As(err, &answered) || answered.Status != status || answered.Code != code {
		t.Errorf("error = %v, want %d %s", err, status, code)
	}
}

func TestServerCrashStopsAgentsAndAllowsImmediateRestart(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, nil, 0)
	id := s.create(t, "crash", "stubborn")
	eventually(t, 5*time.Second, "the agent", func() bool { return s.agentsStarted() == 1 })

	competitor, output := s.command()
	if err := competitor.Run(); err == nil || !strings.Contains(output.String(), "another orchestrator instance") {
		t.Fatalf("a second server on the same database was not refused: %v\n%s", err, output)
	}
	if !s.agentsAlive() {
		t.Fatal("the agent is not running, so this test would prove nothing")
	}

	s.kill()
	eventually(t, 6*time.Second, "the agent of the killed server to end", func() bool { return !s.agentsAlive() })
	restarted := time.Now()
	s.start(t)
	if took := time.Since(restarted); took > 8*time.Second {
		t.Errorf("restart after a crash took %s", took)
	}
	if session := s.ended(t, id); session.Status == domain.SessionCompleted {
		t.Errorf("the interrupted session is stored as %s", session.Status)
	}
	if got := s.ended(t, s.create(t, "after", "ok")); got.Status != domain.SessionCompleted {
		t.Errorf("a task after the restart ended as %s", got.Status)
	}
}

func TestRepeatedTaskStartsOneAgent(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, nil, 200*time.Millisecond)
	task := s.task("same", "ok")
	ids := make([]domain.SessionID, 12)
	var group sync.WaitGroup
	for i := range ids {
		group.Go(func() {
			response, err := s.CreateTask(context.Background(), task)
			if err != nil {
				t.Error(err)
			}
			ids[i] = response.Session.ID
		})
	}
	group.Wait()
	s.ended(t, ids[0])
	task.CreatedAt = task.CreatedAt.Add(time.Minute) // A retry may have a new time.
	response, err := s.CreateTask(context.Background(), task)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range append(ids, response.Session.ID) {
		if id != ids[0] {
			t.Errorf("sessions %s and %s for one task", ids[0], id)
		}
	}
	if count := s.agentsStarted(); count != 1 {
		t.Errorf("%d agents were started for one task", count)
	}
	_, err = s.CreateTask(context.Background(), s.task("same", "something else"))
	assertAPIError(t, err, http.StatusConflict, "task_id_conflict")

	// The decision is stored, so it survives a restart.
	s.kill()
	s.start(t)
	if again := s.create(t, "same", "ok"); again != ids[0] {
		t.Errorf("after a restart the task got session %s instead of %s", again, ids[0])
	}
}

func TestTaskLimitFreesSlots(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, map[string]string{config.EnvMaxActiveTasks: "2"}, 0)
	first := s.create(t, "one", "hang")
	s.create(t, "two", "hang")
	_, err := s.CreateTask(context.Background(), s.task("three", "ok"))
	assertAPIError(t, err, http.StatusTooManyRequests, "too_many_tasks")
	if again := s.create(t, "one", "hang"); again != first {
		t.Error("a repeated request was not answered at the limit")
	}
	if _, err := s.CancelSession(context.Background(), first); err != nil {
		t.Fatal(err)
	}
	s.ended(t, first)
	eventually(t, 5*time.Second, "a free slot", func() bool {
		_, err := s.CreateTask(context.Background(), s.task("three", "ok"))
		return err == nil
	})
	for i := range 6 { // Ended tasks must not use up slots.
		id := fmt.Sprintf("next-%d", i)
		eventually(t, 5*time.Second, "a free slot", func() bool {
			_, err := s.CreateTask(context.Background(), s.task(id, "ok"))
			return err == nil
		})
	}
}

func TestAgentThatCannotStartIsExplainedInTheLog(t *testing.T) {
	t.Parallel()
	program := filepath.Join(t.TempDir(), "agent.exe")
	data, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(program, data, 0o700); err != nil {
		t.Fatal(err)
	}
	definition, _ := json.Marshal(config.ACPProcess{Name: domain.ProviderOpenCode, Executable: program})
	s := newTestServer(t, map[string]string{config.EnvACPConfig: string(definition)}, 0)
	if err := os.Remove(program); err != nil {
		t.Fatal(err)
	}
	_, err = s.CreateTask(context.Background(), s.task("one", "ok"))
	assertAPIError(t, err, http.StatusBadGateway, "provider_start_failed")
	const want = "the agent's program could not be started: "
	if sessions, err := s.ListSessions(context.Background()); err != nil || len(sessions) != 1 || sessions[0].Error == nil || !strings.Contains(sessions[0].Error.Message, want) {
		t.Errorf("sessions = %+v, %v", sessions, err)
	}
	s.kill()
	if log := s.output.String(); !strings.Contains(log, "provider startup failed") || !strings.Contains(log, want) {
		t.Errorf("the log does not say why:\n%s", log)
	}
}

func TestTasksCannotLeaveTheWorkspace(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, nil, 0)
	outside := t.TempDir()
	paths := []string{outside, s.workspace + "/../agents", filepath.Dir(s.workspace), s.workspace + "-other"}
	if link := filepath.Join(s.workspace, "link"); os.Symlink(outside, link) == nil {
		paths = append(paths, link)
	} else {
		t.Log("symlinks are not permitted here; the link case did not run")
	}
	if err := os.Mkdir(s.workspace+"-other", 0o700); err != nil {
		t.Fatal(err)
	}
	for i, path := range paths {
		task := s.task(fmt.Sprintf("outside-%d", i), "ok")
		task.WorkingDirectory = path
		_, err := s.CreateTask(context.Background(), task)
		assertAPIError(t, err, http.StatusForbidden, "workspace_forbidden")
	}
	if count := s.agentsStarted(); count != 0 {
		t.Errorf("%d agents were started outside the workspace", count)
	}
	inside := s.task("inside", "ok")
	inside.WorkingDirectory = filepath.Join(s.workspace, "sub")
	if err := os.Mkdir(inside.WorkingDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateTask(context.Background(), inside); err != nil {
		t.Errorf("a directory in the workspace was refused: %v", err)
	}
}

func TestAPIRefusesOtherSitesAndMissingToken(t *testing.T) {
	t.Parallel()
	token := strings.Repeat("k", 32)
	s := newTestServer(t, map[string]string{config.EnvAPIToken: token}, 0)
	body, _ := json.Marshal(map[string]any{"task": map[string]any{"id": "forged", "description": "ok", "provider": "opencode", "working_directory": s.workspace}})
	send := func(host string, headers map[string]string) int {
		request, _ := http.NewRequest(http.MethodPost, s.base+"/api/v1/tasks", bytes.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer "+token)
		if host != "" {
			request.Host = host
		}
		for key, value := range headers {
			request.Header.Set(key, value)
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		_, _ = io.Copy(io.Discard, response.Body)
		return response.StatusCode
	}
	for name, got := range map[string]int{
		"foreign host":       send("evil.example", nil),
		"loopback-like host": send("127.0.0.1.evil.example", nil),
		"private address":    send("192.168.1.10:8080", nil),
		"foreign origin":     send("", map[string]string{"Origin": "http://evil.example"}),
		"null origin":        send("", map[string]string{"Origin": "null"}),
		"other local port":   send("", map[string]string{"Origin": "http://127.0.0.1:1"}),
		"cross-site fetch":   send("", map[string]string{"Sec-Fetch-Site": "cross-site"}),
	} {
		if got != http.StatusForbidden {
			t.Errorf("%s: status %d, want 403", name, got)
		}
	}
	if got := send("", map[string]string{"Authorization": "Bearer wrong"}); got != http.StatusUnauthorized {
		t.Errorf("wrong token: status %d, want 401", got)
	}
	if _, err := s.ListSessions(context.Background()); err == nil {
		t.Error("a request without the token was accepted")
	}
	if s.agentsStarted() != 0 {
		t.Error("a refused request started an agent")
	}
	if got := send("localhost", map[string]string{"Origin": "http://localhost"}); got != http.StatusAccepted {
		t.Errorf("legitimate request: status %d, want 202", got)
	}
	s.SetToken(token)
	if _, err := s.ListSessions(context.Background()); err != nil {
		t.Errorf("the CLI client with the token was refused: %v", err)
	}
}

func TestIgnoredCancellationIsReportedAsTermination(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, nil, 0)
	for prompt, want := range map[string]string{"stubborn": "terminated", "hang": "acknowledged"} {
		id := s.create(t, prompt, prompt)
		response, err := s.CancelSession(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if response.ProviderAcknowledgmentStatus != want {
			t.Errorf("%s: cancellation reported as %q, want %q", prompt, response.ProviderAcknowledgmentStatus, want)
		}
		session := s.ended(t, id)
		if session.Status != domain.SessionInterrupted {
			t.Errorf("%s: stored as %s", prompt, session.Status)
		}
		if forced := session.Error != nil && session.Error.Code == "cancellation_forced"; forced != (want == "terminated") {
			t.Errorf("%s: stored error %+v", prompt, session.Error)
		}
	}
	eventually(t, 5*time.Second, "all agents to end", func() bool { return !s.agentsAlive() })
}

func TestAbandonedStartupLeavesNoAgent(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, nil, 3*time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 700*time.Millisecond)
	defer cancel()
	if _, err := s.CreateTask(ctx, s.task("abandoned", "stubborn")); err == nil {
		t.Fatal("the start finished before it could be abandoned")
	}
	if err := s.StopTask(context.Background(), "abandoned"); err != nil {
		t.Fatal(err)
	}
	eventually(t, 10*time.Second, "the abandoned agent to end", func() bool { return !s.agentsAlive() })
	sessions, err := s.ListSessions(context.Background())
	if err != nil || len(sessions) != 1 {
		t.Fatal(sessions, err)
	}
	if session := s.ended(t, sessions[0].ID); session.Status == domain.SessionCompleted {
		t.Errorf("stored as %s", session.Status)
	}
}

// The real durations take a minute, so they only run on request.
func TestSlowAgentStartup(t *testing.T) {
	delays := []time.Duration{time.Second}
	if os.Getenv("ORCH_SLOW_TESTS") == "1" {
		delays = []time.Duration{5 * time.Second, 13 * time.Second, 30 * time.Second, 60 * time.Second}
	}
	for _, delay := range delays {
		t.Run(delay.String(), func(t *testing.T) {
			t.Parallel()
			s := newTestServer(t, nil, delay)
			began := time.Now()
			id := s.create(t, "slow", "ok")
			if took := time.Since(began); took < delay {
				t.Errorf("startup took %s, less than the agent's %s", took, delay)
			}
			if got := s.ended(t, id); got.Status != domain.SessionCompleted || s.agentsStarted() != 1 {
				t.Errorf("ended as %s with %d agents", got.Status, s.agentsStarted())
			}
		})
	}
}

type leaseFunc func(attempt int) (bool, error)

type fakeLease struct {
	mu       sync.Mutex
	attempts int
	result   leaseFunc
}

func (f *fakeLease) RenewStartupLease(context.Context, string, time.Time, time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.attempts++
	return f.result(f.attempts)
}

func (f *fakeLease) count() int { f.mu.Lock(); defer f.mu.Unlock(); return f.attempts }

func TestLeaseRenewalSurvivesTemporaryFailures(t *testing.T) {
	t.Parallel()
	locked := errors.New("database is locked")
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	run := func(result leaseFunc) (*fakeLease, chan error) {
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		store, lost := &fakeLease{result: result}, make(chan error, 1)
		go renewLease(ctx, store, "me", 192*time.Millisecond, lost, logger)
		return store, lost
	}
	store, lost := run(func(attempt int) (bool, error) {
		if attempt%20 != 0 { // Recovers after 19 failures in a row.
			return false, locked
		}
		return true, nil
	})
	eventually(t, 20*time.Second, "two recoveries", func() bool { return store.count() > 40 })
	select {
	case err := <-lost:
		t.Errorf("a temporary failure stopped the server: %v", err)
	default:
	}
	for name, result := range map[string]leaseFunc{
		"another owner":     func(int) (bool, error) { return false, nil },
		"unusable database": func(int) (bool, error) { return false, locked },
	} {
		_, lost := run(result)
		select {
		case err := <-lost:
			if errors.Is(err, locked) != (name == "unusable database") {
				t.Errorf("%s: %v", name, err)
			}
		case <-time.After(10 * time.Second):
			t.Errorf("%s: the loss was not reported", name)
		}
	}
}
