//go:build windows

package process

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

const windowsJobExitCode uint32 = 0xc000013a

// The SDK's JOBOBJECT_BASIC_ACCOUNTING_INFORMATION has four LARGE_INTEGERs
// followed by four DWORDs. x/sys v0.47.0 exposes the query but not this type.
type jobAccounting struct {
	TotalUserTime, TotalKernelTime, ThisPeriodUserTime, ThisPeriodKernelTime       int64
	TotalPageFaultCount, TotalProcesses, ActiveProcesses, TotalTerminatedProcesses uint32
}

// Keep injection at the Windows system-call boundary. Production never uses
// exec.Cmd, PID enumeration, or an uncontained fallback.
type windowsProcessAPI struct {
	pipe             func() (*os.File, *os.File, error)
	duplicate        func(windows.Handle) (windows.Handle, error)
	attributes       func() (*windows.ProcThreadAttributeListContainer, error)
	setHandles       func(*windows.ProcThreadAttributeListContainer, []windows.Handle) error
	createJob        func() (windows.Handle, error)
	configureJob     func(windows.Handle) error
	create           func(*uint16, *uint16, *uint16, *uint16, *windows.StartupInfo, *windows.ProcessInformation) error
	assign           func(windows.Handle, windows.Handle) error
	resume           func(windows.Handle) (uint32, error)
	wait             func(windows.Handle, uint32) (uint32, error)
	exitCode         func(windows.Handle, *uint32) error
	terminateJob     func(windows.Handle, uint32) error
	terminateProcess func(windows.Handle, uint32) error
	active           func(windows.Handle) (uint32, error)
	close            func(windows.Handle) error
}

func nativeWindowsAPI() windowsProcessAPI {
	return windowsProcessAPI{
		pipe: newWindowsPipe,
		duplicate: func(source windows.Handle) (windows.Handle, error) {
			var child windows.Handle
			err := windows.DuplicateHandle(windows.CurrentProcess(), source, windows.CurrentProcess(), &child, 0, true, windows.DUPLICATE_SAME_ACCESS)
			return child, err
		},
		attributes: func() (*windows.ProcThreadAttributeListContainer, error) {
			return windows.NewProcThreadAttributeList(1)
		},
		setHandles: func(list *windows.ProcThreadAttributeListContainer, handles []windows.Handle) error {
			return list.Update(windows.PROC_THREAD_ATTRIBUTE_HANDLE_LIST, unsafe.Pointer(&handles[0]), uintptr(len(handles))*unsafe.Sizeof(handles[0]))
		},
		createJob: func() (windows.Handle, error) { return windows.CreateJobObject(nil, nil) },
		configureJob: func(job windows.Handle) error {
			info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
			info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
			var pinned runtime.Pinner
			pinned.Pin(&info)
			defer pinned.Unpin()
			_, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)))
			return err
		},
		create: func(app, command, env, dir *uint16, startup *windows.StartupInfo, pi *windows.ProcessInformation) error {
			// Server console signals must not stop the provider before the
			// session manager records shutdown intent. A separate console group
			// does not permit breakaway from the owning Job Object.
			return windows.CreateProcess(app, command, nil, nil, true, windows.CREATE_SUSPENDED|windows.CREATE_NEW_PROCESS_GROUP|windows.CREATE_UNICODE_ENVIRONMENT|windows.EXTENDED_STARTUPINFO_PRESENT, env, dir, startup, pi)
		},
		assign: windows.AssignProcessToJobObject, resume: windows.ResumeThread,
		wait: windows.WaitForSingleObject, exitCode: windows.GetExitCodeProcess,
		terminateJob: windows.TerminateJobObject, terminateProcess: windows.TerminateProcess,
		active: func(job windows.Handle) (uint32, error) {
			return queryJobActive(job, windows.QueryInformationJobObject)
		},
		close: windows.CloseHandle,
	}
}

// Create non-inheritable handles at the source. Clearing inheritance after
// os.Pipe would leave a window where an unrelated process could inherit them.
// Each os.File owns its native handle after this function returns successfully.
func newWindowsPipe() (*os.File, *os.File, error) {
	var read, write windows.Handle
	if err := windows.CreatePipe(&read, &write, nil, 0); err != nil {
		return nil, nil, err
	}
	return os.NewFile(uintptr(read), "process-pipe-read"), os.NewFile(uintptr(write), "process-pipe-write"), nil
}

func queryJobActive(job windows.Handle, query func(windows.Handle, int32, uintptr, uint32, *uint32) error) (uint32, error) {
	var info jobAccounting
	var returned uint32
	// The callback receives a uintptr, which Go cannot update if a stack
	// grows. Pin before conversion, retaining address stability through both
	// the callback and native call, including all error-return paths.
	var pinned runtime.Pinner
	pinned.Pin(&info)
	pinned.Pin(&returned)
	defer pinned.Unpin()
	size := uint32(unsafe.Sizeof(info))
	if err := query(job, windows.JobObjectBasicAccountingInformation, uintptr(unsafe.Pointer(&info)), size, &returned); err != nil {
		return 0, err
	}
	if returned != size {
		return 0, fmt.Errorf("unexpected job accounting size: got %d, want %d", returned, size)
	}
	return info.ActiveProcesses, nil
}

type windowsProcessRuntime struct{ api windowsProcessAPI }

func newProcessRuntime() processRuntime { return windowsProcessRuntime{api: nativeWindowsAPI()} }

func (r windowsProcessRuntime) Start(spec processSpec) (_ runningProcess, resultErr error) {
	if spec.Context == nil {
		return nil, errors.New("process context must not be nil")
	}
	if err := spec.Context.Err(); err != nil {
		return nil, err
	}
	app, err := windows.UTF16PtrFromString(spec.Executable)
	if err != nil {
		return nil, err
	}
	args := append([]string{spec.Executable}, spec.Args...)
	for _, arg := range args {
		if strings.ContainsRune(arg, 0) {
			return nil, errors.New("process argument contains NUL")
		}
	}
	command, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(args))
	if err != nil {
		return nil, err
	}
	var dir *uint16
	if spec.Directory != "" {
		dir, err = windows.UTF16PtrFromString(spec.Directory)
		if err != nil {
			return nil, err
		}
	}
	env, err := windowsEnvironment(spec.Environment)
	if err != nil {
		return nil, err
	}

	api := r.api
	var files []*os.File
	var inherited []windows.Handle
	var job windows.Handle
	var pi windows.ProcessInformation
	started := false
	// This cleanup owns every partial acquisition. A failed assignment never
	// resumes the suspended process. Terminate that exact process handle.
	defer func() {
		if started {
			return
		}
		if pi.Process != 0 {
			killErr := api.terminateProcess(pi.Process, windowsJobExitCode)
			if killErr != nil {
				resultErr = errors.Join(resultErr, fmt.Errorf("terminate suspended process: %w", killErr))
			}
			status, waitErr := api.wait(pi.Process, 2000)
			if waitErr != nil || status != windows.WAIT_OBJECT_0 {
				resultErr = errors.Join(resultErr, fmt.Errorf("wait for failed startup process: status=%d: %w", status, errors.Join(waitErr, ErrTreeCleanupUnconfirmed)))
			}
		}
		for _, handle := range []windows.Handle{pi.Thread, pi.Process, job} {
			if handle != 0 {
				resultErr = errors.Join(resultErr, api.close(handle))
			}
		}
		for _, handle := range inherited {
			resultErr = errors.Join(resultErr, api.close(handle))
		}
		for _, file := range files {
			if err := file.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
				resultErr = errors.Join(resultErr, err)
			}
		}
	}()
	for i := 0; i < 3; i++ {
		read, write, pipeErr := api.pipe()
		if pipeErr != nil {
			return nil, fmt.Errorf("create process pipe %d: %w", i, pipeErr)
		}
		files = append(files, read, write)
	}
	// Base pipe handles are non-inheritable. Only duplicates of the three child
	// ends are inheritable, and STARTUPINFOEX restricts inheritance to this list.
	for _, file := range []*os.File{files[1], files[3], files[4]} {
		handle, err := api.duplicate(windows.Handle(file.Fd()))
		if err != nil {
			return nil, fmt.Errorf("duplicate child pipe handle: %w", err)
		}
		inherited = append(inherited, handle)
	}
	attributes, err := api.attributes()
	if err != nil {
		return nil, fmt.Errorf("create process handle list: %w", err)
	}
	defer attributes.Delete()
	if err := api.setHandles(attributes, inherited); err != nil {
		return nil, fmt.Errorf("set inherited handles: %w", err)
	}
	startup := windows.StartupInfoEx{StartupInfo: windows.StartupInfo{
		Cb: uint32(unsafe.Sizeof(windows.StartupInfoEx{})), Flags: windows.STARTF_USESTDHANDLES,
		StdOutput: inherited[0], StdErr: inherited[1], StdInput: inherited[2],
	}, ProcThreadAttributeList: attributes.List()}
	job, err = api.createJob()
	if err != nil {
		return nil, fmt.Errorf("create process job: %w", err)
	}
	if err := api.configureJob(job); err != nil {
		return nil, fmt.Errorf("configure process job: %w", err)
	}
	if err := api.create(app, command, &env[0], dir, &startup.StartupInfo, &pi); err != nil {
		return nil, fmt.Errorf("create suspended process: %w", err)
	}
	runtime.KeepAlive(inherited)
	if err := api.assign(job, pi.Process); err != nil {
		return nil, fmt.Errorf("assign suspended process to job: %w", err)
	}
	if err := spec.Context.Err(); err != nil {
		return nil, err
	}
	if previous, err := api.resume(pi.Thread); err != nil {
		return nil, fmt.Errorf("resume primary thread: %w", err)
	} else if previous != 1 {
		return nil, fmt.Errorf("unexpected primary-thread suspend count: %d", previous)
	}
	thread := pi.Thread
	if err := api.close(thread); err != nil {
		return nil, fmt.Errorf("close primary thread: %w", err)
	}
	pi.Thread = 0
	for len(inherited) > 0 {
		handle := inherited[len(inherited)-1]
		if err := api.close(handle); err != nil {
			return nil, fmt.Errorf("close inherited parent handle: %w", err)
		}
		inherited = inherited[:len(inherited)-1]
	}
	// Close parent's original copies of child ends before exposing readers.
	for _, i := range []int{1, 3, 4} {
		if err := files[i].Close(); err != nil {
			return nil, fmt.Errorf("close child pipe copy: %w", err)
		}
	}
	p := &windowsRunningProcess{api: api, process: pi.Process, job: job,
		stdout: files[0], stderr: files[2], stdin: files[5],
		rootExit: make(chan processExitResult, 1), rootDone: make(chan struct{})}
	started = true
	p.stopContext = context.AfterFunc(spec.Context, func() { _ = p.TerminateTree() })
	go func() {
		if spec.Stdin != nil {
			if _, err := io.Copy(p.stdin, spec.Stdin); err != nil && !errors.Is(err, os.ErrClosed) && !errors.Is(err, windows.ERROR_BROKEN_PIPE) && !errors.Is(err, windows.ERROR_NO_DATA) {
				p.mu.Lock()
				p.inputErr = fmt.Errorf("deliver process stdin: %w", err)
				p.mu.Unlock()
				_ = p.TerminateTree()
			}
		}
		_ = p.closeInput()
	}()
	go p.waitRoot()
	return p, nil
}

// A non-nil environment is a replacement (as with exec.Cmd.Env); duplicate
// keys resolve to the last value, case-insensitively, including drive entries.
func windowsEnvironment(environment []string) ([]uint16, error) {
	if environment == nil {
		environment = os.Environ()
	}
	values := make(map[string]string)
	for _, entry := range environment {
		if strings.ContainsRune(entry, 0) {
			return nil, errors.New("process environment contains NUL")
		}
		pos := strings.IndexByte(entry[min(1, len(entry)):], '=')
		if pos < 0 {
			continue
		}
		pos += min(1, len(entry))
		values[strings.ToUpper(entry[:pos])] = entry
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var block []uint16
	for _, key := range keys {
		block = append(block, utf16.Encode([]rune(values[key]))...)
		block = append(block, 0)
	}
	block = append(block, 0)
	if len(block) == 1 {
		block = append(block, 0)
	}
	return block, nil
}

type windowsRunningProcess struct {
	api                   windowsProcessAPI
	process, job          windows.Handle
	stdout, stderr, stdin *os.File
	rootExit              chan processExitResult
	rootDone              chan struct{}
	stopContext           func() bool
	mu                    sync.Mutex // protects job/process handles from close versus API calls
	closed                bool
	jobClosed             bool
	processClosed         bool
	terminationRequested  bool
	terminateOnce         sync.Once
	terminateErr          error
	closeOnce             sync.Once
	closeErr              error
	inputErr              error
	inputCloseOnce        sync.Once
	inputCloseErr         error
}

func (p *windowsRunningProcess) Stdout() io.ReadCloser              { return p.stdout }
func (p *windowsRunningProcess) Stderr() io.ReadCloser              { return p.stderr }
func (p *windowsRunningProcess) RootExit() <-chan processExitResult { return p.rootExit }

func (p *windowsRunningProcess) closeInput() error {
	p.inputCloseOnce.Do(func() { p.inputCloseErr = p.stdin.Close() })
	return p.inputCloseErr
}

func (p *windowsRunningProcess) waitRoot() {
	status, err := p.api.wait(p.process, windows.INFINITE)
	result := processExitResult{}
	if err != nil || status != windows.WAIT_OBJECT_0 {
		result.Err = fmt.Errorf("wait for root process: status=%d: %w", status, errors.Join(err, ErrTreeCleanupUnconfirmed))
		_ = p.TerminateTree()
	} else {
		var code uint32
		if err := p.api.exitCode(p.process, &code); err != nil {
			result.Err = fmt.Errorf("get root exit code: %w", err)
		} else {
			result.ExitCode, result.HasExitCode, result.Succeeded = int(code), true, code == 0
			if code != 0 {
				result.Err = &ExitError{ExitCode: int(code)}
			}
		}
	}
	_ = p.closeInput() // release a blocked pipe write even if root ignored stdin
	p.mu.Lock()
	if p.closed {
		p.closeProcessLocked()
	}
	close(p.rootDone)
	p.mu.Unlock()
	p.rootExit <- result
	close(p.rootExit)
}

func (p *windowsRunningProcess) TerminateTree() error {
	p.terminateOnce.Do(func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.closed {
			p.terminateErr = os.ErrProcessDone
			return
		}
		active, err := p.api.active(p.job)
		if err != nil { // still request termination, but preserve query failure
			p.terminateErr = fmt.Errorf("query job before termination: %w", err)
		}
		if err == nil && active == 0 {
			return
		}
		if err := p.api.terminateJob(p.job, windowsJobExitCode); err != nil {
			p.terminateErr = errors.Join(p.terminateErr, fmt.Errorf("terminate process job: %w", err))
			// Failure must not leave a running tree indefinitely waiting for the
			// root waiter. Closing our sole job handle invokes kill-on-close,
			// but sacrifices accounting and therefore cannot confirm cleanup.
			if closeErr := p.api.close(p.job); closeErr != nil {
				p.terminateErr = errors.Join(p.terminateErr, fmt.Errorf("close job containment fallback: %w", closeErr))
			} else {
				p.jobClosed = true
			}
		} else {
			p.terminationRequested = true
		}
	})
	return p.terminateErr
}

func (p *windowsRunningProcess) WaitForTreeCleanup(ctx context.Context) processCleanupResult {
	result := processCleanupResult{Scope: "windows_job", Authoritative: true}
	if ctx == nil {
		result.Err = errors.New("cleanup context must not be nil")
		return result
	}
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		p.mu.Lock()
		result.TerminationRequested = p.terminationRequested
		result.Err = p.inputErr
		if p.closed || p.jobClosed {
			p.mu.Unlock()
			result.Err = errors.Join(result.Err, ErrTreeCleanupUnconfirmed)
			return result
		}
		active, err := p.api.active(p.job)
		p.mu.Unlock()
		if err != nil {
			result.Err = errors.Join(result.Err, ErrTreeCleanupUnconfirmed, fmt.Errorf("query active job processes: %w", err))
			return result
		}
		if active == 0 {
			result.Confirmed = true
			return result
		}
		select {
		case <-ctx.Done():
			result.Err = errors.Join(result.Err, ErrTreeCleanupUnconfirmed, ctx.Err())
			return result
		case <-ticker.C:
		}
	}
}

func (p *windowsRunningProcess) Close() error {
	p.closeOnce.Do(func() {
		if p.stopContext != nil {
			p.stopContext()
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		// Never close the root handle while its single waiter is using it.
		// Normal supervision calls Close only after RootExit. For early Close,
		// close the job as containment fallback, then let the waiter own process
		// handle closure; no unbounded wait is introduced here.
		p.closed = true
		p.closeJobLocked()
		select {
		case <-p.rootDone:
			p.closeProcessLocked()
		default:
			p.closeErr = errors.Join(p.closeErr, ErrTreeCleanupUnconfirmed)
		}
		p.closeErr = errors.Join(p.closeErr, p.stdout.Close(), p.stderr.Close())
		if err := p.closeInput(); err != nil {
			p.closeErr = errors.Join(p.closeErr, err)
		}
	})
	p.mu.Lock()
	defer p.mu.Unlock()
	// An unsuccessful CloseHandle retains ownership. Retry only handles not
	// successfully closed, including a deferred root-waiter close failure.
	p.closeJobLocked()
	select {
	case <-p.rootDone:
		p.closeProcessLocked()
	default:
	}
	return p.closeErr
}

// Caller holds mu. Never close the root handle before its single waiter exits.
func (p *windowsRunningProcess) closeProcessLocked() {
	if p.processClosed {
		return
	}
	if err := p.api.close(p.process); err != nil {
		p.closeErr = errors.Join(p.closeErr, fmt.Errorf("close root process handle: %w", err))
		return
	}
	p.processClosed = true
}

func (p *windowsRunningProcess) closeJobLocked() {
	if p.jobClosed {
		return
	}
	if err := p.api.close(p.job); err != nil {
		p.closeErr = errors.Join(p.closeErr, fmt.Errorf("close owned job handle: %w", err))
		return
	}
	p.jobClosed = true
}

func newInputPipe() (*os.File, *os.File, error) { return newWindowsPipe() }
