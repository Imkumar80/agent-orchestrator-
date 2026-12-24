package process

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// These tests launch the Go test binary itself, never an installed agent.
func TestSupervisorHelper(t *testing.T) {
	mode := os.Getenv("ORCH_SUPERVISOR_HELPER")
	if mode == "" {
		return
	}
	if mode == "failure" {
		os.Exit(7)
	}
	if mode == "retained-pipe-child" {
		fmt.Fprint(os.Stdout, "child output")
		fmt.Fprint(os.Stderr, "child diagnostic")
		if err := os.WriteFile(os.Getenv("ORCH_SUPERVISOR_READY"), []byte("ready"), 0600); err != nil {
			os.Exit(9)
		}
		for {
			time.Sleep(time.Hour)
		}
	}
	if mode == "retained-pipe-root" {
		child := exec.Command(os.Args[0], "-test.run=^TestSupervisorHelper$")
		child.Env = append(os.Environ(), "ORCH_SUPERVISOR_HELPER=retained-pipe-child")
		child.Stdout, child.Stderr = os.Stdout, os.Stderr
		if err := child.Start(); err != nil {
			os.Exit(9)
		}
		// A bounded readiness handshake, not an elapsed-time assumption.
		deadline := time.NewTimer(5 * time.Second)
		poll := time.NewTicker(time.Millisecond)
		defer deadline.Stop()
		defer poll.Stop()
		for {
			select {
			case <-deadline.C:
				os.Exit(10)
			case <-poll.C:
				if _, err := os.Stat(os.Getenv("ORCH_SUPERVISOR_READY")); err == nil {
					os.Exit(0)
				}
			}
		}
	}
	if mode == "wait" {
		fmt.Fprintln(os.Stdout, "ready")
		_, _ = io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	}
	input, err := io.ReadAll(os.Stdin)
	if err != nil {
		os.Exit(8)
	}
	fmt.Fprint(os.Stdout, string(input))
	fmt.Fprint(os.Stderr, "diagnostic")
	os.Exit(0)
}

func helperSpec(t *testing.T, mode string) Spec {
	t.Helper()
	return Spec{Context: context.Background(), Executable: os.Args[0], Args: []string{"-test.run=^TestSupervisorHelper$"}, Directory: t.TempDir(), Environment: append(os.Environ(), "ORCH_SUPERVISOR_HELPER="+mode)}
}

func testContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func finishProcess(t *testing.T, p *Process) Outcome {
	t.Helper()
	out, err := p.Wait(testContext(t))
	if err != nil {
		t.Fatal(err)
	}
	cleanup := p.WaitCleanup(testContext(t))
	if cleanup.Err != nil {
		t.Fatalf("cleanup=%+v", cleanup)
	}
	if !cleanup.Confirmed {
		t.Fatalf("cleanup unconfirmed: %+v", cleanup)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestSupervisorInteractiveStdinAndConcurrentStreams(t *testing.T) {
	spec := helperSpec(t, "echo")
	spec.InteractiveStdin = true
	p, err := (Supervisor{}).Start(spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	results := make(chan ReaderResult, 2)
	var output, diagnostic []byte
	go func() {
		var err error
		output, err = io.ReadAll(p.Stdout())
		results <- ReaderResult{Stream: "stdout", Err: err}
	}()
	go func() {
		var err error
		diagnostic, err = io.ReadAll(p.Stderr())
		results <- ReaderResult{Stream: "stderr", Err: err}
	}()
	if _, err := io.WriteString(p.Stdin(), "literal Ω ; $(not-a-shell)"); err != nil {
		t.Fatal(err)
	}
	if err := p.CloseStdin(); err != nil {
		t.Fatal(err)
	}
	if err := p.CloseStdin(); err != nil {
		t.Fatal(err)
	}
	out, err := p.Wait(testContext(t))
	if err != nil || !out.Succeeded {
		t.Fatalf("out=%+v err=%v", out, err)
	}
	if drain := p.Drain(testContext(t), results); drain.Err != nil || drain.ReaderErrors != nil || drain.OutputTruncated {
		t.Fatalf("drain=%+v", drain)
	}
	if string(output) != "literal Ω ; $(not-a-shell)" || string(diagnostic) != "diagnostic" {
		t.Fatalf("stdout=%q stderr=%q", output, diagnostic)
	}
	finishProcess(t, p)
}

func TestSupervisorFailureAndValidation(t *testing.T) {
	for _, mode := range []string{"missing", "directory", "cancelled", "ambiguous-stdin", "failure"} {
		t.Run(mode, func(t *testing.T) {
			spec := helperSpec(t, mode)
			switch mode {
			case "missing":
				spec.Executable = filepath.Join(t.TempDir(), "not-present")
			case "directory":
				spec.Directory = filepath.Join(t.TempDir(), "not-present")
			case "cancelled":
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				spec.Context = ctx
			case "ambiguous-stdin":
				spec.Stdin = strings.NewReader("input")
				spec.InteractiveStdin = true
			}
			p, err := (Supervisor{}).Start(spec)
			if mode != "failure" {
				if err == nil || p != nil {
					t.Fatalf("Start=%v,%v", p, err)
				}
				if mode == "cancelled" && !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			out := finishProcess(t, p)
			if out.Succeeded || !out.HasExitCode || out.ExitCode != 7 || out.Err == nil {
				t.Fatalf("out=%+v", out)
			}
		})
	}
}

func TestSupervisorConcurrentWaitTerminateAndClose(t *testing.T) {
	spec := helperSpec(t, "wait")
	spec.InteractiveStdin = true
	p, err := (Supervisor{}).Start(spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	if line, err := bufio.NewReader(p.Stdout()).ReadString('\n'); err != nil || line != "ready\n" {
		t.Fatalf("ready=%q,%v", line, err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if out, err := p.Wait(testContext(t)); err != nil || out.Succeeded {
				t.Errorf("Wait=%+v,%v", out, err)
			}
		}()
	}
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := p.Terminate(); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	cleanup := p.WaitCleanup(testContext(t))
	if !cleanup.Confirmed || cleanup.Err != nil {
		t.Fatalf("cleanup=%+v", cleanup)
	}
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := p.Close(); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
}

func TestSupervisorSuccessIsIndependentOfLateTermination(t *testing.T) {
	p, err := (Supervisor{}).Start(helperSpec(t, "echo"))
	if err != nil {
		t.Fatal(err)
	}
	out := finishProcess(t, p)
	if !out.Succeeded {
		t.Fatalf("root=%+v", out)
	}
	if err := p.Terminate(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		again, err := p.Wait(testContext(t))
		if err != nil || !again.Succeeded || again.ExitCode != out.ExitCode {
			t.Fatalf("again=%+v,%v", again, err)
		}
	}
}

func TestDrainIsBoundedAndPreservesReaderFailures(t *testing.T) {
	readers := make(chan ReaderResult, 2)
	want := errors.New("reader failure")
	readers <- ReaderResult{Err: want}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	closed := false
	truncated := false
	out := Drain(ctx, readers, func() error { closed = true; readers <- ReaderResult{}; return nil }, func() { truncated = true }, time.Second)
	if !out.OutputTruncated || !closed || !truncated || !errors.Is(out.Err, context.Canceled) || !errors.Is(out.ReaderErrors, want) {
		t.Fatalf("drain=%+v closed=%v truncated=%v", out, closed, truncated)
	}
	stuck := make(chan ReaderResult)
	out = Drain(ctx, stuck, func() error { return nil }, nil, time.Nanosecond)
	if !out.OutputTruncated || out.Err == nil {
		t.Fatalf("stuck drain=%+v", out)
	}
}

func TestSupervisorCallerCancellationAndEarlyClose(t *testing.T) {
	spec := helperSpec(t, "wait")
	spec.InteractiveStdin = true
	p, err := (Supervisor{}).Start(spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	if _, err := bufio.NewReader(p.Stdout()).ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := p.Wait(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if out := p.WaitCleanup(ctx); out.Confirmed || !errors.Is(out.Err, context.Canceled) {
		t.Fatalf("cleanup=%+v", out)
	}
	result := make(chan Outcome, 1)
	go func() {
		out, err := p.Wait(context.Background())
		if err != nil {
			t.Error(err)
		}
		result <- out
	}()
	// Close races the root waiter without closing its native process handle.
	if err := p.Close(); err != nil && !errors.Is(err, ErrTreeCleanupUnconfirmed) {
		t.Fatal(err)
	}
	select {
	case out := <-result:
		if out.Succeeded {
			t.Fatalf("early close root=%+v", out)
		}
	case <-testContext(t).Done():
		t.Fatal("root waiter blocked after Close")
	}
}

type uncertainProcess struct {
	root     chan processExitResult
	failure  error
	closeMu  sync.Mutex
	closeErr error
}

func (p *uncertainProcess) Stdout() io.ReadCloser              { return io.NopCloser(strings.NewReader("")) }
func (p *uncertainProcess) Stderr() io.ReadCloser              { return io.NopCloser(strings.NewReader("")) }
func (p *uncertainProcess) RootExit() <-chan processExitResult { return p.root }
func (p *uncertainProcess) TerminateTree() error               { return nil }
func (p *uncertainProcess) WaitForTreeCleanup(ctx context.Context) processCleanupResult {
	if p.failure == nil {
		<-ctx.Done()
		return processCleanupResult{Authoritative: true, Scope: "test", Err: errors.Join(ErrTreeCleanupUnconfirmed, ctx.Err())}
	}
	return processCleanupResult{Authoritative: true, Scope: "test", Err: p.failure}
}
func (p *uncertainProcess) Close() error {
	p.closeMu.Lock()
	defer p.closeMu.Unlock()
	return p.closeErr
}

func TestSupervisorRepeatedCloseObservesDeferredNativeCloseError(t *testing.T) {
	raw := &uncertainProcess{}
	p := &Process{raw: raw}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	want := errors.New("deferred root handle close failed")
	raw.closeMu.Lock()
	raw.closeErr = want
	raw.closeMu.Unlock()
	if err := p.Close(); !errors.Is(err, want) {
		t.Fatalf("deferred close error lost: %v", err)
	}
}

func TestSupervisorRootSuccessSurvivesCleanupFailureAndTimeout(t *testing.T) {
	for _, failure := range []error{errors.New("accounting unavailable"), nil} {
		raw := &uncertainProcess{root: make(chan processExitResult, 1), failure: failure}
		p := &Process{raw: raw, done: make(chan struct{}), cleanupDone: make(chan struct{}), timeout: time.Nanosecond}
		raw.root <- processExitResult{Succeeded: true, HasExitCode: true, ExitCode: 0}
		close(raw.root)
		go p.observe()
		out, err := p.Wait(testContext(t))
		if err != nil || !out.Succeeded || out.Err != nil {
			t.Fatalf("root=%+v err=%v", out, err)
		}
		cleanup := p.WaitCleanup(testContext(t))
		if cleanup.Confirmed || cleanup.Err == nil {
			t.Fatalf("cleanup=%+v", cleanup)
		}
		if failure != nil && !errors.Is(cleanup.Err, failure) {
			t.Fatal(cleanup.Err)
		}
		if failure == nil && !errors.Is(cleanup.Err, context.DeadlineExceeded) {
			t.Fatal(cleanup.Err)
		}
		again, err := p.Wait(testContext(t))
		if err != nil || !again.Succeeded {
			t.Fatalf("root changed=%+v err=%v", again, err)
		}
		if err := p.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSupervisorNaturalRootExitReconcilesInheritedPipes(t *testing.T) {
	spec := helperSpec(t, "retained-pipe-root")
	spec.Environment = append(spec.Environment, "ORCH_SUPERVISOR_READY="+filepath.Join(t.TempDir(), "ready"))
	p, err := (Supervisor{}).Start(spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	// Do not read either pipe or request termination before observing root exit.
	out, err := p.Wait(testContext(t))
	if err != nil || !out.Succeeded {
		t.Fatalf("root=%+v err=%v", out, err)
	}
	cleanup := p.WaitCleanup(testContext(t))
	if cleanup.Err != nil || !cleanup.Confirmed {
		t.Fatalf("cleanup=%+v", cleanup)
	}
	results := make(chan ReaderResult, 2)
	go func() { _, err := io.Copy(io.Discard, p.Stdout()); results <- ReaderResult{Err: err} }()
	go func() { _, err := io.Copy(io.Discard, p.Stderr()); results <- ReaderResult{Err: err} }()
	if drain := p.Drain(testContext(t), results); drain.Err != nil || drain.ReaderErrors != nil || drain.OutputTruncated {
		t.Fatalf("drain=%+v", drain)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
}
