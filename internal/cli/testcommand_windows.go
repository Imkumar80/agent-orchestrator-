package cli

import (
	"os/exec"
	"strconv"
)

// stopTreeOnCancel makes cancellation also stop the programs that the command started.
func stopTreeOnCancel(command *exec.Cmd) {
	command.Cancel = func() error {
		_ = exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(command.Process.Pid)).Run()
		return command.Process.Kill() // In case taskkill could not run.
	}
}
