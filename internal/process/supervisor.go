// Package process owns OS processes and containment, independently of agent protocols.
package process

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"time"
)

const DefaultCleanupTimeout = 2 * time.Second

var ErrExited = errors.New("process exited unsuccessfully")

type ExitError struct{ ExitCode int }

func (e *ExitError) Error() string { return fmt.Sprintf("process exited with status %d", e.ExitCode) }
func (e *ExitError) Unwrap() error { return ErrExited }

// Supervisor is reusable and has no session or protocol state. Its zero value is valid.
type Supervisor struct{ CleanupTimeout time.Duration }

// Process owns streams and one root reaper. Wait supports any number of callers.
// Each output stream has exactly one consumer; the two streams may be read concurrently.
type Process struct {
	raw           runningProcess
	input         *os.File
	inputSource   *os.File
	done          chan struct{}
	outcome       Outcome
	cleanupDone   chan struct{}
	cleanup       CleanupOutcome
	timeout       time.Duration
	terminateOnce sync.Once
	terminateErr  error
	closeOnce     sync.Once
	closeErr      error
	inputOnce     sync.Once
	inputErr      error
}

// Start preserves replacement-environment semantics (nil inherits). Stdin is a
// finite caller-owned source; InteractiveStdin instead exposes an owned writer.
// Context cancellation requests termination; it never proves cleanup.
func (s Supervisor) Start(spec Spec) (*Process, error) {
	if spec.Context == nil {
		return nil, errors.New("process context must not be nil")
	}
	if err := spec.Context.Err(); err != nil {
		return nil, err
	}
	timeout := s.CleanupTimeout
	if timeout == 0 {
		timeout = DefaultCleanupTimeout
	}
	if timeout < 0 {
		return nil, errors.New("cleanup timeout must be positive")
	}
	p := &Process{done: make(chan struct{}), cleanupDone: make(chan struct{}), timeout: timeout}
	if spec.InteractiveStdin {
		if spec.Stdin != nil {
			return nil, errors.New("stdin source and interactive stdin are mutually exclusive")
		}
		read, write, err := newInputPipe()
		if err != nil {
			return nil, fmt.Errorf("create stdin pipe: %w", err)
		}
		p.inputSource, p.input, spec.Stdin = read, write, read
	}
	raw, err := newProcessRuntime().Start(spec)
	if err != nil {
		if p.input != nil {
			err = errors.Join(err, p.input.Close(), p.inputSource.Close())
		}
		return nil, err
	}
	p.raw = raw
	go p.observe()
	return p, nil
}

func (p *Process) observe() {
	result, ok := <-p.raw.RootExit()
	if !ok {
		result.Err = errors.New("root exit result was not delivered")
	}
	p.outcome = result
	inputErr := p.CloseStdin()
	if p.inputSource != nil {
		if err := p.inputSource.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
			inputErr = errors.Join(inputErr, err)
		}
	}
	close(p.done)
	// Natural root exit reconciles descendants even if nobody calls Wait.
	terminateErr := p.Terminate()
	if errors.Is(terminateErr, os.ErrProcessDone) || errors.Is(terminateErr, ErrTreeCleanupUnconfirmed) {
		terminateErr = nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), p.timeout)
	p.cleanup = p.raw.WaitForTreeCleanup(ctx)
	cancel()
	p.cleanup.Err = errors.Join(terminateErr, p.cleanup.Err, inputErr)
	close(p.cleanupDone)
}

func (p *Process) Stdout() io.ReadCloser { return p.raw.Stdout() }
func (p *Process) Stderr() io.ReadCloser { return p.raw.Stderr() }

// Stdin returns nil for a finite source. Writes may block until the child reads;
// CloseStdin or Close interrupts an owned interactive write.
func (p *Process) Stdin() io.Writer {
	if p.input == nil {
		return nil
	}
	return p.input
}
func (p *Process) CloseStdin() error {
	p.inputOnce.Do(func() {
		if p.input != nil {
			p.inputErr = p.input.Close()
		}
	})
	return p.inputErr
}

// Wait observes root completion only. A waiting caller's deadline does not kill
// the process, change its outcome, or consume another caller's result.
func (p *Process) Wait(ctx context.Context) (Outcome, error) {
	if ctx == nil {
		return Outcome{}, errors.New("wait context must not be nil")
	}
	select {
	case <-p.done:
		return p.outcome, nil
	case <-ctx.Done():
		return Outcome{}, ctx.Err()
	}
}

// Terminate makes one bounded platform termination request. It does not wait
// for the root or prove tree termination. All callers share its result.
func (p *Process) Terminate() error {
	p.terminateOnce.Do(func() { p.terminateErr = p.raw.TerminateTree() })
	return p.terminateErr
}

// WaitCleanup observes the shared reconciliation after root exit. The caller's
// deadline bounds only its wait; the supervisor uses its own cleanup deadline.
func (p *Process) WaitCleanup(ctx context.Context) CleanupOutcome {
	if ctx == nil {
		return CleanupOutcome{Err: errors.New("cleanup context must not be nil")}
	}
	select {
	case <-p.cleanupDone:
		return p.cleanup
	case <-ctx.Done():
		return CleanupOutcome{Err: errors.Join(ErrTreeCleanupUnconfirmed, ctx.Err())}
	}
}

// ReaderResult reports one consumer's EOF or failure, independently of root exit.
type ReaderResult struct {
	Stream string
	Err    error
}
type DrainOutcome struct {
	OutputTruncated bool
	Err             error
	ReaderErrors    error
}

// Drain waits for the two stream consumers; each must send exactly one result
// to a channel buffered for both results. It does not consume stream bytes.
func (p *Process) Drain(ctx context.Context, readers <-chan ReaderResult) DrainOutcome {
	return Drain(ctx, readers, p.Close, nil, p.timeout)
}

// Drain provides the same policy for injected adapter-test processes. It starts
// no goroutines. Callers mark truncation before Close interrupts blocked reads.
func Drain(ctx context.Context, readers <-chan ReaderResult, closeOwned func() error, truncating func(), finalTimeout time.Duration) DrainOutcome {
	result := DrainOutcome{}
	if ctx == nil || finalTimeout <= 0 || closeOwned == nil {
		result.Err = errors.New("valid drain context, close operation and positive final timeout required")
		return result
	}
	count := 0
	accept := func(r ReaderResult, ok bool) {
		if !ok {
			result.Err = errors.Join(result.Err, errors.New("reader results closed before both readers finished"))
			count = 2
			return
		}
		count++
		result.ReaderErrors = errors.Join(result.ReaderErrors, r.Err)
	}
	for count < 2 {
		select {
		case r, ok := <-readers:
			accept(r, ok)
		case <-ctx.Done():
			result.OutputTruncated = true
			result.Err = fmt.Errorf("output readers did not finish before drain deadline: %w", ctx.Err())
			if truncating != nil {
				truncating()
			}
			result.Err = errors.Join(result.Err, closeOwned())
			timer := time.NewTimer(finalTimeout)
			for count < 2 {
				select {
				case r, ok := <-readers:
					accept(r, ok)
				case <-timer.C:
					result.Err = errors.Join(result.Err, errors.New("output reader shutdown timed out after closing pipes"))
					count = 2
				}
			}
			timer.Stop()
		}
	}
	return result
}

// Close releases resources once. Early closure requests termination and may
// report unconfirmed cleanup. It is never a replacement for WaitCleanup.
func (p *Process) Close() error {
	p.closeOnce.Do(func() {
		p.closeErr = errors.Join(p.Terminate(), p.CloseStdin())
		if p.inputSource != nil {
			if err := p.inputSource.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
				p.closeErr = errors.Join(p.closeErr, err)
			}
		}
	})
	// Native Close is itself idempotent. Query its current result on repeated
	// calls: an early Windows Close leaves the root waiter responsible for the
	// final process-handle close, whose error may arrive after the first call.
	return errors.Join(p.closeErr, p.raw.Close())
}
