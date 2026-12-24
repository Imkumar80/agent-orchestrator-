//go:build windows

package codex

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestWindowsJobProviderLifecycle(t *testing.T) {
	for _, mode := range []string{"success", "wait", "spawn-child-exit-root"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("CODEX_FAKE_MODE", mode)
			t.Setenv("CODEX_FAKE_CHILD_MARKER_FILE", filepath.Join(t.TempDir(), "child.json"))
			t.Setenv("CODEX_FAKE_CHILD_NONCE", "native-job-provider")
			provider := newFakeProvider(t, Config{ExecutablePath: os.Args[0]})
			provider.runtime = helperProcessRuntime{base: newProcessRuntime()}
			ref := startFake(t, provider, "native-job-"+mode)
			stream, err := provider.Subscribe(context.Background(), ref)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "wait" {
				var wg sync.WaitGroup
				wg.Add(2)
				go func() {
					defer wg.Done()
					if err := provider.Interrupt(context.Background(), ref); err != nil && !errors.Is(err, ErrUnknownSession) {
						t.Error(err)
					}
				}()
				go func() {
					defer wg.Done()
					if err := provider.Close(context.Background(), ref); err != nil {
						t.Error(err)
					}
				}()
				wg.Wait()
			} else {
				ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
				defer cancel()
				if err := provider.Wait(ctx, ref); err != nil {
					t.Fatal(err)
				}
				if err := provider.Close(ctx, ref); err != nil {
					t.Fatal(err)
				}
			}
			count := 0
			for event := range stream {
				if event.Terminal {
					count++
					want := EventProcessComplete
					if mode == "wait" {
						want = EventProcessStopped
					}
					if event.Type != want {
						t.Fatalf("terminal=%s want %s payload=%s", event.Type, want, event.Payload)
					}
					var payload struct {
						Cleanup struct {
							Confirmed, Authoritative, OutputTruncated bool
							Scope                                     string
						}
					}
					if err := json.Unmarshal(event.Payload, &payload); err != nil {
						t.Fatal(err)
					}
					if !payload.Cleanup.Confirmed || !payload.Cleanup.Authoritative || payload.Cleanup.Scope != "windows_job" {
						t.Fatalf("cleanup=%+v", payload.Cleanup)
					}
				}
			}
			if count != 1 {
				t.Fatalf("terminal count=%d", count)
			}
		})
	}
}

func TestWindowsJobSuccessfulRootWinsCancellationRace(t *testing.T) {
	// Gate the root result after the OS has confirmed success but before the
	// provider observes it, then issue real cancellation against the owned job.
	t.Setenv("CODEX_FAKE_MODE", "success")
	observed, release := make(chan struct{}), make(chan struct{})
	provider := newFakeProvider(t, Config{ExecutablePath: os.Args[0]})
	provider.runtime = helperProcessRuntime{base: auditRuntime{base: newProcessRuntime(), observed: observed, release: release}}
	ref := startFake(t, provider, "native-success-cancel-race")
	stream, err := provider.Subscribe(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	<-observed
	result := make(chan error, 1)
	go func() { result <- provider.Interrupt(context.Background(), ref) }()
	provider.mu.RLock()
	run := provider.runs[domain.SessionID(ref.SessionID)]
	provider.mu.RUnlock()
	<-run.cancelIntent
	close(release)
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	if got := terminalEventType(t, stream); got != EventProcessComplete {
		t.Fatal(got)
	}
	if err := provider.Close(context.Background(), ref); err != nil {
		t.Fatal(err)
	}
}

func TestWindowsJobProviderKeepsUnconfirmedCancellationAndCleanupSeparate(t *testing.T) {
	for _, mode := range []string{"wait", "success"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("CODEX_FAKE_MODE", mode)
			queryError := errors.New("job accounting unavailable")
			provider := newFakeProvider(t, Config{ExecutablePath: os.Args[0]})
			provider.runtime = helperProcessRuntime{base: auditRuntime{base: newProcessRuntime(), cleanupErr: queryError}}
			ref := startFake(t, provider, "native-unconfirmed-"+mode)
			stream, err := provider.Subscribe(context.Background(), ref)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "wait" {
				if err := provider.Interrupt(context.Background(), ref); !errors.Is(err, ErrProcessFailed) || !errors.Is(err, queryError) {
					t.Fatalf("Interrupt=%v", err)
				}
			} else if err := provider.Wait(context.Background(), ref); err != nil {
				t.Fatal(err)
			}
			want := EventProcessComplete
			if mode == "wait" {
				want = EventProcessFailed
			}
			if got := terminalEventType(t, stream); got != want {
				t.Fatalf("terminal=%v want=%v", got, want)
			}
			if err := provider.Close(context.Background(), ref); !errors.Is(err, queryError) {
				t.Fatalf("Close=%v", err)
			}
		})
	}
}

// API failure paths are exercised with native handles in internal/process.
// These decorators preserve the provider-level evidence and outcome assertions.
type auditRuntime struct {
	base       processRuntime
	observed   chan struct{}
	release    chan struct{}
	cleanupErr error
}

func (r auditRuntime) Start(s processSpec) (runningProcess, error) {
	p, err := r.base.Start(s)
	if err != nil {
		return nil, err
	}
	wrapped := &auditProcess{runningProcess: p, cleanupErr: r.cleanupErr}
	if r.observed != nil {
		wrapped.root = make(chan processExitResult, 1)
		go func() {
			out := <-p.RootExit()
			close(r.observed)
			<-r.release
			wrapped.root <- out
			close(wrapped.root)
		}()
	}
	return wrapped, nil
}

type auditProcess struct {
	runningProcess
	root       chan processExitResult
	cleanupErr error
}

func (p *auditProcess) RootExit() <-chan processExitResult {
	if p.root != nil {
		return p.root
	}
	return p.runningProcess.RootExit()
}
func (p *auditProcess) TerminateTree() error {
	return errors.Join(p.runningProcess.TerminateTree(), p.cleanupErr)
}
func (p *auditProcess) WaitForTreeCleanup(ctx context.Context) processCleanupResult {
	out := p.runningProcess.WaitForTreeCleanup(ctx)
	if p.cleanupErr != nil {
		out.Confirmed = false
		out.Err = errors.Join(out.Err, p.cleanupErr)
	}
	return out
}
