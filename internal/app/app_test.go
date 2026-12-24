package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/Imkumar80/agent-orchestrator-/internal/api"
	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
	"github.com/Imkumar80/agent-orchestrator-/internal/events"
	"github.com/Imkumar80/agent-orchestrator-/internal/orchestrator"
	"github.com/Imkumar80/agent-orchestrator-/internal/ports"
	"github.com/Imkumar80/agent-orchestrator-/internal/providers"
	"github.com/Imkumar80/agent-orchestrator-/internal/session"
)

type shutdownRepo struct {
	mu         sync.Mutex
	items      map[domain.SessionID]domain.Session
	cancelling chan struct{}
	updates    chan domain.Session
}

func newShutdownRepo() *shutdownRepo {
	return &shutdownRepo{items: map[domain.SessionID]domain.Session{}, cancelling: make(chan struct{}, 1)}
}
func (r *shutdownRepo) SaveMemoryTrace(context.Context, domain.SessionID, domain.SessionMemoryTrace) error {
	return nil
}
func (r *shutdownRepo) GetMemoryTrace(context.Context, domain.SessionID) (domain.SessionMemoryTrace, error) {
	return domain.SessionMemoryTrace{}, errors.New("memory trace not found")
}
func (r *shutdownRepo) Create(_ context.Context, s domain.Session) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.items[s.ID] = s
	return nil
}
func (r *shutdownRepo) Get(_ context.Context, id domain.SessionID) (domain.Session, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.items[id]
	if !ok {
		return domain.Session{}, domain.ErrSessionNotFound
	}
	return s, nil
}
func (r *shutdownRepo) Update(_ context.Context, s domain.Session) error {
	r.mu.Lock()
	r.items[s.ID] = s
	r.mu.Unlock()
	if r.updates != nil {
		select {
		case r.updates <- s:
		default:
		}
	}
	if s.Status == domain.SessionCancelling {
		select {
		case r.cancelling <- struct{}{}:
		default:
		}
	}
	return nil
}
func waitForAppStatus(t *testing.T, updates <-chan domain.Session, want domain.SessionStatus) {
	t.Helper()
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	for {
		select {
		case s := <-updates:
			if s.Status == want {
				return
			}
		case <-timer.C:
			t.Fatalf("timed out waiting for status %s", want)
		}
	}
}
func (r *shutdownRepo) List(context.Context) ([]domain.Session, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]domain.Session, 0, len(r.items))
	for _, s := range r.items {
		out = append(out, s)
	}
	return out, nil
}

type blockedStartProvider struct {
	entered chan struct{}
	release chan struct{}
	closed  chan ports.SessionRef
}

func (*blockedStartProvider) Name() domain.AgentProvider { return domain.ProviderCodex }
func (*blockedStartProvider) Capabilities() domain.AgentCapabilities {
	return domain.AgentCapabilities{Interruption: true}
}
func (p *blockedStartProvider) Start(_ context.Context, r ports.StartRequest) (ports.SessionRef, error) {
	close(p.entered)
	<-p.release
	return ports.SessionRef{SessionID: r.SessionID, NativeProviderSessionID: "native-shutdown"}, nil
}
func (*blockedStartProvider) Send(context.Context, ports.SessionRef, ports.AgentInput) error {
	return errors.New("unsupported")
}
func (*blockedStartProvider) Subscribe(context.Context, ports.SessionRef) (<-chan domain.AgentEvent, error) {
	return nil, errors.New("unsupported")
}
func (*blockedStartProvider) Interrupt(context.Context, ports.SessionRef) error {
	return errors.New("unexpected interrupt")
}
func (*blockedStartProvider) Resume(context.Context, ports.SessionRef) (ports.SessionRef, error) {
	return ports.SessionRef{}, errors.New("unsupported")
}
func (p *blockedStartProvider) Close(_ context.Context, r ports.SessionRef) error {
	p.closed <- r
	return nil
}

type ackProvider struct {
	*blockedStartProvider
	requested  chan struct{}
	outcome    chan error
	requestErr error
}

func (p *ackProvider) RequestInterrupt(context.Context, ports.SessionRef) error {
	close(p.requested)
	return p.requestErr
}

func TestTrackedCompositionReportsTimedOutAcknowledgementAsUnknown(t *testing.T) {
	repo := newShutdownRepo()
	updates := make(chan domain.Session, 8)
	repo.updates = updates
	registry := providers.NewRegistry()
	base := &blockedStartProvider{entered: make(chan struct{}), release: make(chan struct{}), closed: make(chan ports.SessionRef, 1)}
	provider := &ackProvider{blockedStartProvider: base, requested: make(chan struct{}), outcome: make(chan error, 1), requestErr: context.DeadlineExceeded}
	if err := registry.Register(provider); err != nil {
		t.Fatal(err)
	}
	manager, err := session.NewManager(repo, registry)
	if err != nil {
		t.Fatal(err)
	}
	tracked := newTrackedSessions(manager, nil)
	task := domain.Task{ID: "ack-timeout-task", Description: "verify timeout", Provider: domain.ProviderCodex, WorkingDirectory: t.TempDir(), CreatedAt: time.Now().UTC()}
	started := make(chan domain.Session, 1)
	go func() { s, _ := tracked.CreateAndStart(context.Background(), task); started <- s }()
	<-provider.entered
	close(provider.release)
	s := <-started
	result := make(chan struct {
		session domain.Session
		ack     *bool
		status  string
		err     error
	}, 1)
	go func() {
		v, a, status, e := tracked.InterruptWithDetails(context.Background(), s.ID)
		result <- struct {
			session domain.Session
			ack     *bool
			status  string
			err     error
		}{v, a, status, e}
	}()
	<-provider.requested
	v := <-result
	if v.err != nil || v.ack != nil || v.status != "timed_out" || v.session.Status != domain.SessionCancelling {
		t.Fatalf("timeout result=%+v", v)
	}
	provider.outcome <- context.Canceled
	waitForAppStatus(t, updates, domain.SessionInterrupted)
}
func (p *ackProvider) Wait(ctx context.Context, _ ports.SessionRef) error {
	select {
	case err := <-p.outcome:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestTrackedShutdownKeepsBlockedStartTrackedAndReconcilesLateStart(t *testing.T) {
	repo := newShutdownRepo()
	registry := providers.NewRegistry()
	provider := &blockedStartProvider{entered: make(chan struct{}), release: make(chan struct{}), closed: make(chan ports.SessionRef, 2)}
	if err := registry.Register(provider); err != nil {
		t.Fatal(err)
	}
	manager, err := session.NewManager(repo, registry)
	if err != nil {
		t.Fatal(err)
	}
	tracked := newTrackedSessions(manager, nil)
	task := domain.Task{ID: "shutdown-task", Description: "blocked", Provider: domain.ProviderCodex, WorkingDirectory: t.TempDir(), CreatedAt: time.Now().UTC()}
	started := make(chan error, 1)
	go func() { _, e := tracked.CreateAndStart(context.Background(), task); started <- e }()
	<-provider.entered
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	closed := make(chan error, 1)
	go func() { closed <- tracked.CloseAll(ctx) }()
	select {
	case <-repo.cancelling:
	case <-time.After(time.Second):
		t.Fatal("shutdown did not persist cancelling before deadline")
	}
	if err := <-closed; !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("CloseAll error=%v, want graceful deadline", err)
	}
	items, err := manager.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Status != domain.SessionCancelling {
		t.Fatalf("persisted sessions=%+v; expected visible cancelling state", items)
	}
	close(provider.release)
	select {
	case err := <-started:
		if err != nil {
			t.Fatalf("late Start result: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("late start did not reconcile")
	}
	ref := <-provider.closed
	if ref.NativeProviderSessionID != "native-shutdown" {
		t.Fatalf("late cleanup reference=%+v", ref)
	}
	final, err := manager.Get(context.Background(), items[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if final.Status != domain.SessionInterrupted || final.NativeProviderSessionID != "native-shutdown" {
		t.Fatalf("final session=%+v", final)
	}
}

func TestTrackedCompositionForwardsProviderAcknowledgement(t *testing.T) {
	repo := newShutdownRepo()
	registry := providers.NewRegistry()
	base := &blockedStartProvider{entered: make(chan struct{}), release: make(chan struct{}), closed: make(chan ports.SessionRef, 1)}
	provider := &ackProvider{blockedStartProvider: base, requested: make(chan struct{}), outcome: make(chan error, 1)}
	if err := registry.Register(provider); err != nil {
		t.Fatal(err)
	}
	manager, err := session.NewManager(repo, registry)
	if err != nil {
		t.Fatal(err)
	}
	tracked := newTrackedSessions(manager, nil)
	task := domain.Task{ID: "ack-task", Description: "verify acknowledgement", Provider: domain.ProviderCodex, WorkingDirectory: t.TempDir(), CreatedAt: time.Now().UTC()}
	started := make(chan domain.Session, 1)
	go func() { s, _ := tracked.CreateAndStart(context.Background(), task); started <- s }()
	<-provider.entered
	close(provider.release)
	s := <-started
	coord, err := orchestrator.NewCoordinator(nil, tracked)
	if err != nil {
		t.Fatal(err)
	}
	broker, err := events.NewBroker(events.Config{})
	if err != nil {
		t.Fatal(err)
	}
	server, err := api.NewServer(api.Config{}, api.Dependencies{Coordinator: coord, Sessions: tracked, Events: broker, ExecutionContext: context.Background(), Providers: registry})
	if err != nil {
		t.Fatal(err)
	}
	result := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		server.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/sessions/"+string(s.ID)+"/cancel", nil))
		result <- rec
	}()
	<-provider.requested
	select {
	case rec := <-result:
		t.Fatalf("cancel API returned before execution outcome: %s", rec.Body.String())
	default:
	}
	provider.outcome <- context.Canceled
	rec := <-result
	if rec.Code != http.StatusAccepted {
		t.Fatalf("cancel HTTP status=%d body=%s", rec.Code, rec.Body.String())
	}
	var body struct {
		Accepted                     bool           `json:"accepted"`
		ProviderAcknowledged         *bool          `json:"provider_acknowledged"`
		ProviderAcknowledgmentStatus string         `json:"provider_acknowledgment_status"`
		Session                      domain.Session `json:"session"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if !body.Accepted || body.ProviderAcknowledged == nil || !*body.ProviderAcknowledged || body.ProviderAcknowledgmentStatus != "acknowledged" || body.Session.Status != domain.SessionInterrupted {
		t.Fatalf("composed API response=%+v", body)
	}
}
