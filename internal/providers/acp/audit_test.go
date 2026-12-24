package acp

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
	"github.com/Imkumar80/agent-orchestrator-/internal/ports"
	"github.com/Imkumar80/agent-orchestrator-/internal/process"
	"github.com/Imkumar80/agent-orchestrator-/internal/providers"
	"github.com/Imkumar80/agent-orchestrator-/internal/session"
	"github.com/Imkumar80/agent-orchestrator-/internal/storage/sqlite"
)

// A lost output stream must not masquerade as confirmed interruption merely
// because the event worker was cancelled during bounded finalization.
func TestAuditDeliveryCancellationDoesNotConfirmInterruption(t *testing.T) {
	p, publisher, request := fixture(t, "wait", func(c *Config) {
		c.EventTimeout = time.Second
		c.DrainTimeout = 20 * time.Millisecond
	})
	entered := make(chan struct{})
	var once sync.Once
	publisher.hook = func(ctx context.Context, event domain.AgentEvent) error {
		if !event.Terminal {
			once.Do(func() { close(entered) })
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	}
	repo, err := sqlite.Open(context.Background(), sqlite.Config{Path: filepath.Join(t.TempDir(), "audit.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	registry := providers.NewRegistry()
	if err := registry.Register(p); err != nil {
		t.Fatal(err)
	}
	manager, err := session.NewManager(repo, registry)
	if err != nil {
		t.Fatal(err)
	}
	current, err := manager.CreateAndStart(bounded(t), request.Task)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-bounded(t).Done():
		t.Fatal("no output worker")
	}
	if _, err := manager.Interrupt(bounded(t), current.ID); err != nil {
		t.Fatal(err)
	}
	ref := ports.SessionRef{SessionID: current.ID, NativeProviderSessionID: current.NativeProviderSessionID}
	outcome := p.Wait(bounded(t), ref)
	if !errors.Is(outcome, ErrExecutionFailed) || errors.Is(outcome, context.Canceled) {
		t.Errorf("delivery failure leaked interruption identity: failed=%t canceled=%t outcome=%v", errors.Is(outcome, ErrExecutionFailed), errors.Is(outcome, context.Canceled), outcome)
	}
	ctx := bounded(t)
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		stored, err := repo.Get(ctx, current.ID)
		if err != nil {
			t.Fatal(err)
		}
		if stored.Status.Terminal() {
			if stored.Status != domain.SessionFailed {
				t.Errorf("output loss persisted as %s; want failed", stored.Status)
			}
			break
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
			t.Fatal("no persisted terminal state")
		}
	}
	terminals := 0
	for _, event := range publisher.snapshot() {
		if event.Terminal {
			terminals++
			if event.Type != "process.failed" {
				t.Errorf("contradictory provider terminal event: %s", event.Type)
			}
		}
	}
	if terminals != 1 {
		t.Errorf("terminal event count=%d; want 1", terminals)
	}
}

type auditRetryClose struct {
	processHandle
	mu       sync.Mutex
	fail     bool
	released bool
	err      error
}

func (p *auditRetryClose) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.fail {
		return p.err
	}
	err := p.processHandle.Close()
	p.released = true
	return err
}

func TestAuditCloseRetainsFailedResourceOwnership(t *testing.T) {
	p, _, request := fixture(t, "success", nil)
	start := p.start
	want := errors.New("controlled resource release failure")
	var owned *auditRetryClose
	p.start = func(spec process.Spec) (processHandle, error) {
		base, err := start(spec)
		if err != nil {
			return nil, err
		}
		owned = &auditRetryClose{processHandle: base, fail: true, err: want}
		return owned, nil
	}
	// Always release the real test-owned process resources, including on the
	// deliberately failing pre-correction reproduction.
	t.Cleanup(func() {
		if owned != nil {
			_ = owned.processHandle.Close()
		}
	})
	ref, err := p.Start(bounded(t), request)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Wait(bounded(t), ref); err != nil {
		t.Fatal(err)
	}
	info, _ := p.Inspect(ref)
	if !errors.Is(info.CleanupError, want) {
		t.Fatal("release failure was hidden")
	}
	owned.mu.Lock()
	owned.fail = false
	owned.mu.Unlock()
	// Historical error remains observable, but a later Close must retry release
	// through the supervisor rather than abandoning ownership permanently.
	var closers sync.WaitGroup
	for i := 0; i < 8; i++ {
		closers.Add(1)
		go func() {
			defer closers.Done()
			if err := p.Close(bounded(t), ref); !errors.Is(err, want) {
				t.Error(err)
			}
		}()
	}
	closers.Wait()
	owned.mu.Lock()
	released := owned.released
	owned.mu.Unlock()
	if !released {
		t.Fatal("adapter abandoned process resources after failed Close")
	}
}
