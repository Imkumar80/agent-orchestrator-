//go:build aix || darwin || dragonfly || freebsd || linux || netbsd || openbsd || solaris

package process

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"syscall"
	"time"
)

const (
	unixCleanupPollInterval = 10 * time.Millisecond
	// unixTerminateGrace is the time between SIGTERM and SIGKILL.
	unixTerminateGrace = 250 * time.Millisecond
)

// guardScript outlives a crashed server. The kernel closes the server's end of
// the pipe however the server ends; read then fails and the agent's process
// group is stopped. A normal release writes a line first.
const guardScript = `trap '' HUP INT TERM
if read -r _; then exit 0; fi
kill -s TERM -- "-$1" 2>/dev/null || exit 0
sleep 1
kill -s KILL -- "-$1" 2>/dev/null
exit 0`

// startGuard returns nil if the system has no usable /bin/sh; startup
// reconciliation is then the only protection against a server crash.
func startGuard(group int) (release func()) {
	reader, writer, err := os.Pipe()
	if err != nil {
		return nil
	}
	guard := exec.Command("/bin/sh", "-c", guardScript, "sh", strconv.Itoa(group))
	guard.Env = []string{"PATH=/usr/bin:/bin"}
	guard.Dir = "/"
	guard.Stdin = reader
	guard.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	err = guard.Start()
	_ = reader.Close()
	if err != nil {
		_ = writer.Close()
		return nil
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			_, _ = writer.Write([]byte("done\n"))
			_ = writer.Close()
			go func() { _ = guard.Wait() }()
		})
	}
}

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
	var terminateRequested time.Time
	var terminateMu sync.Mutex
	var killTimer *time.Timer
	terminate := func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		// The first request asks politely. SIGKILL follows after the grace, even
		// if nobody asks again.
		terminateMu.Lock()
		defer terminateMu.Unlock()
		signal := syscall.SIGTERM
		if !terminateRequested.IsZero() {
			if time.Since(terminateRequested) < unixTerminateGrace {
				return nil
			}
			signal = syscall.SIGKILL
		}
		group := -cmd.Process.Pid
		err := syscall.Kill(group, signal)
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		if err == nil && terminateRequested.IsZero() {
			terminateRequested = time.Now()
			killTimer = time.AfterFunc(unixTerminateGrace, func() { _ = syscall.Kill(group, syscall.SIGKILL) })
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
		terminationRequested: func() bool { terminateMu.Lock(); defer terminateMu.Unlock(); return !terminateRequested.IsZero() },
		releaseGuard:         startGuard(cmd.Process.Pid),
		// The group is gone, so its number may be reused: never signal it again.
		stopEscalation: func() {
			terminateMu.Lock()
			defer terminateMu.Unlock()
			if killTimer != nil {
				killTimer.Stop()
			}
		},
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
	releaseGuard         func()
	stopEscalation       func()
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
			p.stopEscalation()
			if p.releaseGuard != nil {
				p.releaseGuard()
			}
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
