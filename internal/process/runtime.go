package process

import (
	"context"
	"errors"
	"io"
)

var ErrTreeCleanupUnconfirmed = errors.New("process-tree cleanup could not be confirmed")

// processSpec is the complete input needed to start one provider process.
// It deliberately does not expose os/exec types.
type Spec struct {
	Context          context.Context
	Executable       string
	Args             []string
	Directory        string
	Environment      []string
	Stdin            io.Reader
	InteractiveStdin bool
}

type Outcome struct {
	Succeeded   bool
	ExitCode    int
	HasExitCode bool
	Err         error
}

type CleanupOutcome struct {
	TerminationRequested bool
	Confirmed            bool
	Authoritative        bool
	Scope                string
	OutputTruncated      bool
	Err                  error
}

// processRuntime starts and owns an operating-system process. The provider
// only observes its streams and lifecycle results.
type processRuntime interface {
	Start(processSpec) (runningProcess, error)
}

// runningProcess has one root waiter, separate stream readers, and explicit
// tree cleanup operations. Implementations must make Close idempotent.
type runningProcess interface {
	Stdout() io.ReadCloser
	Stderr() io.ReadCloser
	RootExit() <-chan processExitResult
	TerminateTree() error
	WaitForTreeCleanup(context.Context) processCleanupResult
	Close() error
}

type processSpec = Spec
type processExitResult = Outcome
type processCleanupResult = CleanupOutcome
