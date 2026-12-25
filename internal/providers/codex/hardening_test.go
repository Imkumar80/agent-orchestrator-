package codex

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
	"github.com/Imkumar80/agent-orchestrator-/internal/ports"
)

// scriptedRuntime replays output of a process that exits at once. The output
// arrives after the exit, as it can when a run is very short.
type scriptedRuntime struct{ output string }

type scriptedProcess struct {
	stdout io.ReadCloser
	exit   chan processExitResult
}

func (r scriptedRuntime) Start(processSpec) (runningProcess, error) {
	reader, writer := io.Pipe()
	p := &scriptedProcess{stdout: reader, exit: make(chan processExitResult, 1)}
	p.exit <- processExitResult{Succeeded: true, HasExitCode: true}
	close(p.exit)
	go func() {
		time.Sleep(50 * time.Millisecond)
		_, _ = io.WriteString(writer, r.output)
		_ = writer.Close()
	}()
	return p, nil
}

func (p *scriptedProcess) Stdout() io.ReadCloser              { return p.stdout }
func (p *scriptedProcess) Stderr() io.ReadCloser              { return io.NopCloser(strings.NewReader("")) }
func (p *scriptedProcess) RootExit() <-chan processExitResult { return p.exit }
func (p *scriptedProcess) TerminateTree() error               { return nil }
func (p *scriptedProcess) Close() error                       { return nil }
func (p *scriptedProcess) WaitForTreeCleanup(context.Context) processCleanupResult {
	return processCleanupResult{Confirmed: true, Authoritative: true}
}

func scripted(t *testing.T, config Config, lines ...string) error {
	t.Helper()
	config.ExecutablePath = os.Args[0] // Never run: the runtime is scripted.
	provider, err := NewProvider(config)
	if err != nil {
		t.Fatal(err)
	}
	provider.runtime = scriptedRuntime{output: `{"type":"thread.started","thread_id":"thread"}` + "\n" + strings.Join(lines, "\n") + "\n"}
	ref, err := provider.Start(context.Background(), ports.StartRequest{SessionID: "scripted", Task: taskFor(t, "scripted")})
	if err != nil {
		t.Fatalf("a run that started was reported as not started: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return provider.Wait(ctx, ref)
}

func TestExitStatusZeroDoesNotHideAFailedTurn(t *testing.T) {
	const started, completed = `{"type":"turn.started"}`, `{"type":"turn.completed","usage":{"input_tokens":1,"output_tokens":1}}`
	for _, test := range []struct {
		name, reason string
		lines        []string
	}{
		{"completed", "", []string{started, completed}},
		{"error, then completed", "", []string{started, `{"type":"error","message":"Reconnecting"}`, completed}},
		{"no turn events", "", nil},
		{"failed", "quota exceeded", []string{started, `{"type":"turn.failed","error":{"message":"quota exceeded"}}`}},
		{"unfinished", "without completing its turn", []string{started}},
		{"second turn failed", "later", []string{started, completed, started, `{"type":"turn.failed","error":{"message":"later"}}`}},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := scripted(t, Config{}, test.lines...)
			if test.reason == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			var reason ports.ProviderFailureReason
			if !errors.As(err, &reason) || !strings.Contains(reason.ProviderFailureReason(), test.reason) {
				t.Fatalf("Wait = %v, want reason %q", err, test.reason)
			}
		})
	}
}

func TestOutputLineLimit(t *testing.T) {
	const limit = 2 << 20
	line := func(size int) string {
		head, tail := `{"type":"x","text":"`, `"}`
		return head + strings.Repeat("a", size-len(head)-len(tail)) + tail
	}
	for size, ok := range map[int]bool{1200000: true, limit - 1: true, limit: true, limit + 1: false, 2 * limit: false} {
		err := scripted(t, Config{MaxOutputLine: limit}, line(size))
		if ok != (err == nil) {
			t.Errorf("line of %d bytes with a limit of %d: %v", size, limit, err)
		}
		var reason ports.ProviderFailureReason
		if !ok && (!errors.As(err, &reason) || !strings.Contains(reason.ProviderFailureReason(), "longer than")) {
			t.Errorf("line of %d bytes: the reason is not given: %v", size, err)
		}
	}
}

func TestEndedRunsAreBounded(t *testing.T) {
	t.Setenv("CODEX_FAKE_MODE", "success")
	provider := newFakeProvider(t, Config{ExecutablePath: os.Args[0]})
	provider.runtime = scriptedRuntime{output: `{"type":"thread.started","thread_id":"thread"}` + "\n"}
	for i := range keptOutcomes + 8 {
		id := fmt.Sprintf("ended-%d", i)
		ref, err := provider.Start(context.Background(), ports.StartRequest{SessionID: domain.SessionID(id), Task: taskFor(t, id)})
		if err != nil {
			t.Fatal(err)
		}
		if err := provider.Wait(context.Background(), ref); err != nil {
			t.Fatal(err)
		}
		provider.Release(ref)
	}
	provider.mu.Lock()
	defer provider.mu.Unlock()
	if len(provider.runs) > keptOutcomes {
		t.Errorf("%d ended runs are retained", len(provider.runs))
	}
}
