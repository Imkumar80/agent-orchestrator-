package codex

import (
	"context"
	"errors"
	"io"

	"github.com/Imkumar80/agent-orchestrator-/internal/process"
)

// This seam permits controlled provider-protocol tests; OS ownership is shared.
type processSpec = process.Spec
type processExitResult = process.Outcome
type processCleanupResult = process.CleanupOutcome

var ErrTreeCleanupUnconfirmed = process.ErrTreeCleanupUnconfirmed

type processRuntime interface {
	Start(processSpec) (runningProcess, error)
}
type runningProcess interface {
	Stdout() io.ReadCloser
	Stderr() io.ReadCloser
	RootExit() <-chan processExitResult
	TerminateTree() error
	WaitForTreeCleanup(context.Context) processCleanupResult
	Close() error
}
type sharedRuntime struct{}

func newProcessRuntime() processRuntime { return sharedRuntime{} }
func (sharedRuntime) Start(spec processSpec) (runningProcess, error) {
	p, err := (process.Supervisor{CleanupTimeout: processCleanupTimeout}).Start(spec)
	if err != nil {
		return nil, err
	}
	result := make(chan processExitResult, 1)
	go func() {
		out, err := p.Wait(context.Background())
		if err != nil {
			out.Err = err
		}
		var nativeExit *process.ExitError
		if !out.Succeeded && errors.As(out.Err, &nativeExit) {
			// Windows formerly constructed this exact provider error. Preserve
			// Unix's original exec.ExitError and avoid an extra nested wrapper.
			out.Err = &ProcessError{ExitCode: out.ExitCode}
		}
		result <- out
		close(result)
	}()
	return &sharedProcess{Process: p, result: result}, nil
}

type sharedProcess struct {
	*process.Process
	result <-chan processExitResult
}

func (p *sharedProcess) RootExit() <-chan processExitResult { return p.result }
func (p *sharedProcess) TerminateTree() error               { return p.Terminate() }
func (p *sharedProcess) WaitForTreeCleanup(ctx context.Context) processCleanupResult {
	return p.WaitCleanup(ctx)
}
