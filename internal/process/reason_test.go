package process

import (
	"errors"
	"fmt"
	"os"
	"syscall"
	"testing"
)

func TestSystemReasonLeavesOutThePath(t *testing.T) {
	err := fmt.Errorf("start process: %w", &os.PathError{Op: "fork/exec", Path: "/private/agent", Err: syscall.ENOENT})
	if got := SystemReason(err); got != syscall.ENOENT.Error() {
		t.Errorf("reason = %q", got)
	}
	if got := SystemReason(errors.New("cannot start /private/agent")); got != "unknown system error" {
		t.Errorf("reason = %q", got)
	}
}
