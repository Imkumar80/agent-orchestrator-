package app

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Imkumar80/agent-orchestrator-/internal/cli/client"
	"github.com/Imkumar80/agent-orchestrator-/internal/config"
	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
)

// TestMain lets this binary also be the Codex CLI, whose arguments start with
// "exec", and the child process that a fake agent starts.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "exec":
			fakeCodex()
			os.Exit(0)
		case "child":
			_, _ = io.Copy(io.Discard, reportProcess("child "+os.Args[2]))
			os.Exit(0)
		}
	}
	os.Exit(m.Run())
}

func fakeCodex() {
	prompt, _ := io.ReadAll(os.Stdin)
	fmt.Printf(`{"type":"thread.started","thread_id":"thread-%d"}`+"\n"+`{"type":"turn.started"}`+"\n", os.Getpid())
	if strings.Contains(string(prompt), "leaks keys") {
		leakKeys(func(text string) {
			fmt.Printf(`{"type":"item.completed","item":{"type":"agent_message","text":%s}}`+"\n", jsonText(text))
		})
		fmt.Printf(`{"type":"turn.failed","error":{"message":%s}}`+"\n", jsonText("refused: "+hiddenKey))
		os.Exit(1)
	}
	if name := workName.FindString(string(prompt)); name != "" {
		work(name, func(text string) {
			fmt.Printf(`{"type":"item.completed","item":{"type":"agent_message","text":%q}}`+"\n", text)
		})
	}
	fmt.Println(`{"type":"turn.completed","usage":{"input_tokens":1,"output_tokens":1}}`)
}

// workName is in the prompt of a fake agent that must work until it is told to end.
var workName = regexp.MustCompile(`work-\w+`)

// work starts a child process and then talks until the test creates the file
// "finish" or "crash" in the task's directory.
func work(name string, say func(string)) {
	test := reportProcess("agent " + name)
	go func() { // Do not outlive the test, whatever the server does.
		_, _ = io.Copy(io.Discard, test)
		os.Exit(5)
	}()
	if err := exec.Command(os.Args[0], "child", name).Start(); err != nil {
		panic(err)
	}
	for ; ; time.Sleep(10 * time.Millisecond) {
		say(name + " works")
		if _, err := os.Stat("crash"); err == nil {
			os.Exit(3)
		}
		if _, err := os.Stat("finish"); err == nil {
			say(name + " finished")
			return
		}
	}
}

// reportProcess connects to the test. The system closes the connection when the
// process ends, however it ends.
func reportProcess(name string) net.Conn {
	address, err := os.ReadFile("address")
	if err != nil {
		panic(err)
	}
	connection, err := net.Dial("tcp", string(address))
	if err != nil {
		panic(err)
	}
	fmt.Fprintln(connection, name)
	return connection
}

// worker is a fake agent with a child process, and what the test saw of it.
type worker struct {
	name    string
	session domain.SessionID
	dir     string
	ended   chan struct{} // Closed at the end of its event stream.
	mu      sync.Mutex
	events  []client.Event
}

func (w *worker) seen() []client.Event {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]client.Event(nil), w.events...)
}

func (w *worker) tell(t *testing.T, file string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(w.dir, file), nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

type workers struct {
	*testServer
	list []*worker
	mu   sync.Mutex
	gone map[string]chan struct{} // By process name; closed when the process ends.
}

// startWorkers returns once every agent and child runs and every event stream
// is connected.
func startWorkers(t *testing.T, providers ...domain.AgentProvider) *workers {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	private := t.TempDir()
	s := &workers{gone: map[string]chan struct{}{}, testServer: newTestServer(t, map[string]string{
		config.EnvEnabledProviders: "codex,opencode", config.EnvCodexExecutable: os.Args[0], "CODEX_HOME": private,
		"LocalAppData": private, "XDG_CACHE_HOME": private, "HOME": private,
	}, 0)}
	go func() {
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer connection.Close()
				in := bufio.NewReader(connection)
				name, _ := in.ReadString('\n')
				gone := make(chan struct{})
				s.mu.Lock()
				s.gone[strings.TrimSpace(name)] = gone
				s.mu.Unlock()
				_, _ = io.Copy(io.Discard, in)
				close(gone)
			}()
		}
	}()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	for i, provider := range providers {
		w := &worker{name: fmt.Sprintf("work-%c", 'a'+i), ended: make(chan struct{})}
		w.dir = filepath.Join(s.workspace, w.name)
		if err := os.Mkdir(w.dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(w.dir, "address"), []byte(listener.Addr().String()), 0o600); err != nil {
			t.Fatal(err)
		}
		task := s.task(w.name, w.name)
		task.Provider, task.WorkingDirectory = provider, w.dir
		response, err := s.CreateTask(ctx, task)
		if err != nil {
			t.Fatal(err)
		}
		w.session = response.Session.ID
		s.list = append(s.list, w)
		go func() {
			defer close(w.ended)
			_ = s.StreamEvents(ctx, w.session, func(event client.Event) error {
				w.mu.Lock()
				defer w.mu.Unlock()
				w.events = append(w.events, event)
				return nil
			})
		}()
	}
	eventually(t, 30*time.Second, "all agents, children and event streams", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, w := range s.list {
			if len(w.seen()) == 0 {
				return false
			}
		}
		return len(s.gone) == 2*len(s.list)
	})
	return s
}

func (s *workers) processesEnd(t *testing.T, w *worker) {
	t.Helper()
	for _, name := range []string{"agent " + w.name, "child " + w.name} {
		s.mu.Lock()
		gone := s.gone[name]
		s.mu.Unlock()
		select {
		case <-gone:
		case <-time.After(20 * time.Second):
			t.Errorf("%s still runs", name)
		}
	}
}

func TestOneAgentsEndLeavesTheOthersWorking(t *testing.T) {
	t.Parallel()
	const codex, acp = domain.ProviderCodex, domain.ProviderOpenCode
	for _, test := range []struct {
		name      string
		providers []domain.AgentProvider // The first one is cancelled or crashes.
		want      domain.SessionStatus
	}{
		{"codex cancelled", []domain.AgentProvider{codex, codex, acp}, domain.SessionInterrupted},
		{"acp cancelled", []domain.AgentProvider{acp, codex, acp}, domain.SessionInterrupted},
		{"codex crashes", []domain.AgentProvider{codex, codex, acp}, domain.SessionFailed},
		{"acp crashes", []domain.AgentProvider{acp, codex, acp}, domain.SessionFailed},
	} {
		t.Run(test.name, func(t *testing.T) {
			s := startWorkers(t, test.providers...)
			victim, others := s.list[0], s.list[1:]
			if test.want == domain.SessionInterrupted {
				if _, err := s.CancelSession(context.Background(), victim.session); err != nil {
					t.Fatal(err)
				}
			} else {
				victim.tell(t, "crash")
			}
			if got := s.ended(t, victim.session); got.Status != test.want {
				t.Errorf("the first agent ended as %s, want %s (%+v)", got.Status, test.want, got.Error)
			}
			s.processesEnd(t, victim)

			// The others cannot end before they are told to, so new output after
			// this point shows that they still work.
			for _, w := range others {
				before := len(w.seen())
				eventually(t, 15*time.Second, "more output from "+w.name, func() bool { return len(w.seen()) > before })
				if session, err := s.GetSession(context.Background(), w.session); err != nil || session.Status != domain.SessionRunning {
					t.Errorf("%s is %s, %v", w.name, session.Status, err)
				}
			}
			for _, w := range others {
				w.tell(t, "finish")
			}
			for _, w := range others {
				if got := s.ended(t, w.session); got.Status != domain.SessionCompleted {
					t.Errorf("%s ended as %s (%+v)", w.name, got.Status, got.Error)
				}
				s.processesEnd(t, w)
			}
			for _, w := range s.list {
				select {
				case <-w.ended:
				case <-time.After(15 * time.Second):
					t.Fatalf("the event stream of %s did not end", w.name)
				}
				finished := false
				for _, event := range w.seen() {
					text := string(event.Payload)
					finished = finished || strings.Contains(text, w.name+" finished")
					if name := workName.FindString(text); event.SessionID != w.session || name != "" && name != w.name {
						t.Errorf("the stream of %s has an event of session %s: %s", w.name, event.SessionID, text)
					}
				}
				if finished != (w != victim) {
					t.Errorf("%s: last output seen = %t", w.name, finished)
				}
			}
			if _, err := s.Health(context.Background()); err != nil {
				t.Errorf("the server is not healthy: %v", err)
			}
		})
	}
}

func TestServerCrashStopsSeveralAgents(t *testing.T) {
	t.Parallel()
	s := startWorkers(t, domain.ProviderCodex, domain.ProviderOpenCode, domain.ProviderCodex)
	s.kill()
	for _, w := range s.list {
		s.processesEnd(t, w)
	}
	s.start(t)
	for _, w := range s.list {
		if got := s.ended(t, w.session); got.Status != domain.SessionInterrupted && got.Status != domain.SessionFailed {
			t.Errorf("%s is stored as %s", w.name, got.Status)
		}
	}
	for _, provider := range []domain.AgentProvider{domain.ProviderCodex, domain.ProviderOpenCode} {
		task := s.task("after-"+string(provider), "ok")
		task.Provider = provider
		response, err := s.CreateTask(context.Background(), task)
		if err != nil {
			t.Fatal(err)
		}
		if got := s.ended(t, response.Session.ID); got.Status != domain.SessionCompleted {
			t.Errorf("a %s task after the restart ended as %s (%+v)", provider, got.Status, got.Error)
		}
	}
}
