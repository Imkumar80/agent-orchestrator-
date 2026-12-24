//go:build aix || darwin || dragonfly || freebsd || linux || netbsd || openbsd || solaris

package process

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func TestUnixProcessRuntimeStartupFailureClosesPipes(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "not-present-"+strconv.FormatInt(time.Now().UnixNano(), 10))
	var opened []*os.File
	runtime := unixProcessRuntime{pipe: func() (*os.File, *os.File, error) {
		read, write, err := os.Pipe()
		if err == nil {
			opened = append(opened, read, write)
		}
		return read, write, err
	}}
	if process, err := runtime.Start(processSpec{Context: context.Background(), Executable: missing}); err == nil || process != nil {
		t.Fatalf("Start() = (%v, %v), want startup error and no process", process, err)
	}
	if len(opened) != 4 {
		t.Fatalf("opened pipe descriptors = %d, want 4", len(opened))
	}
	for i, file := range opened {
		if _, err := file.Stat(); !errors.Is(err, os.ErrClosed) {
			t.Errorf("descriptor %d Stat() error = %v, want os.ErrClosed", i, err)
		}
	}
}

func TestUnixProcessRuntimeSecondPipeFailureClosesFirstPipe(t *testing.T) {
	var opened []*os.File
	calls := 0
	wantErr := errors.New("injected second-pipe failure")
	runtime := unixProcessRuntime{pipe: func() (*os.File, *os.File, error) {
		calls++
		if calls == 2 {
			return nil, nil, wantErr
		}
		read, write, err := os.Pipe()
		if err == nil {
			opened = append(opened, read, write)
		}
		return read, write, err
	}}
	if process, err := runtime.Start(processSpec{Context: context.Background(), Executable: os.Args[0]}); !errors.Is(err, wantErr) || process != nil {
		t.Fatalf("Start() = (%v, %v), want injected error and no process", process, err)
	}
	if calls != 2 || len(opened) != 2 {
		t.Fatalf("pipe calls=%d descriptors=%d, want 2 and 2", calls, len(opened))
	}
	for i, file := range opened {
		if _, err := file.Stat(); !errors.Is(err, os.ErrClosed) {
			t.Errorf("first-pipe descriptor %d Stat() error = %v, want os.ErrClosed", i, err)
		}
	}
}
