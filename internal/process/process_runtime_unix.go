//go:build aix || darwin || dragonfly || freebsd || linux || netbsd || openbsd || solaris

package process

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

const unixCleanupPollInterval = 10 * time.Millisecond

type unixProcessRuntime struct {
	pipe func() (*os.File, *os.File, error)
}

func newProcessRuntime() processRuntime { return unixProcessRuntime{pipe: os.Pipe} }

func (r unixProcessRuntime) Start(spec processSpec) (runningProcess, error) {
	if spec.Context == nil {
		return nil, errors.New("process context must not be nil")
	}
	pipe := r.pipe
	if pipe == nil {
		pipe = os.Pipe
	}
	stdoutReader, stdoutWriter, err := pipe()
	if err != nil {
		return nil, fmt.Errorf("create stdout pipe: %w", err)
	}
	stderrReader, stderrWriter, err := pipe()
	if err != nil {
		_ = stdoutReader.Close()
		_ = stdoutWriter.Close()
		return nil, fmt.Errorf("create stderr pipe: %w", err)
	}
	closeAll := func() {
		_ = stdoutReader.Close()
		_ = stdoutWriter.Close()
		_ = stderrReader.Close()
		_ = stderrWriter.Close()
	}

	cmd := exec.CommandContext(spec.Context, spec.Executable, spec.Args...)
	cmd.Dir = spec.Directory
	cmd.Env = spec.Environment
	cmd.Stdin = spec.Stdin
	cmd.Stdout = stdoutWriter
	cmd.Stderr = stderrWriter
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 2 * time.Second
	var terminateRequested bool
	var terminateMu sync.Mutex
	terminate := func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		if err == nil {
			terminateMu.Lock()
			terminateRequested = true
			terminateMu.Unlock()
		}
		return err
	}
	cmd.Cancel = terminate
	if err := cmd.Start(); err != nil {
		closeAll()
		return nil, fmt.Errorf("start process: %w", err)
	}
	// The child now owns duplicated write handles. Keeping parent copies open
	// would prevent readers from observing EOF even after the process tree exits.
	if err := stdoutWriter.Close(); err != nil {
		closeAll()
		_ = terminate()
		_ = cmd.Wait()
		return nil, fmt.Errorf("close parent stdout pipe writer: %w", err)
	}
	if err := stderrWriter.Close(); err != nil {
		_ = stdoutReader.Close()
		_ = stderrReader.Close()
		_ = terminate()
		_ = cmd.Wait()
		return nil, fmt.Errorf("close parent stderr pipe writer: %w", err)
	}
	process := &unixRunningProcess{
		cmd: cmd, pid: cmd.Process.Pid, stdout: stdoutReader, stderr: stderrReader,
		rootExit: make(chan processExitResult, 1), rootDone: make(chan struct{}), terminate: terminate,
		terminationRequested: func() bool { terminateMu.Lock(); defer terminateMu.Unlock(); return terminateRequested },
	}
	go func() {
		waitErr := cmd.Wait()
		result := processExitResult{Succeeded: cmd.ProcessState != nil && cmd.ProcessState.Success(), Err: waitErr}
		if cmd.ProcessState != nil {
			result.ExitCode = cmd.ProcessState.ExitCode()
			result.HasExitCode = true
		}
		close(process.rootDone)
		process.rootExit <- result
		close(process.rootExit)
	}()
	return process, nil
}

type unixRunningProcess struct {
	cmd                  *exec.Cmd
	pid                  int
	stdout               *os.File
	stderr               *os.File
	rootExit             chan processExitResult
	rootDone             chan struct{}
	terminate            func() error
	terminationRequested func() bool
	closeOnce            sync.Once
	closeErr             error
}

func (p *unixRunningProcess) Stdout() io.ReadCloser              { return p.stdout }
func (p *unixRunningProcess) Stderr() io.ReadCloser              { return p.stderr }
func (p *unixRunningProcess) RootExit() <-chan processExitResult { return p.rootExit }

func (p *unixRunningProcess) TerminateTree() error { return p.terminate() }

func (p *unixRunningProcess) WaitForTreeCleanup(ctx context.Context) processCleanupResult {
	result := processCleanupResult{TerminationRequested: p.terminationRequested(), Authoritative: false, Scope: "unix_process_group"}
	if ctx == nil {
		result.Err = errors.New("cleanup context must not be nil")
		return result
	}
	ticker := time.NewTicker(unixCleanupPollInterval)
	defer ticker.Stop()
	var lastTerminationErr error
	for {
		err := syscall.Kill(-p.pid, 0)
		if errors.Is(err, syscall.ESRCH) {
			result.Confirmed = true
			result.TerminationRequested = p.terminationRequested()
			return result
		}
		if err != nil && !errors.Is(err, syscall.EPERM) {
			result.Err = fmt.Errorf("inspect owned process group: %w", err)
			return result
		}
		if terminateErr := p.TerminateTree(); terminateErr != nil && !errors.Is(terminateErr, os.ErrProcessDone) {
			lastTerminationErr = terminateErr
		}
		select {
		case <-ctx.Done():
			result.TerminationRequested = p.terminationRequested()
			result.Err = errors.Join(lastTerminationErr, fmt.Errorf("wait for owned process group cleanup: %w", ctx.Err()))
			return result
		case <-ticker.C:
		}
	}
}

func (p *unixRunningProcess) Close() error {
	p.closeOnce.Do(func() {
		p.closeErr = errors.Join(p.stdout.Close(), p.stderr.Close())
	})
	return p.closeErr
}

func newInputPipe() (*os.File, *os.File, error) { return os.Pipe() }
