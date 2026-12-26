package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestRunHangHelper is a test command that starts another program. With
// RUN_HANG_HELPER=wait it never ends; with "leave" it passes and leaves the
// other program running. That program keeps adding to RUN_HANG_FILE
// until it finds, and removes, a file of that name ending in ".stop".
func TestRunHangHelper(t *testing.T) {
	mode := os.Getenv("RUN_HANG_HELPER")
	if mode == "" {
		return
	}
	if mode == "child" {
		for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			if os.Remove(os.Getenv("RUN_HANG_FILE")+".stop") == nil {
				break
			}
			file, err := os.OpenFile(os.Getenv("RUN_HANG_FILE"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
			if err == nil {
				_, _ = file.WriteString(".")
				_ = file.Close()
			}
		}
		os.Exit(0)
	}
	child := exec.Command(os.Args[0], "-test.run=^TestRunHangHelper$")
	child.Dir = os.TempDir() // Do not hold the worktree open.
	child.Env = append(os.Environ(), "RUN_HANG_HELPER=child")
	child.Stdout, child.Stderr = os.Stdout, os.Stderr
	if err := child.Start(); err != nil {
		os.Exit(2)
	}
	if mode == "wait" {
		_ = child.Wait()
	}
	os.Exit(0)
}

func TestRunStopsTestCommandAtTimeout(t *testing.T) {
	repo := runTestRepository(t)
	beat := filepath.Join(t.TempDir(), "beat")
	t.Setenv("RUN_HANG_HELPER", "wait")
	t.Setenv("RUN_HANG_FILE", beat)
	start := time.Now()
	// One scripted attempt: a retry would fail the test.
	out, record, _, err := runAttempts(t, repo, []fakeAttempt{{write: "fixed"}}, []string{os.Args[0], "-test.run=^TestRunHangHelper$"}, "--test-timeout", "3s")
	if err == nil || !strings.Contains(err.Error(), "did not finish within 3s") || !strings.Contains(out, "NOT PASSED") {
		t.Fatalf("error = %v\n%s", err, out)
	}
	if took := time.Since(start); took > 15*time.Second {
		t.Errorf("run took %s", took)
	}
	if record.Passed || len(record.AttemptResults) != 1 || record.AttemptResults[0].Verification != "not_run" {
		t.Errorf("record = %+v", record)
	}
	before, err := os.Stat(beat)
	if err != nil {
		t.Fatalf("the child program never started: %v", err)
	}
	time.Sleep(500 * time.Millisecond)
	if after, err := os.Stat(beat); err != nil || after.Size() != before.Size() {
		t.Errorf("the child program is still running (%v)", err)
	}
}

func TestRunPassesWhenTestsLeaveAProgramRunning(t *testing.T) {
	repo := runTestRepository(t)
	t.Setenv("RUN_HANG_HELPER", "leave")
	beat := filepath.Join(t.TempDir(), "beat")
	t.Setenv("RUN_HANG_FILE", beat)
	t.Cleanup(func() {
		writeFile(t, beat+".stop", "")
		for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			if _, err := os.Stat(beat + ".stop"); os.IsNotExist(err) {
				return
			}
		}
		t.Error("the program left running did not stop")
	})
	previous := testOutputGrace
	testOutputGrace = 500 * time.Millisecond
	t.Cleanup(func() { testOutputGrace = previous })
	start := time.Now()
	_, record, _, err := runAttempts(t, repo, []fakeAttempt{{write: "fixed"}}, []string{os.Args[0], "-test.run=^TestRunHangHelper$"})
	if err != nil || !record.Passed {
		t.Fatalf("error = %v, record = %+v", err, record)
	}
	if took := time.Since(start); took > 15*time.Second {
		t.Errorf("run waited %s for the program left running", took)
	}
}

func TestDropProgressKeepsLastState(t *testing.T) {
	for text, want := range map[string]string{
		"10%\r50%\r100%\nFAIL x\n": "100%\nFAIL x\n",
		"10%\r100%\r\nok\r\n":      "100%\nok\n",
		"plain\n\nlines":           "plain\n\nlines",
	} {
		if got := dropProgress(text); got != want {
			t.Errorf("dropProgress(%q) = %q, want %q", text, got, want)
		}
	}
}
