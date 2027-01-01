package process

import (
	"errors"
	"syscall"
)

// SystemReason is the operating system's reason why a process could not start.
// It leaves out the rest of err, which may contain the program's path.
func SystemReason(err error) string {
	var number syscall.Errno
	if errors.As(err, &number) {
		return number.Error()
	}
	return "unknown system error"
}
