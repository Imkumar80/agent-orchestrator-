//go:build windows

package process

import (
	"errors"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestAuditStartupFailedCloseRetainsOwnership(t *testing.T) {
	for _, kind := range []string{"thread", "child-duplicate"} {
		t.Run(kind, func(t *testing.T) {
			api := nativeWindowsAPI()
			create := api.create
			duplicate := api.duplicate
			var target windows.Handle
			api.create = func(a, b, c, d *uint16, s *windows.StartupInfo, pi *windows.ProcessInformation) error {
				err := create(a, b, c, d, s, pi)
				if kind == "thread" {
					target = pi.Thread
				}
				return err
			}
			api.duplicate = func(h windows.Handle) (windows.Handle, error) {
				child, err := duplicate(h)
				if kind == "child-duplicate" && err == nil {
					target = child
				}
				return child, err
			}
			want := errors.New("simulated close failure without releasing native handle")
			closeNative := api.close
			failed, closed := false, false
			api.close = func(h windows.Handle) error {
				if h == target && !failed {
					failed = true
					return want
				}
				err := closeNative(h)
				if h == target && err == nil {
					closed = true
				}
				return err
			}
			p, err := (windowsProcessRuntime{api: api}).Start(windowsHelperSpec(t, "wait"))
			if p != nil || !errors.Is(err, want) {
				t.Fatalf("Start=%v,%v", p, err)
			}
			if !closed {
				_, flagErr := windowsHandleFlags(target)
				if err := windows.CloseHandle(target); err != nil {
					t.Fatal(err)
				}
				t.Fatalf("startup failure leaked %s handle; handle inspection error=%v", kind, flagErr)
			}
		})
	}
}

func TestAuditWindowsPipeCloseInterruptsPendingWrite(t *testing.T) {
	read, write, err := newWindowsPipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = read.Close(); _ = write.Close() })
	done := make(chan error, 1)
	go func() { _, err := write.Write(make([]byte, 4<<20)); done <- err }()
	peek := windows.NewLazySystemDLL("kernel32.dll").NewProc("PeekNamedPipe")
	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		var available uint32
		// Typed syscall wrapper below keeps the buffer pointer live for this call.
		available, err = auditAvailablePipeBytes(peek, windows.Handle(read.Fd()))
		if err != nil {
			t.Fatal(err)
		}
		if available > 0 {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("write unexpectedly finished before pipe was filled: %v", err)
		case <-deadline.C:
			t.Fatal("pipe never filled")
		case <-ticker.C:
		}
	}
	closed := make(chan error, 1)
	go func() { closed <- write.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("Close did not interrupt pending pipe write")
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("blocked write unexpectedly succeeded")
		}
	case <-time.After(time.Second):
		t.Fatal("writer leaked")
	}
}

// Keep unsafe native address conversion inside a direct syscall call, matching
// the pinned-buffer discipline used by the production accounting query.
func auditAvailablePipeBytes(proc *windows.LazyProc, h windows.Handle) (uint32, error) {
	var available uint32
	var pin runtime.Pinner
	pin.Pin(&available)
	defer pin.Unpin()
	ok, _, err := proc.Call(uintptr(h), 0, 0, 0, uintptr(unsafe.Pointer(&available)), 0)
	if ok == 0 {
		return 0, err
	}
	return available, nil
}

func TestAuditFallbackCloseFailureDoesNotAbandonOwnedJob(t *testing.T) {
	api := nativeWindowsAPI()
	nativeClose := api.close
	nativeTerminate := api.terminateJob
	want := errors.New("injected termination and first job-close failure")
	p, err := (windowsProcessRuntime{api: api}).Start(windowsHelperSpec(t, "wait"))
	if err != nil {
		t.Fatal(err)
	}
	native := p.(*windowsRunningProcess)
	job := native.job
	var failed, closed atomic.Bool
	native.api.terminateJob = func(windows.Handle, uint32) error { return want }
	native.api.close = func(h windows.Handle) error {
		if h == job && !failed.Swap(true) {
			return want
		}
		err := nativeClose(h)
		if h == job && err == nil {
			closed.Store(true)
		}
		return err
	}
	t.Cleanup(func() {
		if !closed.Load() {
			_ = nativeTerminate(job, windowsJobExitCode)
			if err := nativeClose(job); err != nil {
				t.Error(err)
			}
		}
		awaitWindowsRoot(t, p)
		_ = p.Close()
	})
	if err := p.TerminateTree(); !errors.Is(err, want) {
		t.Fatal(err)
	}
	if err := p.Close(); !errors.Is(err, ErrTreeCleanupUnconfirmed) {
		t.Fatalf("Close=%v", err)
	}
	if !closed.Load() {
		active, err := api.active(job)
		t.Logf("kernel active processes after failed fallback and Close: %d; query error: %v", active, err)
		if err != nil || active != 1 {
			t.Fatalf("unexpected live-job evidence active=%d err=%v", active, err)
		}
		t.Fatal("Close abandoned a still-owned job after failed kill-on-close fallback; root remains alive")
	}
}

func TestAuditRootHandleCloseFailureCanBeRetried(t *testing.T) {
	p, err := newProcessRuntime().Start(windowsHelperSpec(t, "normal"))
	if err != nil {
		t.Fatal(err)
	}
	native := p.(*windowsRunningProcess)
	awaitWindowsRoot(t, p)
	requireWindowsCleanup(t, p)
	handle := native.process
	nativeClose := native.api.close
	var failed, closed bool
	want := errors.New("injected first process-handle close failure")
	native.api.close = func(h windows.Handle) error {
		if h == handle && !failed {
			failed = true
			return want
		}
		err := nativeClose(h)
		if h == handle && err == nil {
			closed = true
		}
		return err
	}
	t.Cleanup(func() {
		if !closed {
			if err := nativeClose(handle); err != nil {
				t.Error(err)
			}
		}
	})
	if err := p.Close(); !errors.Is(err, want) {
		t.Fatal(err)
	}
	if err := p.Close(); !errors.Is(err, want) {
		t.Fatal(err)
	}
	if !closed {
		t.Fatal("repeated Close did not release retained root handle after first close failed")
	}
}

func TestAuditProtectedJobNativeCloseFailureCanBeRetried(t *testing.T) {
	// Real CloseHandle failure, not a mocked close result. Microsoft documents
	// HANDLE_FLAG_PROTECT_FROM_CLOSE (0x2) as preventing CloseHandle release.
	const protect uint32 = 2
	api := nativeWindowsAPI()
	nativeClose := api.close
	var job windows.Handle
	var actuallyClosed atomic.Bool
	createJob := api.createJob
	api.createJob = func() (windows.Handle, error) { h, err := createJob(); job = h; return h, err }
	api.close = func(h windows.Handle) error {
		err := nativeClose(h)
		if h == job && err == nil {
			actuallyClosed.Store(true)
		}
		return err
	}
	p, err := (windowsProcessRuntime{api: api}).Start(windowsHelperSpec(t, "wait"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if !actuallyClosed.Load() {
			_ = windows.SetHandleInformation(job, protect, 0)
			_ = windows.TerminateJobObject(job, windowsJobExitCode)
			if err := nativeClose(job); err != nil {
				t.Error(err)
			}
		}
		awaitWindowsRoot(t, p)
		_ = p.Close()
	})
	if err := windows.SetHandleInformation(job, protect, protect); err != nil {
		t.Fatal(err)
	}
	if err := p.Close(); err == nil {
		t.Fatal("protected handle Close unexpectedly succeeded")
	}
	active, err := api.active(job)
	if err != nil || active != 1 {
		t.Fatalf("protected live job active=%d err=%v", active, err)
	}
	t.Logf("real protected CloseHandle left active=%d processes, with error reported", active)
	if err := windows.SetHandleInformation(job, protect, 0); err != nil {
		t.Fatal(err)
	}
	// Historical errors remain observable even after the retry releases it.
	if err := p.Close(); err == nil {
		t.Fatal("previous close error was lost")
	}
	if !actuallyClosed.Load() {
		t.Fatal("repeated Close abandoned the now-unprotected owned job")
	}
}
