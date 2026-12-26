//go:build !windows

package cli

import (
	"os/exec"
	"syscall"
)

// stopTreeOnCancel makes cancellation also stop the programs that the command started.
func stopTreeOnCancel(command *exec.Cmd) {
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	command.Cancel = func() error { return syscall.Kill(-command.Process.Pid, syscall.SIGKILL) }
}
