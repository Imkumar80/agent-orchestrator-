package process

import (
	"context"
	"errors"
	"io"
	"runtime"
	"sync"
	"testing"
	"time"
)

type auditBlockingReader struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (r *auditBlockingReader) Read([]byte) (int, error) {
	r.once.Do(func() { close(r.entered) })
	<-r.release
	return 0, io.EOF
}

func TestAuditBlockingCallerStdinBoundary(t *testing.T) {
	reader := &auditBlockingReader{entered: make(chan struct{}), release: make(chan struct{})}
	var release sync.Once
	t.Cleanup(func() { release.Do(func() { close(reader.release) }) })
	spec := helperSpec(t, "failure")
	spec.Stdin = reader
	p, err := (Supervisor{}).Start(spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	select {
	case <-reader.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("source reader not entered")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	out, err := p.Wait(ctx)
	cancel()
	if runtime.GOOS == "windows" {
		if err != nil || out.ExitCode != 7 {
			t.Fatalf("Windows root=%+v err=%v", out, err)
		}
	} else {
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected documented Unix blocked-reader boundary: %+v,%v", out, err)
		}
	}
	t.Logf("before releasing caller stdin: OS=%s root=%+v waitErr=%v", runtime.GOOS, out, err)
	release.Do(func() { close(reader.release) })
	out, err = p.Wait(testContext(t))
	if err != nil || out.Succeeded || out.ExitCode != 7 {
		t.Fatalf("after release root=%+v err=%v", out, err)
	}
	if cleanup := p.WaitCleanup(testContext(t)); cleanup.Err != nil {
		t.Fatal(cleanup.Err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
}

type auditAcknowledgedProcess struct {
	root           chan processExitResult
	requested      chan struct{}
	cleanupRelease chan struct{}
	once           sync.Once
}

func (p *auditAcknowledgedProcess) Stdout() io.ReadCloser              { return io.NopCloser(&auditEmptyReader{}) }
func (p *auditAcknowledgedProcess) Stderr() io.ReadCloser              { return io.NopCloser(&auditEmptyReader{}) }
func (p *auditAcknowledgedProcess) RootExit() <-chan processExitResult { return p.root }
func (p *auditAcknowledgedProcess) TerminateTree() error {
	p.once.Do(func() { close(p.requested) })
	return nil
}
func (p *auditAcknowledgedProcess) WaitForTreeCleanup(ctx context.Context) processCleanupResult {
	select {
	case <-p.cleanupRelease:
		return processCleanupResult{TerminationRequested: true, Confirmed: true, Authoritative: true, Scope: "test"}
	case <-ctx.Done():
		return processCleanupResult{TerminationRequested: true, Err: ctx.Err()}
	}
}
func (p *auditAcknowledgedProcess) Close() error { return nil }

type auditEmptyReader struct{}

func (*auditEmptyReader) Read([]byte) (int, error) { return 0, io.EOF }

func TestAuditTerminationAcknowledgmentIsNotCleanup(t *testing.T) {
	raw := &auditAcknowledgedProcess{root: make(chan processExitResult, 1), requested: make(chan struct{}), cleanupRelease: make(chan struct{})}
	p := &Process{raw: raw, done: make(chan struct{}), cleanupDone: make(chan struct{}), timeout: time.Second}
	go p.observe()
	if err := p.Terminate(); err != nil {
		t.Fatal(err)
	}
	<-raw.requested
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if out := p.WaitCleanup(ctx); out.Confirmed || out.Err == nil {
		t.Fatalf("ack became cleanup=%+v", out)
	}
	raw.root <- processExitResult{Succeeded: true, HasExitCode: true}
	close(raw.root)
	out, err := p.Wait(testContext(t))
	if err != nil || !out.Succeeded {
		t.Fatalf("root=%+v,%v", out, err)
	}
	if out := p.WaitCleanup(ctx); out.Confirmed || out.Err == nil {
		t.Fatalf("root success became cleanup=%+v", out)
	}
	close(raw.cleanupRelease)
	if out := p.WaitCleanup(testContext(t)); !out.Confirmed {
		t.Fatalf("cleanup=%+v", out)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestAuditDrainCloseCallbackMustCooperate(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	entered, release := make(chan struct{}), make(chan struct{})
	done := make(chan DrainOutcome, 1)
	go func() {
		done <- Drain(ctx, make(chan ReaderResult), func() error { close(entered); <-release; return nil }, nil, time.Nanosecond)
	}()
	<-entered // The deadline has expired; Drain is synchronously inside Close.
	close(release)
	select {
	case out := <-done:
		if !out.OutputTruncated || out.Err == nil {
			t.Fatalf("drain=%+v", out)
		}
	case <-time.After(time.Second):
		t.Fatal("Drain did not finish after cooperative Close returned")
	}
}
