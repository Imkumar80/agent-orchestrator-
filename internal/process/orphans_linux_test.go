package process

import (
	"os/exec"
	"testing"
	"time"
)

func TestStopMarkedEndsOnlyMarkedProcesses(t *testing.T) {
	start := func(marker, script string) (*exec.Cmd, chan error) {
		cmd := exec.Command("/bin/sh", "-c", script)
		cmd.Env = []string{"PATH=/usr/bin:/bin", marker}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		return cmd, done
	}
	_, polite := start("MARK=one", "sleep 60; true")
	_, stubborn := start("MARK=one", "trap '' TERM; while :; do sleep 0.1; done")
	other, unrelated := start("MARK=one-more", "sleep 60; true")
	defer func() { _ = other.Process.Kill(); <-unrelated }()
	time.Sleep(200 * time.Millisecond)

	if count := StopMarked([]string{"MARK=one"}); count < 2 {
		t.Errorf("found %d processes", count)
	}
	for name, done := range map[string]chan error{"polite": polite, "stubborn": stubborn} {
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Errorf("the %s process survived", name)
		}
	}
	select {
	case <-unrelated:
		t.Error("an unrelated process was stopped")
	default:
	}
}
