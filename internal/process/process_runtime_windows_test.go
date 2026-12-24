//go:build windows

package process

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The test binary itself is the controlled child; no helper executable or
// account is required. Both generations inherit the job and both output pipes.
func TestWindowsJobHelper(t *testing.T) {
	mode := os.Getenv("ORCH_JOB_HELPER")
	if mode == "" {
		return
	}
	if markerDir := os.Getenv("ORCH_JOB_MARKERS"); markerDir != "" {
		marker := filepath.Join(markerDir, mode)
		// Publish only a complete marker. File creation alone is not a
		// readiness signal: a reader can otherwise observe an empty PID.
		if err := os.WriteFile(marker+".pending", []byte(strconv.Itoa(os.Getpid())), 0600); err != nil {
			os.Exit(93)
		}
		if err := os.Rename(marker+".pending", marker); err != nil {
			os.Exit(93)
		}
	}
	if mode == "leaf" {
		for {
			time.Sleep(time.Hour)
		}
	}
	if mode == "tree" || mode == "child" {
		next := "leaf"
		if mode == "tree" {
			next = "child"
		}
		cmd := exec.Command(os.Args[0], "-test.run=^TestWindowsJobHelper$")
		cmd.Env = append(os.Environ(), "ORCH_JOB_HELPER="+next)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Start(); err != nil {
			os.Exit(91)
		}
		if mode == "child" {
			for {
				time.Sleep(time.Hour)
			}
		}
		if _, err := waitForFile(os.Getenv("ORCH_JOB_RELEASE"), 10*time.Second); err != nil {
			os.Exit(92)
		}
		os.Exit(0)
	}
	if mode == "wait" {
		for {
			time.Sleep(time.Hour)
		}
	}
	input, _ := io.ReadAll(os.Stdin)
	cwd, _ := os.Getwd()
	_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"args": os.Args[2:], "stdin": string(input), "cwd": cwd, "env": os.Getenv("ORCH_JOB_SENTINEL")})
	_, _ = io.WriteString(os.Stderr, "separate stderr")
	os.Exit(0)
}

func windowsHelperSpec(t *testing.T, mode string) processSpec {
	t.Helper()
	return processSpec{Context: context.Background(), Executable: os.Args[0], Args: []string{"-test.run=^TestWindowsJobHelper$"}, Directory: t.TempDir(), Environment: append(os.Environ(), "ORCH_JOB_HELPER="+mode)}
}

func awaitWindowsRoot(t *testing.T, p runningProcess) processExitResult {
	t.Helper()
	select {
	case result := <-p.RootExit():
		return result
	case <-time.After(8 * time.Second):
		t.Fatal("root did not exit")
		return processExitResult{}
	}
}

func requireWindowsCleanup(t *testing.T, p runningProcess) processCleanupResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	result := p.WaitForTreeCleanup(ctx)
	if result.Err != nil || !result.Confirmed || !result.Authoritative || result.Scope != "windows_job" {
		t.Fatalf("cleanup = %+v", result)
	}
	return result
}

func TestWindowsJobRootAndProcessSpecification(t *testing.T) {
	spec := windowsHelperSpec(t, "normal")
	spec.Directory = filepath.Join(t.TempDir(), "space & Ω")
	if err := os.Mkdir(spec.Directory, 0700); err != nil {
		t.Fatal(err)
	}
	arguments := []string{"space value", "", `quote"value`, `trailing\`, "$(plain); & Ω"}
	spec.Args = append(spec.Args, arguments...)
	spec.Environment = append(spec.Environment, "ORCH_JOB_SENTINEL=old", "orch_job_sentinel=override Ω")
	spec.Stdin = strings.NewReader("prompt ; $(literal) Ω")
	p, err := newProcessRuntime().Start(spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := p.Close(); err != nil {
			t.Error(err)
		}
	})
	out, err := io.ReadAll(p.Stdout())
	if err != nil {
		t.Fatal(err)
	}
	stderr, err := io.ReadAll(p.Stderr())
	if err != nil {
		t.Fatal(err)
	}
	if result := awaitWindowsRoot(t, p); !result.Succeeded || result.Err != nil {
		t.Fatalf("root = %+v", result)
	}
	requireWindowsCleanup(t, p)
	var got struct {
		Args            []string
		Stdin, Cwd, Env string
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("output %q: %v", out, err)
	}
	if strings.Join(got.Args, "|") != strings.Join(arguments, "|") || got.Stdin != "prompt ; $(literal) Ω" || got.Env != "override Ω" || got.Cwd != spec.Directory || string(stderr) != "separate stderr" {
		t.Fatalf("unexpected process data: %+v stderr=%q", got, stderr)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestWindowsJobContainsDescendantsAndReconcilesInheritedPipes(t *testing.T) {
	spec := windowsHelperSpec(t, "tree")
	release := filepath.Join(t.TempDir(), "release")
	spec.Environment = append(spec.Environment, "ORCH_JOB_RELEASE="+release)
	markers := t.TempDir()
	spec.Environment = append(spec.Environment, "ORCH_JOB_MARKERS="+markers)
	process, err := newProcessRuntime().Start(spec)
	if err != nil {
		t.Fatal(err)
	}
	p := process.(*windowsRunningProcess)
	t.Cleanup(func() { _ = p.TerminateTree(); _ = p.Close() })
	// Accounting is the kernel's containment evidence, never a PID scan.
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		active, err := p.api.active(p.job)
		if err != nil {
			t.Fatal(err)
		}
		if active == 3 {
			break
		}
		select {
		case <-deadline.C:
			t.Fatalf("job never contained three generations; active=%d", active)
		case <-ticker.C:
		}
	}
	// Open only PIDs reported by these controlled children, and establish
	// membership through the kernel API against this exact private job.
	isInJob := windows.NewLazySystemDLL("kernel32.dll").NewProc("IsProcessInJob")
	for _, generation := range []string{"child", "leaf"} {
		data, err := waitForWindowsJobMarker(filepath.Join(markers, generation), 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		pid, err := strconv.Atoi(string(data))
		if err != nil {
			t.Fatal(err)
		}
		handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
		if err != nil {
			t.Fatal(err)
		}
		var member int32
		ok, _, callErr := isInJob.Call(uintptr(handle), uintptr(p.job), uintptr(unsafe.Pointer(&member)))
		if err := windows.CloseHandle(handle); err != nil {
			t.Fatal(err)
		}
		if ok == 0 || member == 0 {
			t.Fatalf("%s job membership=%d error=%v", generation, member, callErr)
		}
	}
	if err := os.WriteFile(release, []byte("release"), 0600); err != nil {
		t.Fatal(err)
	}
	result := awaitWindowsRoot(t, p)
	if !result.Succeeded {
		t.Fatalf("root = %+v", result)
	}
	if active, err := p.api.active(p.job); err != nil || active != 2 {
		t.Fatalf("surviving contained descendants = %d, %v", active, err)
	}
	if err := p.TerminateTree(); err != nil {
		t.Fatal(err)
	}
	requireWindowsCleanup(t, p)
	for _, reader := range []io.Reader{p.Stdout(), p.Stderr()} {
		if _, err := io.ReadAll(reader); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
}

func waitForWindowsJobMarker(path string, timeout time.Duration) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		data, err := os.ReadFile(path)
		if err == nil {
			return data, nil
		}
		// A completed-file rename can briefly conflict with a concurrent open
		// on Windows. Retry only absence and this explicit transient condition.
		if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("read child readiness marker: %w", errors.Join(ctx.Err(), err))
		case <-ticker.C:
		}
	}
}

func TestWindowsJobCancellationAndConcurrentCleanup(t *testing.T) {
	spec := windowsHelperSpec(t, "wait")
	api := nativeWindowsAPI()
	terminate := api.terminateJob
	closeHandle := api.close
	var terminations atomic.Int32
	var mu sync.Mutex
	closes := map[windows.Handle]int{}
	api.terminateJob = func(h windows.Handle, c uint32) error { terminations.Add(1); return terminate(h, c) }
	api.close = func(h windows.Handle) error { mu.Lock(); closes[h]++; mu.Unlock(); return closeHandle(h) }
	p, err := (windowsProcessRuntime{api: api}).Start(spec)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := p.TerminateTree(); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	root := awaitWindowsRoot(t, p)
	if root.Succeeded || !root.HasExitCode || uint32(root.ExitCode) != windowsJobExitCode {
		t.Fatalf("root=%+v", root)
	}
	if result := requireWindowsCleanup(t, p); !result.TerminationRequested {
		t.Fatal("termination not recorded")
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
	if terminations.Load() != 1 {
		t.Fatalf("termination calls=%d", terminations.Load())
	}
	mu.Lock()
	defer mu.Unlock()
	for handle, n := range closes {
		if n != 1 {
			t.Errorf("handle %v closed %d times", handle, n)
		}
	}
}

func TestWindowsJobAccountingLayout(t *testing.T) {
	var value jobAccounting
	if unsafe.Sizeof(value) != 48 || unsafe.Offsetof(value.TotalUserTime) != 0 || unsafe.Offsetof(value.TotalKernelTime) != 8 || unsafe.Offsetof(value.ThisPeriodUserTime) != 16 || unsafe.Offsetof(value.ThisPeriodKernelTime) != 24 || unsafe.Offsetof(value.TotalPageFaultCount) != 32 || unsafe.Offsetof(value.TotalProcesses) != 36 || unsafe.Offsetof(value.ActiveProcesses) != 40 || unsafe.Offsetof(value.TotalTerminatedProcesses) != 44 || unsafe.Alignof(value) != unsafe.Alignof(int64(0)) {
		t.Fatalf("accounting ABI size=%d active offset=%d", unsafe.Sizeof(value), unsafe.Offsetof(value.ActiveProcesses))
	}
}

func TestWindowsJobRejectsInvalidAccountingBufferSize(t *testing.T) {
	for _, returned := range []uint32{0, 40, 49} {
		_, err := queryJobActive(0, func(_ windows.Handle, class int32, _ uintptr, size uint32, result *uint32) error {
			if class != windows.JobObjectBasicAccountingInformation || size != 48 {
				t.Fatalf("class=%d size=%d", class, size)
			}
			*result = returned
			return nil
		})
		if err == nil {
			t.Fatalf("accepted accounting length %d", returned)
		}
	}
}

func TestWindowsJobStartupFailures(t *testing.T) {
	want := errors.New("injected Windows failure")
	for _, stage := range []string{"pipe0", "pipe1", "pipe2", "duplicate", "duplicate1", "duplicate2", "attributes", "handles", "job", "configure", "create", "assign", "resume", "close-thread", "close-inherited"} {
		t.Run(stage, func(t *testing.T) {
			api := nativeWindowsAPI()
			owned := make(map[windows.Handle]string)
			closed := make(map[windows.Handle]int)
			if stage == "duplicate" {
				api.duplicate = func(windows.Handle) (windows.Handle, error) { return 0, want }
			}
			if stage == "attributes" {
				api.attributes = func() (*windows.ProcThreadAttributeListContainer, error) { return nil, want }
			}
			if stage == "handles" {
				api.setHandles = func(*windows.ProcThreadAttributeListContainer, []windows.Handle) error { return want }
			}
			duplicate := api.duplicate
			duplicateCalls := 0
			api.duplicate = func(source windows.Handle) (windows.Handle, error) {
				assertWindowsHandleInheritance(t, source, false)
				index := duplicateCalls
				duplicateCalls++
				if stage == "duplicate"+strconv.Itoa(index) {
					return 0, want
				}
				handle, err := duplicate(source)
				if err == nil {
					assertWindowsHandleInheritance(t, handle, true)
					owned[handle] = "inherited"
				}
				return handle, err
			}
			var files []*os.File
			pipe := api.pipe
			calls := 0
			api.pipe = func() (*os.File, *os.File, error) {
				index := calls
				calls++
				if stage == "pipe"+string(rune('0'+index)) {
					return nil, nil, want
				}
				r, w, e := pipe()
				if e == nil {
					assertWindowsHandleInheritance(t, windows.Handle(r.Fd()), false)
					assertWindowsHandleInheritance(t, windows.Handle(w.Fd()), false)
					files = append(files, r, w)
				}
				return r, w, e
			}
			var pi windows.ProcessInformation
			create := api.create
			api.create = func(a, b, c, d *uint16, s *windows.StartupInfo, out *windows.ProcessInformation) error {
				if stage == "create" {
					return want
				}
				err := create(a, b, c, d, s, out)
				pi = *out
				if err == nil {
					owned[pi.Process] = "process"
					owned[pi.Thread] = "thread"
				}
				return err
			}
			assign := api.assign
			api.assign = func(j, p windows.Handle) error {
				if stage == "assign" {
					return want
				}
				return assign(j, p)
			}
			resume := api.resume
			resumed := false
			api.resume = func(h windows.Handle) (uint32, error) {
				resumed = true
				if stage == "resume" {
					return 0, want
				}
				return resume(h)
			}
			if stage == "job" {
				api.createJob = func() (windows.Handle, error) { return 0, want }
			}
			if stage == "configure" {
				api.configureJob = func(windows.Handle) error { return want }
			}
			createJob := api.createJob
			api.createJob = func() (windows.Handle, error) {
				handle, err := createJob()
				if err == nil {
					owned[handle] = "job"
				}
				return handle, err
			}
			// Check the exact created process has terminated before closing its
			// retained handle. Assignment failure must never resume that thread.
			closeHandle := api.close
			failedClose := false
			api.close = func(h windows.Handle) error {
				if !failedClose && (stage == "close-thread" && owned[h] == "thread" || stage == "close-inherited" && owned[h] == "inherited") {
					// A failed CloseHandle has not released the native handle.
					failedClose = true
					return want
				}
				closed[h]++
				if h == pi.Process && h != 0 {
					status, e := windows.WaitForSingleObject(h, 0)
					if e != nil || status != windows.WAIT_OBJECT_0 {
						t.Errorf("failed-start process remains alive: %d %v", status, e)
					}
				}
				err := closeHandle(h)
				return err
			}
			p, err := (windowsProcessRuntime{api: api}).Start(windowsHelperSpec(t, "wait"))
			if p != nil || !errors.Is(err, want) {
				t.Fatalf("Start=%v,%v", p, err)
			}
			if stage == "assign" && resumed {
				t.Fatal("uncontained process was resumed")
			}
			for handle, kind := range owned {
				if closed[handle] != 1 {
					t.Errorf("%s handle %v closed %d times", kind, handle, closed[handle])
				}
			}
			for _, file := range files {
				if _, e := file.Stat(); !errors.Is(e, os.ErrClosed) && !errors.Is(e, windows.ERROR_INVALID_HANDLE) {
					t.Errorf("descriptor still open: %v", e)
				}
			}
		})
	}
}

func TestWindowsJobCleanupErrors(t *testing.T) {
	want := errors.New("injected job API error")
	for _, stage := range []string{"terminate", "query", "timeout"} {
		t.Run(stage, func(t *testing.T) {
			p, err := newProcessRuntime().Start(windowsHelperSpec(t, "wait"))
			if err != nil {
				t.Fatal(err)
			}
			native := p.(*windowsRunningProcess)
			api := native.api
			if stage == "terminate" {
				native.api.terminateJob = func(windows.Handle, uint32) error { return want }
				if err := p.TerminateTree(); !errors.Is(err, want) {
					t.Fatal(err)
				}
			}
			if stage == "query" {
				native.api.active = func(windows.Handle) (uint32, error) { return 0, want }
			}
			ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
			defer cancel()
			result := p.WaitForTreeCleanup(ctx)
			if result.Confirmed || result.Err == nil {
				t.Fatalf("unexpected cleanup %+v", result)
			}
			if stage == "timeout" && !errors.Is(result.Err, context.DeadlineExceeded) {
				t.Fatalf("cleanup deadline not reported: %v", result.Err)
			}
			if stage == "query" && !errors.Is(result.Err, want) {
				t.Fatal(result.Err)
			}
			if stage == "terminate" {
				awaitWindowsRoot(t, p)
				if !errors.Is(result.Err, ErrTreeCleanupUnconfirmed) {
					t.Fatal(result.Err)
				}
				if err := p.Close(); err != nil {
					t.Fatal(err)
				}
				return
			}
			// Restore real operations and explicitly terminate the owned job even
			// when the injected failure consumed the shared termination operation.
			native.api.active = api.active
			native.api.terminateJob = api.terminateJob
			if err := api.terminateJob(native.job, windowsJobExitCode); err != nil {
				t.Fatal(err)
			}
			awaitWindowsRoot(t, p)
			requireWindowsCleanup(t, p)
			if err := p.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestWindowsJobWaitAndExitCodeFailures(t *testing.T) {
	want := errors.New("injected root observation error")
	for _, stage := range []string{"wait", "exit-code"} {
		t.Run(stage, func(t *testing.T) {
			api := nativeWindowsAPI()
			if stage == "wait" {
				api.wait = func(windows.Handle, uint32) (uint32, error) { return windows.WAIT_FAILED, want }
			}
			if stage == "exit-code" {
				api.exitCode = func(windows.Handle, *uint32) error { return want }
			}
			spec := windowsHelperSpec(t, "normal")
			p, err := (windowsProcessRuntime{api: api}).Start(spec)
			if err != nil {
				t.Fatal(err)
			}
			root := awaitWindowsRoot(t, p)
			if root.Succeeded || !errors.Is(root.Err, want) {
				t.Fatalf("root=%+v", root)
			}
			if err := p.TerminateTree(); err != nil {
				t.Fatal(err)
			}
			requireWindowsCleanup(t, p)
			if err := p.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestWindowsJobStartupAggregatesCleanupErrors(t *testing.T) {
	assignment := errors.New("assignment denied")
	cleanup := errors.New("cleanup diagnostic")
	api := nativeWindowsAPI()
	api.assign = func(windows.Handle, windows.Handle) error { return assignment }
	kill := api.terminateProcess
	api.terminateProcess = func(h windows.Handle, code uint32) error { return errors.Join(kill(h, code), cleanup) }
	p, err := (windowsProcessRuntime{api: api}).Start(windowsHelperSpec(t, "wait"))
	if p != nil || !errors.Is(err, assignment) || !errors.Is(err, cleanup) {
		t.Fatalf("Start=%v %v", p, err)
	}
}

func TestWindowsJobClosePreservesHandleErrors(t *testing.T) {
	want := errors.New("close diagnostic")
	api := nativeWindowsAPI()
	closeHandle := api.close
	var job windows.Handle
	createJob := api.createJob
	api.createJob = func() (windows.Handle, error) { h, e := createJob(); job = h; return h, e }
	failedClose := false
	api.close = func(h windows.Handle) error {
		if h == job && !failedClose {
			failedClose = true
			return want
		}
		return closeHandle(h)
	}
	p, err := (windowsProcessRuntime{api: api}).Start(windowsHelperSpec(t, "normal"))
	if err != nil {
		t.Fatal(err)
	}
	awaitWindowsRoot(t, p)
	requireWindowsCleanup(t, p)
	if err := p.Close(); !errors.Is(err, want) {
		t.Fatal(err)
	}
	if err := p.Close(); !errors.Is(err, want) {
		t.Fatal(err)
	}
}

func TestWindowsJobEarlyCloseUsesContainmentFallback(t *testing.T) {
	p, err := newProcessRuntime().Start(windowsHelperSpec(t, "wait"))
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Close(); !errors.Is(err, ErrTreeCleanupUnconfirmed) {
		t.Fatalf("early Close=%v", err)
	}
	root := awaitWindowsRoot(t, p)
	if !root.HasExitCode || root.Err != nil && !errors.Is(root.Err, ErrExited) {
		t.Fatalf("root was not observed exiting after kill-on-close: %+v", root)
	}
	if result := p.WaitForTreeCleanup(context.Background()); result.Confirmed || !errors.Is(result.Err, ErrTreeCleanupUnconfirmed) {
		t.Fatalf("closed job incorrectly confirmed: %+v", result)
	}
}

func TestWindowsJobCleanupDeadlineRemainsUnconfirmedAfterFallback(t *testing.T) {
	spec := windowsHelperSpec(t, "wait")
	markers := t.TempDir()
	spec.Environment = append(spec.Environment, "ORCH_JOB_MARKERS="+markers)
	p, err := newProcessRuntime().Start(spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	if _, err := waitForFile(filepath.Join(markers, "wait"), 5*time.Second); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	result := p.WaitForTreeCleanup(ctx)
	if result.Confirmed || !errors.Is(result.Err, context.DeadlineExceeded) || !errors.Is(result.Err, ErrTreeCleanupUnconfirmed) {
		t.Fatalf("cleanup=%+v", result)
	}
	if err := p.Close(); !errors.Is(err, ErrTreeCleanupUnconfirmed) {
		t.Fatalf("fallback close=%v", err)
	}
	if root := awaitWindowsRoot(t, p); !root.HasExitCode {
		t.Fatalf("root not reaped: %+v", root)
	}
	if after := p.WaitForTreeCleanup(context.Background()); after.Confirmed {
		t.Fatalf("closed job fabricated confirmation: %+v", after)
	}
}

func windowsHandleFlags(handle windows.Handle) (uint32, error) {
	var flags uint32
	var pinned runtime.Pinner
	pinned.Pin(&flags)
	defer pinned.Unpin()
	getInfo := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetHandleInformation")
	ok, _, err := getInfo.Call(uintptr(handle), uintptr(unsafe.Pointer(&flags)))
	if ok == 0 {
		return 0, err
	}
	return flags, nil
}

func assertWindowsHandleInheritance(t *testing.T, handle windows.Handle, want bool) {
	t.Helper()
	flags, err := windowsHandleFlags(handle)
	if err != nil {
		t.Fatal(err)
	}
	if got := flags&windows.HANDLE_FLAG_INHERIT != 0; got != want {
		t.Fatalf("handle %v flags=%d inheritable=%v want=%v", handle, flags, got, want)
	}
}

func TestWindowsJobHandleInheritanceFlags(t *testing.T) {
	api := nativeWindowsAPI()
	pipe := api.pipe
	var bases []*os.File
	api.pipe = func() (*os.File, *os.File, error) {
		read, write, err := pipe()
		if err == nil {
			assertWindowsHandleInheritance(t, windows.Handle(read.Fd()), false)
			assertWindowsHandleInheritance(t, windows.Handle(write.Fd()), false)
			bases = append(bases, read, write)
		}
		return read, write, err
	}
	duplicate := api.duplicate
	var duplicates []windows.Handle
	api.duplicate = func(source windows.Handle) (windows.Handle, error) {
		assertWindowsHandleInheritance(t, source, false)
		handle, err := duplicate(source)
		if err == nil {
			assertWindowsHandleInheritance(t, handle, true)
			duplicates = append(duplicates, handle)
		}
		return handle, err
	}
	setHandles := api.setHandles
	api.setHandles = func(list *windows.ProcThreadAttributeListContainer, handles []windows.Handle) error {
		if len(handles) != 3 || len(duplicates) != 3 {
			t.Fatalf("handle list=%v duplicates=%v", handles, duplicates)
		}
		for i, handle := range handles {
			if handle != duplicates[i] {
				t.Fatalf("unexpected child handle %v at %d", handle, i)
			}
			assertWindowsHandleInheritance(t, handle, true)
		}
		return setHandles(list, handles)
	}
	closeHandle := api.close
	closed := make(map[windows.Handle]int)
	api.close = func(handle windows.Handle) error { closed[handle]++; return closeHandle(handle) }
	// The helper reads stdin until EOF. Hold the source open so every retained
	// parent handle can be inspected before the writer or root can close it.
	input, writer := io.Pipe()
	t.Cleanup(func() { _ = writer.Close(); _ = input.Close() })
	spec := windowsHelperSpec(t, "normal")
	spec.Stdin = input
	process, err := (windowsProcessRuntime{api: api}).Start(spec)
	if err != nil {
		t.Fatal(err)
	}
	p := process.(*windowsRunningProcess)
	rootRead := false
	t.Cleanup(func() {
		if !rootRead {
			_ = p.TerminateTree()
			awaitWindowsRoot(t, p)
		}
		if err := p.Close(); err != nil {
			t.Error(err)
		}
	})
	for name, handle := range map[string]windows.Handle{"stdout": windows.Handle(p.stdout.Fd()), "stderr": windows.Handle(p.stderr.Fd()), "stdin": windows.Handle(p.stdin.Fd()), "job": p.job, "process": p.process} {
		assertWindowsHandleInheritance(t, handle, false)
		t.Logf("retained %s handle %v: inheritance disabled", name, handle)
	}
	for _, handle := range duplicates {
		if closed[handle] != 1 {
			t.Fatalf("temporary duplicate %v closed %d times", handle, closed[handle])
		}
	}
	if _, err := io.WriteString(writer, "inheritance-safe prompt"); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	output, err := io.ReadAll(p.Stdout())
	if err != nil {
		t.Fatal(err)
	}
	stderr, err := io.ReadAll(p.Stderr())
	if err != nil {
		t.Fatal(err)
	}
	root := awaitWindowsRoot(t, p)
	rootRead = true
	if !root.Succeeded || !strings.Contains(string(output), "inheritance-safe prompt") || string(stderr) != "separate stderr" {
		t.Fatalf("root=%+v output=%s stderr=%s", root, output, stderr)
	}
	requireWindowsCleanup(t, p)
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	for _, file := range bases {
		if _, err := file.Stat(); !errors.Is(err, os.ErrClosed) && !errors.Is(err, windows.ERROR_INVALID_HANDLE) {
			t.Errorf("base pipe still open: %v", err)
		}
	}
	for handle, count := range closed {
		if count != 1 {
			t.Errorf("handle %v closed %d times", handle, count)
		}
	}
}

//go:noinline
func growWindowsAccountingStack(depth int) {
	var frame [4096]byte
	frame[depth%len(frame)] = byte(depth)
	if depth > 0 {
		growWindowsAccountingStack(depth - 1)
	}
	runtime.KeepAlive(&frame)
}

func TestWindowsJobAccountingRemainsAuthoritativeAcrossStackGrowth(t *testing.T) {
	api := nativeWindowsAPI()
	api.active = func(job windows.Handle) (uint32, error) {
		return queryJobActive(job, func(handle windows.Handle, class int32, buffer uintptr, size uint32, returned *uint32) error {
			// Grow the stack after the production query converted its pinned
			// buffer address, then perform the actual kernel query at that address.
			growWindowsAccountingStack(400)
			return windows.QueryInformationJobObject(handle, class, buffer, size, returned)
		})
	}
	process, err := (windowsProcessRuntime{api: api}).Start(windowsHelperSpec(t, "wait"))
	if err != nil {
		t.Fatal(err)
	}
	p := process.(*windowsRunningProcess)
	rootRead := false
	t.Cleanup(func() {
		if !rootRead {
			if err := windows.TerminateJobObject(p.job, windowsJobExitCode); err != nil {
				t.Error(err)
			}
			awaitWindowsRoot(t, p)
		}
		if err := p.Close(); err != nil {
			t.Error(err)
		}
	})
	directCount := func() uint32 {
		var info jobAccounting
		var returned uint32
		var pinned runtime.Pinner
		pinned.Pin(&info)
		pinned.Pin(&returned)
		defer pinned.Unpin()
		if err := windows.QueryInformationJobObject(p.job, windows.JobObjectBasicAccountingInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)), &returned); err != nil {
			t.Fatal(err)
		}
		if returned != uint32(unsafe.Sizeof(info)) {
			t.Fatalf("direct accounting size=%d", returned)
		}
		return info.ActiveProcesses
	}
	before := directCount()
	if before != 1 {
		t.Fatalf("kernel active before query=%d want 1", before)
	}
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	result := p.WaitForTreeCleanup(ctx)
	after := directCount()
	t.Logf("live query: kernel before=%d after=%d confirmed=%v err=%v", before, after, result.Confirmed, result.Err)
	if after != 1 || result.Confirmed || !errors.Is(result.Err, context.DeadlineExceeded) {
		t.Fatalf("live job query: result=%+v kernel active=%d", result, after)
	}
	if active, err := p.api.active(p.job); err != nil || active != 1 {
		t.Fatalf("stack-growth query active=%d err=%v", active, err)
	}
	if err := p.TerminateTree(); err != nil {
		t.Fatal(err)
	}
	root := awaitWindowsRoot(t, p)
	rootRead = true
	if root.Succeeded {
		t.Fatalf("root unexpectedly succeeded: %+v", root)
	}
	result = requireWindowsCleanup(t, p)
	zero := directCount()
	t.Logf("terminated query: kernel active=%d confirmed=%v err=%v", zero, result.Confirmed, result.Err)
	if zero != 0 {
		t.Fatalf("confirmed cleanup with kernel active=%d", zero)
	}
}

func waitForFile(path string, timeout time.Duration) ([]byte, error) {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		data, err := os.ReadFile(path)
		if err == nil {
			return data, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		select {
		case <-ticker.C:
		case <-deadline.C:
			return nil, fmt.Errorf("timed out waiting for %s", path)
		}
	}
}

type fakeChildMarker struct {
	Nonce          string    `json:"nonce"`
	PID            int       `json:"pid"`
	ExecutablePath string    `json:"executable_path"`
	ParentPID      int       `json:"parent_pid"`
	StartedAtUTC   time.Time `json:"started_at_utc"`
}

type windowsProcessIdentity struct {
	ProcessID       int       `json:"process_id"`
	ParentProcessID int       `json:"parent_process_id"`
	Name            string    `json:"name"`
	ExecutablePath  string    `json:"executable_path"`
	CommandLine     string    `json:"command_line"`
	CreationTimeUTC time.Time `json:"-"`
}

var errWindowsProcessNotFound = errors.New("Windows process not found")
