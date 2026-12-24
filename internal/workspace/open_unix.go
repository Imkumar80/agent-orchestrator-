//go:build unix

package workspace

import (
	"os"
	"syscall"
)

// Nonblocking prevents a concurrent replacement by a FIFO from trapping Open.
// The caller still validates the opened descriptor's type before reading.
func openEntry(root *os.Root, path string) (*os.File, error) {
	return root.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
}
