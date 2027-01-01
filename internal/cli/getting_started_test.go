package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Imkumar80/agent-orchestrator-/internal/config"
	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
)

// TestMain lets this program stand in for the agents that setup finds on PATH. It
// is linked there under their names, so the real detection and adapters are used.
func TestMain(m *testing.M) {
	name := strings.TrimSuffix(strings.ToLower(filepath.Base(os.Args[0])), ".exe")
	switch {
	case name == "codex":
		installedCodex(os.Args[1:])
	case name == "claude-agent-acp":
		installedClaude(os.Args[1:])
	case name == "node" && len(os.Args) > 1 && strings.Contains(filepath.ToSlash(os.Args[1]), "claude-agent-acp/dist/index.js"):
		installedClaude(os.Args[2:])
	}
	code := m.Run()
	if programCopy != "" {
		_ = os.RemoveAll(filepath.Dir(programCopy))
	}
	os.Exit(code)
}

var programCopy string

// testProgram is the file that the fake programs are linked to. Some versions of
// Windows refuse to delete any link to a running program, so there it is a copy.
func testProgram(t *testing.T) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		return self
	}
	if programCopy == "" {
		folder, err := os.MkdirTemp("", "fake-programs")
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(self)
		if err != nil {
			t.Fatal(err)
		}
		programCopy = filepath.Join(folder, "program.exe")
		if err := os.WriteFile(programCopy, data, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return programCopy
}

// behaviour reads a file next to the fake agent. Every start is recorded there.
func behaviour(args []string) (folder, mode string) {
	program, _ := os.Executable()
	if filepath.IsAbs(os.Args[0]) {
		program = os.Args[0] // Linux resolves links in os.Executable.
	}
	folder = filepath.Dir(program)
	log, err := os.OpenFile(filepath.Join(folder, "calls"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		os.Exit(90)
	}
	fmt.Fprintln(log, strings.Join(args, " "))
	log.Close()
	data, _ := os.ReadFile(filepath.Join(folder, "mode"))
	return folder, string(data)
}

func installedCodex(args []string) {
	_, mode := behaviour(args)
	if slices.Contains(args, "login") {
		if mode == "signed out" {
			fmt.Fprintln(os.Stderr, "Not logged in")
			os.Exit(1)
		}
		fmt.Fprintln(os.Stderr, "Logged in using ChatGPT")
		os.Exit(0)
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
	if mode == "malformed" {
		fmt.Println("<html>not json</html>")
		os.Exit(0)
	}
	fmt.Println(`{"type":"thread.started","thread_id":"019f0000-0000-7000-8000-000000000001"}`)
	fmt.Println(`{"type":"turn.started"}`)
	if mode == "crash" {
		os.Exit(9)
	}
	if text, ok := strings.CutPrefix(mode, "stderr:"); ok {
		fmt.Fprintln(os.Stderr, "private note about the task")
		fmt.Fprintln(os.Stderr, text)
		os.Exit(1)
	}
	if err := os.WriteFile("code.txt", []byte("fixed"), 0o600); err != nil {
		os.Exit(91)
	}
	fmt.Println(`{"type":"turn.completed","usage":{"input_tokens":100,"cached_input_tokens":0,"output_tokens":10}}`)
	os.Exit(0)
}

// installedClaude asks before it edits and before it runs a command, as the real
// bridge does in its default mode. In the mode "auto" it would not ask.
func installedClaude(args []string) {
	folder, mode := behaviour(args)
	if slices.Contains(args, "--cli") {
		fmt.Printf("{\"loggedIn\":%t}\n", mode != "signed out")
		os.Exit(0)
	}
	in := bufio.NewReader(os.Stdin)
	send := func(value map[string]any) {
		value["jsonrpc"] = "2.0"
		_ = json.NewEncoder(os.Stdout).Encode(value)
	}
	work := ""
	ask := func(id, kind, path string) bool {
		send(map[string]any{"id": id, "method": "session/request_permission", "params": map[string]any{"sessionId": "native", "toolCall": map[string]any{"toolCallId": id, "kind": kind, "locations": []any{map[string]any{"path": path}}},
			"options": []any{map[string]any{"optionId": "allow", "name": "Allow", "kind": "allow_once"}, map[string]any{"optionId": "reject", "name": "Reject", "kind": "reject_once"}}}})
		line, _ := in.ReadBytes('\n')
		return strings.Contains(string(line), `"allow"`)
	}
	for {
		line, err := in.ReadBytes('\n')
		if err != nil {
			os.Exit(0)
		}
		var request struct {
			ID     json.RawMessage
			Method string
			Params struct{ CWD, ModeID string }
		}
		_ = json.Unmarshal(line, &request)
		result := map[string]any{}
		switch request.Method {
		case "initialize":
			result["protocolVersion"] = 1
		case "session/new":
			work = request.Params.CWD
			result["sessionId"] = "native"
			result["modes"] = map[string]any{"currentModeId": "auto", "availableModes": []any{map[string]any{"id": "default", "name": "Default"}, map[string]any{"id": "auto", "name": "Auto"}}}
		case "session/set_mode":
			_ = os.WriteFile(filepath.Join(folder, "selected-mode"), []byte(request.Params.ModeID), 0o600)
		case "session/prompt":
			if ask("command", "execute", work) {
				_ = os.WriteFile(filepath.Join(folder, "command-allowed"), nil, 0o600)
			}
			if ask("outside", "edit", filepath.Join(folder, "outside.txt")) {
				_ = os.WriteFile(filepath.Join(folder, "outside-allowed"), nil, 0o600)
			}
			if ask("edit", "edit", filepath.Join(work, "code.txt")) {
				_ = os.WriteFile(filepath.Join(work, "code.txt"), []byte("fixed"), 0o600)
			}
			result["stopReason"] = "end_turn"
		default:
			continue
		}
		send(map[string]any{"id": request.ID, "result": result})
	}
}

// computer is an isolated PATH, project and configuration for one test.
type computer struct {
	t                  *testing.T
	bin, repo, profile string
	address            string
}

func newComputer(t *testing.T, programs ...string) *computer {
	t.Helper()
	interval := runPollInterval
	runPollInterval = 20 * time.Millisecond
	t.Cleanup(func() { runPollInterval = interval })
	c := &computer{t: t, repo: runTestRepository(t), bin: t.TempDir(), profile: filepath.Join(t.TempDir(), "profile.json")}
	gitProgram, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	for _, program := range programs {
		if program == "claude-agent-acp" && runtime.GOOS == "windows" { // As npm installs it.
			script := filepath.Join(c.bin, "node_modules", "@agentclientprotocol", "claude-agent-acp", "dist", "index.js")
			if err := os.MkdirAll(filepath.Dir(script), 0o700); err != nil {
				t.Fatal(err)
			}
			writeFile(t, script, "")
			writeFile(t, filepath.Join(c.bin, "claude-agent-acp.cmd"), "")
			program = "node"
		}
		if runtime.GOOS == "windows" {
			program += ".exe"
		}
		source := testProgram(t)
		if err := os.Link(source, filepath.Join(c.bin, program)); err != nil {
			data, err := os.ReadFile(source)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(c.bin, program), data, 0o700); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Setenv("PATH", c.bin+string(os.PathListSeparator)+filepath.Dir(gitProgram))
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	c.address = listener.Addr().String()
	listener.Close()
	return c
}

func (c *computer) mode(text string) { writeFile(c.t, filepath.Join(c.bin, "mode"), text) }

func (c *computer) has(name string) bool {
	_, err := os.Stat(filepath.Join(c.bin, name))
	return err == nil
}

// agentRuns counts the starts of Codex that would have reached a model.
func (c *computer) agentRuns() int {
	data, _ := os.ReadFile(filepath.Join(c.bin, "calls"))
	return strings.Count(string(data), "exec")
}

func (c *computer) do(input string, args ...string) (string, error) {
	var out strings.Builder
	err := Runner{In: strings.NewReader(input), Out: &out, Err: &out, LookupEnv: emptyEnv}.Run(context.Background(), append([]string{"--config", c.profile}, args...))
	return out.String(), err
}

// setup answers the first questions and presses Enter for everything else.
func (c *computer) setup(answers ...string) (string, error) {
	all := append([]string{c.repo, c.address, filepath.Join(filepath.Dir(c.profile), "s.db")}, answers...)
	return c.do(strings.Join(all, "\n")+strings.Repeat("\n", 30), "setup")
}

func (c *computer) mustSetup(answers ...string) config.Profile {
	c.t.Helper()
	out, err := c.setup(answers...)
	if err != nil {
		c.t.Fatalf("setup: %v\n%s", err, out)
	}
	p, err := config.ReadProfile(c.profile)
	if err != nil {
		c.t.Fatal(err)
	}
	return p
}

// serve starts the real server from the saved profile.
func (c *computer) serve() {
	c.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- Runner{Out: io.Discard, Err: io.Discard, LookupEnv: emptyEnv}.Run(ctx, []string{"--config", c.profile, "serve"})
	}()
	c.t.Cleanup(sync.OnceFunc(func() {
		cancel()
		if err := <-done; err != nil {
			c.t.Error(err)
		}
	}))
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		connection, err := net.Dial("tcp", c.address)
		if err == nil {
			connection.Close()
			return
		}
		if time.Now().After(deadline) {
			c.t.Fatal(err)
		}
	}
}

func contains(t *testing.T, text string, wanted ...string) {
	t.Helper()
	for _, want := range wanted {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}
}

func gate() []string { return []string{"--", os.Args[0], "-test.run=^TestRunGateHelper$"} }

func TestPressingEnterSetsUpCodexAndRunsATask(t *testing.T) {
	c := newComputer(t, "codex")
	p := c.mustSetup()
	if len(p.Providers) != 1 || p.Providers[0].Name != domain.ProviderCodex || !p.Providers[0].Enabled || p.Providers[0].ACP != nil {
		t.Fatalf("profile = %+v", p)
	}
	c.serve()
	out, err := c.do("", "doctor")
	if err != nil {
		t.Errorf("doctor = %v", err)
	}
	contains(t, out, "Provider: codex", "Binary:               OK", "Authentication:       OK", "Live model:           not tested", "Readiness: READY", "No model calls were made.")
	if c.agentRuns() != 0 {
		t.Error("setup or doctor started a task")
	}
	out, err = c.do("", append([]string{"run", "--description", "fix it", "--repo", c.repo}, gate()...)...)
	if err != nil {
		t.Errorf("run = %v\n%s", err, out)
	}
}

func TestPressingEnterSetsUpARestrictedWorkingClaude(t *testing.T) {
	c := newComputer(t, "claude-agent-acp")
	p := c.mustSetup()
	if len(p.Providers) != 1 || p.Providers[0].Name != domain.ProviderClaude || !p.Providers[0].Enabled {
		t.Fatalf("profile = %+v", p)
	}
	if a := p.Providers[0].ACP; a.PermissionPolicy != "allow_edits" || a.Mode != "default" {
		t.Fatalf("policy %q, mode %q", a.PermissionPolicy, a.Mode)
	}
	c.serve()
	if out, err := c.do("", "doctor"); err != nil {
		t.Errorf("doctor = %v\n%s", err, out)
	}
	out, err := c.do("", append([]string{"run", "--provider", "claude", "--description", "fix it", "--repo", c.repo}, gate()...)...)
	if err != nil {
		t.Errorf("run = %v\n%s", err, out)
	}
	if mode, _ := os.ReadFile(filepath.Join(c.bin, "selected-mode")); string(mode) != "default" {
		t.Errorf("the agent worked in mode %q", mode)
	}
	if c.has("command-allowed") || c.has("outside-allowed") {
		t.Error("a command or an edit outside the task was allowed")
	}
}

func TestSetupSavesNothingWithoutAUsableAgent(t *testing.T) {
	c := newComputer(t)
	out, err := c.setup()
	if err == nil || !strings.Contains(err.Error(), "no agent is enabled") {
		t.Fatalf("setup = %v", err)
	}
	contains(t, out, "npm install -g @openai/codex", "npm install -g @agentclientprotocol/claude-agent-acp")
	if _, err := os.Stat(c.profile); !os.IsNotExist(err) {
		t.Error("an unusable configuration was saved")
	}
}

func TestSetupDoesNotEnableASignedOutAgentByDefault(t *testing.T) {
	c := newComputer(t, "codex")
	c.mode("signed out")
	out, err := c.setup()
	if err == nil {
		t.Fatal("an agent that is not signed in was enabled")
	}
	contains(t, out, "NOT SIGNED IN", "could not run a task yet")
}

func TestSetupKeepsAnExistingConfiguration(t *testing.T) {
	c := newComputer(t, "codex", "claude-agent-acp")
	p := c.mustSetup("none", "claude")
	index := slices.IndexFunc(p.Providers, func(v config.ProviderProfile) bool { return v.Name == domain.ProviderClaude })
	if index < 0 {
		t.Fatalf("explicit choice was ignored: %+v", p.Providers)
	}
	p.Providers[index].ACP.PermissionPolicy = "deny"
	p.Providers[index].ACP.Instructions = "Keep it short."
	p.Providers[index].ACP.EventTimeout = "3s"
	if err := config.SaveProfile(c.profile, p); err != nil {
		t.Fatal(err)
	}
	want, _ := os.ReadFile(c.profile)
	for _, answers := range [][]string{nil, {"none", "claude"}} { // Untouched, and chosen again.
		c.mustSetup(answers...)
		if got, _ := os.ReadFile(c.profile); string(got) != string(want) {
			t.Fatalf("answers %q changed\n%s\nto\n%s", answers, want, got)
		}
	}
	// The program disappears: setup may not keep an agent that stops the server.
	p.Providers[index].Executable = filepath.Join(c.bin, "gone")
	p.Providers[index].ACP.Executable = p.Providers[index].Executable
	if err := config.SaveProfile(c.profile, p); err != nil {
		t.Fatal(err)
	}
	broken, _ := os.ReadFile(c.profile)
	if out, err := c.setup("none", "skip"); err == nil {
		t.Errorf("setup kept a missing program\n%s", out)
	}
	if got, _ := os.ReadFile(c.profile); string(got) != string(broken) {
		t.Error("a refused setup changed the file")
	}
}

func TestSetupReadsAnOlderConfiguration(t *testing.T) {
	c := newComputer(t, "codex", "claude-agent-acp", "mytool")
	quote := func(text string) string { data, _ := json.Marshal(text); return string(data) }
	claude, args, err := claudeBridge("claude-agent-acp")
	if err != nil {
		t.Fatal(err)
	}
	if args == nil {
		args = []string{}
	}
	list, _ := json.Marshal(args)
	// As the earlier wizard wrote it: no test command, mode or permission policy.
	writeFile(t, c.profile, fmt.Sprintf(`{"version":1,"workspace":%s,"address":%q,"database":%s,"providers":[
		{"name":"claude","enabled":true,"executable":%s,"acp":{"name":"claude","executable":%s,"args":%s,"environment":{"CLAUDE_AGENT_ACP_PROTOCOL":"v1"},"startup_timeout":"60s","model":"haiku"}}]}`,
		quote(c.repo), c.address, quote(filepath.Join(filepath.Dir(c.profile), "old.db")), quote(claude), quote(claude), list))
	old, err := config.ReadProfile(c.profile)
	if err != nil {
		t.Fatal(err)
	}
	enter := strings.Repeat("\n", 30)
	if out, err := c.do(enter, "setup"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if p, err := config.ReadProfile(c.profile); err != nil || fmt.Sprintf("%+v", *p.Providers[0].ACP) != fmt.Sprintf("%+v", *old.Providers[0].ACP) || p.TestCommand != nil {
		t.Fatalf("pressing Enter changed it: %+v, %v", p, err)
	}
	// Chosen again, Enter still grants nothing new; the user has to say so.
	out, err := c.do("\n\n\n\nclaude\n"+enter, "setup")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	contains(t, out, "It is set to deny now", "Mode set to default")
	if p, _ := config.ReadProfile(c.profile); p.Providers[0].ACP.PermissionPolicy != "deny" || p.Providers[0].ACP.Model != "haiku" {
		t.Fatalf("%+v", p.Providers[0].ACP)
	}
	if out, err := c.do("\n\n\n\nclaude\n\n\nnone\nallow_edits\n"+enter, "setup"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if p, _ := config.ReadProfile(c.profile); p.Providers[0].ACP.PermissionPolicy != "allow_edits" || p.Providers[0].ACP.Model != "" {
		t.Fatalf("explicit choices were ignored: %+v", p.Providers[0].ACP)
	}
}

func TestInterruptedSetupChangesNothing(t *testing.T) {
	c := newComputer(t, "codex")
	for _, saved := range []bool{false, true} {
		if saved {
			c.mustSetup()
		}
		before, _ := os.ReadFile(c.profile)
		for answers := 0; ; answers++ {
			// Another address, so that a write would be noticed.
			_, err := c.do(strings.Join(append([]string{"", "127.0.0.1:1"}, make([]string, 30)...)[:answers], "\n")+"\n", "setup")
			if err == nil {
				if answers < 5 {
					t.Fatalf("saved after %d answers", answers)
				}
				break
			}
			if !strings.Contains(err.Error(), "nothing was saved") {
				t.Fatalf("%d answers: %v", answers, err)
			}
			if after, _ := os.ReadFile(c.profile); string(after) != string(before) {
				t.Fatalf("%d answers changed the file", answers)
			}
		}
		if files, _ := filepath.Glob(filepath.Join(filepath.Dir(c.profile), ".setup-*")); len(files) != 0 {
			t.Errorf("left %v", files)
		}
	}
	writeFile(t, c.profile, "{broken")
	if _, err := c.do("", "doctor"); err == nil || !strings.Contains(err.Error(), c.profile) || !strings.Contains(err.Error(), "--config") {
		t.Errorf("broken file: %v", err)
	}
	if _, err := c.setup(); err == nil {
		t.Error("setup replaced a file that it cannot read")
	}
	if data, _ := os.ReadFile(c.profile); string(data) != "{broken" {
		t.Error("the unreadable file was changed")
	}
}

func TestDoctorSaysWhatToFix(t *testing.T) {
	c := newComputer(t, "codex")
	p := c.mustSetup()
	c.mode("signed out")
	c.serve()
	out, err := c.do("", "doctor")
	if err == nil {
		t.Error("doctor passed although the agent is not signed in")
	}
	contains(t, out, "Authentication:       NOT SIGNED IN", "Fix: Run the configured Codex CLI's login command", "Readiness: NOT READY", "No model calls were made.")
	c.mode("")
	out, err = c.do("", "doctor", "--", "codexx", "./...")
	if err == nil {
		t.Error("doctor passed a test command that cannot start")
	}
	contains(t, out, "Verification command: FAILED", "was not found on PATH", "NOT READY")
	if c.agentRuns() != 0 {
		t.Error("doctor started a task")
	}

	// The server cannot start without the program, so doctor checks by itself.
	other := newComputer(t)
	p.Address, p.Workspace, p.Database = other.address, other.repo, filepath.Join(t.TempDir(), "s.db")
	p.Providers[0].Executable = filepath.Join(other.bin, "codex")
	if err := config.SaveProfile(other.profile, p); err != nil {
		t.Fatal(err)
	}
	out, err = other.do("", "doctor")
	if err == nil {
		t.Error("doctor passed without the agent's program")
	}
	contains(t, out, "Binary:               NOT FOUND", "Fix: Install the provider", "NOT READY")
}

func TestDoctorWithoutAProject(t *testing.T) {
	c := newComputer(t, "codex")
	env := map[string]string{config.EnvHTTPAddress: c.address, config.EnvDatabasePath: filepath.Join(t.TempDir(), "s.db"), "ORCHESTRATOR_SERVER_URL": "http://" + c.address}
	runner := Runner{Err: io.Discard, LookupEnv: func(key string) (string, bool) { v, ok := env[key]; return v, ok }}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	server := runner
	server.Out = io.Discard
	go func() { done <- server.Run(ctx, []string{"serve"}) }()
	defer func() { cancel(); <-done }()
	var out strings.Builder
	runner.Out = &out
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if connection, err := net.Dial("tcp", c.address); err == nil {
			connection.Close()
			break
		}
	}
	if err := runner.Run(context.Background(), []string{"doctor"}); err == nil {
		t.Error("doctor passed without a workspace")
	}
	contains(t, out.String(), "Configuration:        NOT SET", "agent-orchestrator setup", "NOT READY")
}

func TestATypoInTheTestCommandStartsNoAgent(t *testing.T) {
	c := newComputer(t, "codex", "go")
	c.mustSetup()
	c.serve()
	for _, command := range [][]string{{"run"}, {"objective", "start"}} {
		out, err := c.do("", append(command, "--description", "x", "--repo", c.repo, "--", "gotest", "./...")...)
		if err == nil {
			t.Fatalf("%v accepted gotest\n%s", command, out)
		}
		contains(t, err.Error(), "gotest ./...", "Did you mean:", "go test ./... ?", "was not started", "No model tokens were used")
	}
	plan := filepath.Join(t.TempDir(), "plan.json")
	writeFile(t, plan, `{"tasks":[{"id":"a","objective":"a","verify":["gotest","./..."]}]}`)
	if _, err := c.do("", "objective", "start", "--description", "x", "--repo", c.repo, "--plan", plan, "--", "go", "test"); err == nil || !strings.Contains(err.Error(), "task a") {
		t.Errorf("a task's own command was not checked: %v", err)
	}
	if c.agentRuns() != 0 {
		t.Error("an agent was started")
	}
	if folder, err := config.WorktreeRoot(); err != nil {
		t.Error(err)
	} else if _, err := os.Stat(folder); !errors.Is(err, os.ErrNotExist) {
		t.Error("a worktree was created")
	}
}

func TestCheckTestCommand(t *testing.T) {
	c := newComputer(t, "go", "mytool")
	tracked := "check.sh"
	if runtime.GOOS == "windows" {
		tracked = "check.bat"
	}
	for _, name := range []string{tracked, "new-" + tracked} {
		if err := os.WriteFile(filepath.Join(c.repo, name), []byte("exit 0\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	for _, args := range [][]string{{"add", tracked}, {"-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "check"}} {
		if _, err := git(ctx, c.repo, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, test := range []struct {
		command []string
		want    string
	}{
		{[]string{"go", "test", "./..."}, ""},
		{[]string{"go", "-C", "sub", "test"}, ""},
		{[]string{"go", "telemetry"}, ""}, // Not known here, and close to nothing known.
		{[]string{"mytool", "tset"}, ""},
		{[]string{"./" + tracked}, ""},
		{[]string{filepath.Join(c.bin, "mytool")}, ""},
		{[]string{"gotest", "-run", "X"}, "go test -run X ?"},
		{[]string{"go-test"}, "go test ?"},
		{[]string{"go", "tset", "./..."}, "go test ./... ?"},
		{[]string{"go"}, "go test ./... ?"},
		{[]string{"go test ./..."}, "go test ./... ?"},
		{[]string{"CI=1", "go", "test"}, "Variables"},
		{[]string{"missing-tool"}, "not found on PATH"},
		{[]string{"./missing.sh"}, "not a program in the repository"},
		{[]string{"./new-" + tracked}, "not in the last commit"},
		{[]string{" "}, "empty"},
	} {
		err := checkTestCommand(ctx, c.repo, "HEAD", test.command)
		if test.want == "" && err != nil || test.want != "" && (err == nil || !strings.Contains(err.Error(), test.want)) {
			t.Errorf("%q = %v, want %q", test.command, err, test.want)
		}
	}
	if c.has("calls") {
		t.Error("a command was run to check it")
	}
}

func TestSavedTestCommandIsOnlyForItsRepository(t *testing.T) {
	c := newComputer(t, "codex", "mytool")
	if p := c.mustSetup("gotset", "mytool --all"); strings.Join(p.TestCommand, "|") != "mytool|--all" {
		t.Fatalf("test command = %q", p.TestCommand)
	}
	// It stays while its program is missing, but does not follow to another folder.
	tool := filepath.Join(c.bin, "mytool")
	if runtime.GOOS == "windows" {
		tool += ".exe"
	}
	if err := os.Rename(tool, tool+".away"); err != nil {
		t.Fatal(err)
	}
	if p := c.mustSetup(); len(p.TestCommand) != 2 {
		t.Errorf("the saved command was dropped: %q", p.TestCommand)
	}
	if err := os.Rename(tool+".away", tool); err != nil {
		t.Fatal(err)
	}
	original, elsewhere := c.repo, t.TempDir()
	c.repo = elsewhere
	if p := c.mustSetup(); p.TestCommand != nil {
		t.Errorf("another workspace got %q", p.TestCommand)
	}
	c.repo = original
	c.mustSetup("mytool --all")
	project, err := config.ReadProfile(c.profile)
	if err != nil {
		t.Fatal(err)
	}
	r := Runner{project: &project}
	if got := r.projectTest(c.repo); len(got) != 2 {
		t.Errorf("in its repository: %q", got)
	}
	if got := r.projectTest(t.TempDir()); got != nil {
		t.Errorf("elsewhere: %q", got)
	}
}

func TestAgentFailuresExplainThemselves(t *testing.T) {
	c := newComputer(t, "codex")
	c.mustSetup()
	c.serve()
	const key, urlPassword = "sk-proj-A1b2C3d4E5f6G7h8I9j0K1l2M3n4", "hunter2secret"
	for mode, want := range map[string]string{
		"stderr:ERROR: unexpected status 401 Unauthorized: key " + key:                                          "Authentication failed (401 Unauthorized)",
		"stderr:ERROR: status 403 Forbidden at https://bob:" + urlPassword + "@proxy/x password=" + urlPassword: "Access refused (403 Forbidden)",
		"stderr:ERROR: last status: 429 Too Many Requests":                                                      "Rate or usage limit reached (429)",
		"stderr:ERROR: unexpected status 503 Service Unavailable":                                               "provider is unavailable",
		"crash":     "stopped unexpectedly",
		"malformed": "could not be read",
	} {
		c.mode(mode)
		out, err := c.do("", append([]string{"run", "--description", "fix it", "--repo", c.repo}, gate()...)...)
		if err == nil {
			t.Fatalf("%s: run passed", mode)
		}
		contains(t, err.Error(), want, "Suggested action:")
		if strings.Contains(out+err.Error(), key) || strings.Contains(out+err.Error(), urlPassword) || strings.Contains(out+err.Error(), "private note") {
			t.Errorf("%s: private output was shown:\n%s\n%v", mode, out, err)
		}
	}

	c.mode("stderr:ERROR: unexpected status 401 Unauthorized: key " + key)
	out, err := c.do("", append([]string{"objective", "start", "--description", "fix it", "--agents", "codex", "--repo", c.repo}, gate()...)...)
	if err == nil {
		t.Fatal("objective passed")
	}
	contains(t, out, "Provider: codex, session ses_", "Cause: Authentication failed (401 Unauthorized)", "agent-orchestrator doctor")
	shown, _ := c.do("", "objective", "show", objectiveID.FindString(out))
	contains(t, shown, "Provider: codex, session ses_", "Cause: Authentication failed (401 Unauthorized)")
	if strings.Contains(out+err.Error()+shown, key) {
		t.Error("the key was shown")
	}
}
