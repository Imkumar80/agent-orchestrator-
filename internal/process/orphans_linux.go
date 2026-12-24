package process

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
)

// StopMarked ends processes whose environment holds one of the NAME=value
// entries and returns how many it found. It inspects the running processes, so
// it neither trusts stored PIDs nor stops a process that reused one.
func StopMarked(entries []string) int {
	found := marked(entries)
	if len(found) == 0 {
		return 0
	}
	for _, pid := range found {
		_ = syscall.Kill(pid, syscall.SIGTERM)
	}
	for deadline := time.Now().Add(time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if len(marked(entries)) == 0 {
			return len(found)
		}
	}
	for _, pid := range marked(entries) {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
	return len(found)
}

func marked(entries []string) []int {
	wanted := make(map[string]bool, len(entries))
	for _, entry := range entries {
		wanted[entry] = true
	}
	files, _ := filepath.Glob("/proc/[0-9]*/environ")
	var result []int
	for _, file := range files {
		pid, err := strconv.Atoi(filepath.Base(filepath.Dir(file)))
		if err != nil || pid == os.Getpid() {
			continue
		}
		data, err := os.ReadFile(file) // Fails for other users' processes.
		if err != nil {
			continue
		}
		for _, value := range bytes.Split(data, []byte{0}) {
			if wanted[string(value)] {
				result = append(result, pid)
				break
			}
		}
	}
	return result
}
