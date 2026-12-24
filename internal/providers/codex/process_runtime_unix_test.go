//go:build aix || darwin || dragonfly || freebsd || linux || netbsd || openbsd || solaris

package codex

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
)

func TestUnixRootExitReconcilesDescendantHoldingOutputPipes(t *testing.T) {
	for _, test := range []struct {
		name       string
		rootExit   string
		wantEvent  domain.AgentEventType
		wantFailed bool
	}{
		{name: "successful root", rootExit: "0", wantEvent: EventProcessComplete},
		{name: "unsuccessful root", rootExit: "7", wantEvent: EventProcessFailed, wantFailed: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			markerPath := filepath.Join(t.TempDir(), "descendant.json")
			t.Setenv("CODEX_FAKE_MODE", "spawn-child-exit-root")
			t.Setenv("CODEX_FAKE_CHILD_PROCESS", "")
			t.Setenv("CODEX_FAKE_CHILD_MARKER_FILE", markerPath)
			t.Setenv("CODEX_FAKE_CHILD_NONCE", "root-exit-pipe-regression")
			t.Setenv("CODEX_FAKE_ROOT_EXIT_CODE", test.rootExit)

			provider := newFakeProvider(t, Config{ExecutablePath: os.Args[0]})
			provider.runtime = helperProcessRuntime{base: newProcessRuntime()}
			ref := startFake(t, provider, "root-exit-pipe-"+test.rootExit)
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
				defer cancel()
				if err := provider.Close(ctx, ref); err != nil && !errors.Is(err, ErrUnknownSession) && !errors.Is(err, ErrProcessFailed) {
					t.Errorf("close process after test: %v", err)
				}
			})

			stream, err := provider.Subscribe(context.Background(), ref)
			if err != nil {
				t.Fatal(err)
			}
			waitCtx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
			waitErr := provider.Wait(waitCtx, ref)
			cancel()
			if test.wantFailed {
				if !errors.Is(waitErr, ErrProcessFailed) {
					t.Fatalf("Wait() error = %v, want ErrProcessFailed", waitErr)
				}
			} else if waitErr != nil {
				t.Fatalf("Wait() error = %v, want success", waitErr)
			}

			markerData, err := waitForFile(markerPath, time.Second)
			if err != nil {
				t.Fatalf("read descendant readiness marker: %v", err)
			}
			var marker fakeChildMarker
			if err := json.Unmarshal(markerData, &marker); err != nil || marker.PID <= 0 {
				t.Fatalf("invalid descendant marker %#v: %v", marker, err)
			}
			var terminal *domain.AgentEvent
			for event := range stream {
				if event.Terminal {
					copy := event
					terminal = &copy
				}
			}
			if terminal == nil || terminal.Type != test.wantEvent {
				t.Fatalf("terminal event = %#v, want %q", terminal, test.wantEvent)
			}
			var payload struct {
				Cleanup struct {
					Confirmed       bool   `json:"confirmed"`
					Authoritative   bool   `json:"authoritative"`
					OutputTruncated bool   `json:"output_truncated"`
					Scope           string `json:"scope"`
				} `json:"cleanup"`
			}
			if err := json.Unmarshal(terminal.Payload, &payload); err != nil {
				t.Fatalf("decode terminal cleanup result: %v", err)
			}
			if !payload.Cleanup.Confirmed || payload.Cleanup.Authoritative || payload.Cleanup.Scope != "unix_process_group" || payload.Cleanup.OutputTruncated {
				t.Fatalf("cleanup result = %+v; want confirmed process-group cleanup without output truncation", payload.Cleanup)
			}
		})
	}
}

func TestUnixProcessRuntimeCloseIsIdempotent(t *testing.T) {
	t.Setenv("CODEX_FAKE_PROCESS", "1")
	t.Setenv("CODEX_FAKE_MODE", "protocol-edge")
	runtime := newProcessRuntime()
	process, err := runtime.Start(processSpec{
		Context: context.Background(), Executable: os.Args[0],
		Args:      []string{"-test.run=^TestCodexFakeCLI$", "--", "protocol-edge"},
		Directory: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-process.RootExit():
	case <-time.After(5 * time.Second):
		t.Fatal("root process did not exit")
	}
	if got := process.Close(); got != nil {
		t.Fatalf("first Close() error = %v", got)
	}
	if got := process.Close(); got != nil {
		t.Fatalf("second Close() error = %v", got)
	}
}
