//go:build !windows && !(aix || darwin || dragonfly || freebsd || linux || netbsd || openbsd || solaris)

package process

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
)

// otherProcessRuntime is a bounded compatibility implementation for Go
// targets without a process-tree primitive in this package.
type otherProcessRuntime struct{}

func newProcessRuntime() processRuntime { return otherProcessRuntime{} }

func (otherProcessRuntime) Start(spec processSpec) (runningProcess, error) {
	if spec.Context == nil {
		return nil, errors.New("process context must not be nil")
	}
	stdoutReader, stdoutWriter, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("create stdout pipe: %w", err)
	}
	stderrReader, stderrWriter, err := os.Pipe()
	if err != nil {
		_ = stdoutReader.Close()
		_ = stdoutWriter.Close()
		return nil, fmt.Errorf("create stderr pipe: %w", err)
	}
	cmd := exec.CommandContext(spec.Context, spec.Executable, spec.Args...)
	cmd.Dir, cmd.Env, cmd.Stdin = spec.Directory, spec.Environment, spec.Stdin
	cmd.Stdout, cmd.Stderr = stdoutWriter, stderrWriter
	if err := cmd.Start(); err != nil {
		_ = stdoutReader.Close()
		_ = stdoutWriter.Close()
		_ = stderrReader.Close()
		_ = stderrWriter.Close()
		return nil, fmt.Errorf("start process: %w", err)
	}
	_ = stdoutWriter.Close()
	_ = stderrWriter.Close()
	process := &otherRunningProcess{stdout: stdoutReader, stderr: stderrReader, rootExit: make(chan processExitResult, 1)}
	go func() {
		waitErr := cmd.Wait()
		result := processExitResult{Succeeded: cmd.ProcessState != nil && cmd.ProcessState.Success(), Err: waitErr}
		if cmd.ProcessState != nil {
			result.ExitCode, result.HasExitCode = cmd.ProcessState.ExitCode(), true
		}
		process.rootExit <- result
		close(process.rootExit)
	}()
	return process, nil
}

type otherRunningProcess struct {
	stdout, stderr *os.File
	rootExit       chan processExitResult
	closeOnce      sync.Once
	closeErr       error
}

func (p *otherRunningProcess) Stdout() io.ReadCloser              { return p.stdout }
func (p *otherRunningProcess) Stderr() io.ReadCloser              { return p.stderr }
func (p *otherRunningProcess) RootExit() <-chan processExitResult { return p.rootExit }
func (p *otherRunningProcess) TerminateTree() error               { return ErrTreeCleanupUnconfirmed }
func (p *otherRunningProcess) WaitForTreeCleanup(context.Context) processCleanupResult {
	return processCleanupResult{Authoritative: false, Scope: "unsupported_platform"}
}
func (p *otherRunningProcess) Close() error {
	p.closeOnce.Do(func() { p.closeErr = errors.Join(p.stdout.Close(), p.stderr.Close()) })
	return p.closeErr
}

func newInputPipe() (*os.File, *os.File, error) { return os.Pipe() }
