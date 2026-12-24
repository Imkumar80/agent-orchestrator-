package codex

import (
	"context"
	"io"
	"os"
	"os/exec"
	"runtime"
	"testing"
	"time"
)

func TestSharedRuntimePreservesNativeProviderExitError(t *testing.T) {
	t.Setenv("CODEX_FAKE_PROCESS", "1")
	t.Setenv("CODEX_FAKE_MODE", "nonzero")
	p, err := (helperProcessRuntime{base: newProcessRuntime()}).Start(processSpec{Context: context.Background(), Executable: os.Args[0], Directory: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	go func() { _, _ = io.Copy(io.Discard, p.Stdout()) }()
	go func() { _, _ = io.Copy(io.Discard, p.Stderr()) }()
	select {
	case out := <-p.RootExit():
		if out.Succeeded || !out.HasExitCode || out.ExitCode != 7 {
			t.Fatalf("root=%+v", out)
		}
		if runtime.GOOS == "windows" {
			err, ok := out.Err.(*ProcessError)
			if !ok || err.ExitCode != 7 || err.Cause != nil {
				t.Fatalf("Windows root error=%#v", out.Err)
			}
		} else if _, ok := out.Err.(*exec.ExitError); !ok {
			t.Fatalf("Unix root error type changed: %T", out.Err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("root exit blocked")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if cleanup := p.WaitForTreeCleanup(ctx); cleanup.Err != nil {
		t.Fatal(cleanup.Err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
}
