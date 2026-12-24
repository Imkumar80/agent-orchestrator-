//go:build linux

package workspace

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestInspectRejectsFIFOWithoutBlocking(t *testing.T) {
	root := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(root, "pipe"), 0600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := Inspect(root, "pipe"); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("FIFO accepted as file output")
		}
	case <-time.After(time.Second):
		t.Fatal("special-file preview blocked before rejecting FIFO")
	}
}
