package session

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
	"github.com/Imkumar80/agent-orchestrator-/internal/memory"
	"github.com/Imkumar80/agent-orchestrator-/internal/ports"
	"github.com/Imkumar80/agent-orchestrator-/internal/providers"
)

var (
	errProviderStart = errors.New("provider start failed")
	errInterrupt     = errors.New("provider interrupt failed")
	errRepoUpdate    = errors.New("repository update failed")
)

var _ ports.AgentProvider = (*mockAgentProvider)(nil)
var _ ports.SessionRepository = (*memorySessionRepository)(nil)

type memorySessionRepository struct {
	mu           sync.RWMutex
	sessions     map[domain.SessionID]domain.Session
	traces       map[domain.SessionID]domain.SessionMemoryTrace
	createErr    error
	updateErrAt  map[int]error
	updateCalls  int
	updateNotify chan domain.Session
}

func newMemorySessionRepository() *memorySessionRepository {
	return &memorySessionRepository{
		sessions:    make(map[domain.SessionID]domain.Session),
		traces:      make(map[domain.SessionID]domain.SessionMemoryTrace),
		updateErrAt: make(map[int]error),
	}
}

func (r *memorySessionRepository) SaveMemoryTrace(_ context.Context, id domain.SessionID, trace domain.SessionMemoryTrace) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.sessions[id]; !ok {
		return domain.ErrSessionNotFound
	}
	r.traces[id] = trace
	return nil
}

func (r *memorySessionRepository) GetMemoryTrace(_ context.Context, id domain.SessionID) (domain.SessionMemoryTrace, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	trace, ok := r.traces[id]
	if !ok {
		return domain.SessionMemoryTrace{}, fmt.Errorf("trace not found")
	}
	return trace, nil
}

func (r *memorySessionRepository) List(context.Context) ([]domain.Session, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	items := make([]domain.Session, 0, len(r.sessions))
	for _, item := range r.sessions {
		items = append(items, item)
	}
	return items, nil
}

func waitForStatusUpdate(t *testing.T, updates <-chan domain.Session, want domain.SessionStatus) domain.Session {
	t.Helper()
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	for {
		select {
		case got := <-updates:
			if got.Status == want {
				return got
			}
		case <-timer.C:
			t.Fatalf("timed out waiting for persisted status %q", want)
		}
	}
}

func (r *memorySessionRepository) Create(_ context.Context, session domain.Session) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.createErr != nil {
		return r.createErr
	}
	if _, exists := r.sessions[session.ID]; exists {
		return fmt.Errorf("session %q already exists", session.ID)
	}
	r.sessions[session.ID] = session
	return nil
}

func (r *memorySessionRepository) Get(_ context.Context, id domain.SessionID) (domain.Session, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	session, exists := r.sessions[id]
	if !exists {
		return domain.Session{}, fmt.Errorf("%w: %q", domain.ErrSessionNotFound, id)
	}
	return session, nil
}

func (r *memorySessionRepository) Update(_ context.Context, session domain.Session) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.updateCalls++
	if err := r.updateErrAt[r.updateCalls]; err != nil {
		return err
	}
	if _, exists := r.sessions[session.ID]; !exists {
		return fmt.Errorf("%w: %q", domain.ErrSessionNotFound, session.ID)
	}
	r.sessions[session.ID] = session
	if r.updateNotify != nil {
		select {
		case r.updateNotify <- session:
		default:
		}
	}
	return nil
}

type mockAgentProvider struct {
	mu               sync.Mutex
	name             domain.AgentProvider
	capabilities     domain.AgentCapabilities
	startErr         error
	interruptErr     error
	resumeErr        error
	closeErr         error
	startEntered     chan struct{}
	startRelease     <-chan struct{}
	resumeEntered    chan struct{}
	resumeRelease    <-chan struct{}
	interruptEntered chan struct{}
	interruptRelease <-chan struct{}
	startCalls       int
	interruptCalls   int
	resumeCalls      int
	closeCalls       int
	lastCloseRef     ports.SessionRef
}

func (p *mockAgentProvider) Name() domain.AgentProvider {
	return p.name
}

func (p *mockAgentProvider) Capabilities() domain.AgentCapabilities {
	return p.capabilities
}

func (p *mockAgentProvider) Start(ctx context.Context, request ports.StartRequest) (ports.SessionRef, error) {
	p.mu.Lock()
	p.startCalls++
	entered := p.startEntered
	release := p.startRelease
	startErr := p.startErr
	p.mu.Unlock()
	if entered != nil {
		select {
		case entered <- struct{}{}:
		default:
		}
	}
	if release != nil {
		select {
		case <-release:
		case <-ctx.Done():
			return ports.SessionRef{}, ctx.Err()
		}
	}
	if startErr != nil {
		return ports.SessionRef{}, startErr
	}
	return ports.SessionRef{
		SessionID:               request.SessionID,
		NativeProviderSessionID: "native-session-1",
	}, nil
}

func (p *mockAgentProvider) Send(context.Context, ports.SessionRef, ports.AgentInput) error {
	return nil
}

func (p *mockAgentProvider) Subscribe(context.Context, ports.SessionRef) (<-chan domain.AgentEvent, error) {
	return nil, nil
}

func (p *mockAgentProvider) Interrupt(context.Context, ports.SessionRef) error {
	p.mu.Lock()
	p.interruptCalls++
	entered := p.interruptEntered
	release := p.interruptRelease
	interruptErr := p.interruptErr
	p.mu.Unlock()
	if entered != nil {
		select {
		case entered <- struct{}{}:
		default:
		}
	}
	if release != nil {
		<-release
	}
	return interruptErr
}

func (p *mockAgentProvider) Resume(ctx context.Context, session ports.SessionRef) (ports.SessionRef, error) {
	p.mu.Lock()
	p.resumeCalls++
	resumeErr := p.resumeErr
	entered, release := p.resumeEntered, p.resumeRelease
	p.mu.Unlock()
	if entered != nil {
		select {
		case entered <- struct{}{}:
		default:
		}
	}
	if release != nil {
		select {
		case <-release:
		case <-ctx.Done():
			return ports.SessionRef{}, ctx.Err()
		}
	}
	if resumeErr != nil {
		return ports.SessionRef{}, resumeErr
	}
	return session, nil
}

func TestCancelDuringBlockedStartWaitsForNativeReference(t *testing.T) {
	repository := newMemorySessionRepository()
	repository.updateNotify = make(chan domain.Session, 8)
	manager, provider := newTestManager(t, repository, domain.AgentCapabilities{Interruption: true})
	provider.startEntered = make(chan struct{}, 1)
	release := make(chan struct{})
	provider.startRelease = release
	task := testTask(t)
	created, err := manager.Create(context.Background(), task)
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan error, 1)
	go func() { _, e := manager.Start(context.Background(), created.ID, task); started <- e }()
	<-provider.startEntered
	cancelled := make(chan domain.Session, 1)
	go func() { s, _ := manager.Interrupt(context.Background(), created.ID); cancelled <- s }()
	waitForStatusUpdate(t, repository.updateNotify, domain.SessionCancelling)
	close(release)
	if err := <-started; err != nil {
		t.Fatal(err)
	}
	got := <-cancelled
	if got.Status != domain.SessionInterrupted || got.NativeProviderSessionID != "native-session-1" {
		t.Fatalf("cancelled session=%+v", got)
	}
	starts, interrupts, _, _ := provider.counts()
	if starts != 1 || interrupts != 1 {
		t.Fatalf("starts=%d interrupts=%d", starts, interrupts)
	}
}

func TestShutdownDuringBlockedStartClosesLateExecution(t *testing.T) {
	repository := newMemorySessionRepository()
	repository.updateNotify = make(chan domain.Session, 8)
	manager, provider := newTestManager(t, repository, domain.AgentCapabilities{Interruption: true})
	provider.startEntered = make(chan struct{}, 1)
	release := make(chan struct{})
	provider.startRelease = release
	task := testTask(t)
	s, err := manager.Create(context.Background(), task)
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan error, 1)
	go func() { _, e := manager.Start(context.Background(), s.ID, task); started <- e }()
	<-provider.startEntered
	closed := make(chan error, 1)
	go func() { closed <- manager.Close(context.Background(), s.ID) }()
	waitForStatusUpdate(t, repository.updateNotify, domain.SessionCancelling)
	close(release)
	if err := <-started; err != nil {
		t.Fatal(err)
	}
	if err := <-closed; err != nil {
		t.Fatal(err)
	}
	got, _ := manager.Get(context.Background(), s.ID)
	if got.Status != domain.SessionInterrupted || got.NativeProviderSessionID != "native-session-1" {
		t.Fatalf("session=%+v", got)
	}
	_, _, _, closes := provider.counts()
	if closes != 1 {
		t.Fatalf("close calls=%d", closes)
	}
}

func TestCloseUsesPersistedNativeReferenceAfterStartReservationReleased(t *testing.T) {
	manager, provider := newTestManager(t, newMemorySessionRepository(), domain.AgentCapabilities{Interruption: true})
	s, err := manager.CreateAndStart(context.Background(), testTask(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Close(context.Background(), s.ID); err != nil {
		t.Fatal(err)
	}
	provider.mu.Lock()
	ref := provider.lastCloseRef
	provider.mu.Unlock()
	if ref.SessionID != s.ID || ref.NativeProviderSessionID != "native-session-1" {
		t.Fatalf("Close ref = %+v", ref)
	}
}

func TestCloseFailureAfterBlockedStartupPreservesCancellingIntent(t *testing.T) {
	repository := newMemorySessionRepository()
	repository.updateNotify = make(chan domain.Session, 8)
	manager, provider := newTestManager(t, repository, domain.AgentCapabilities{Interruption: true})
	provider.startEntered = make(chan struct{}, 1)
	release := make(chan struct{})
	provider.startRelease = release
	provider.closeErr = errInterrupt
	task := testTask(t)
	created, err := manager.Create(context.Background(), task)
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan error, 1)
	go func() { _, e := manager.Start(context.Background(), created.ID, task); started <- e }()
	<-provider.startEntered
	closed := make(chan error, 1)
	go func() { closed <- manager.Close(context.Background(), created.ID) }()
	waitForStatusUpdate(t, repository.updateNotify, domain.SessionCancelling)
	close(release)
	startErr := <-started
	if startErr == nil {
		t.Fatal("late Start should report failed shutdown close")
	}
	closeErr := <-closed
	if closeErr == nil {
		t.Fatal("Close() should report provider failure")
	}
	got, err := manager.Get(context.Background(), created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != domain.SessionCancelling || got.NativeProviderSessionID != "native-session-1" {
		t.Fatalf("session=%+v; ambiguous close should remain cancelling with its reference", got)
	}
}

func TestCloseWaitsForAsynchronousExecutionOutcome(t *testing.T) {
	repository := newMemorySessionRepository()
	repository.updateNotify = make(chan domain.Session, 8)
	provider := &waitAwareProvider{mockAgentProvider: &mockAgentProvider{name: domain.ProviderCodex, capabilities: domain.AgentCapabilities{Interruption: true}}, results: make(chan error, 1)}
	registry := providers.NewRegistry()
	if err := registry.Register(provider); err != nil {
		t.Fatal(err)
	}
	manager, err := NewManager(repository, registry)
	if err != nil {
		t.Fatal(err)
	}
	s, err := manager.CreateAndStart(context.Background(), testTask(t))
	if err != nil {
		t.Fatal(err)
	}
	closed := make(chan error, 1)
	go func() { closed <- manager.Close(context.Background(), s.ID) }()
	waitForStatusUpdate(t, repository.updateNotify, domain.SessionCancelling)
	select {
	case err := <-closed:
		t.Fatalf("Close returned before waiter outcome: %v", err)
	default:
	}
	provider.results <- nil
	if err := <-closed; err != nil {
		t.Fatal(err)
	}
	got, _ := manager.Get(context.Background(), s.ID)
	if got.Status != domain.SessionCompleted {
		t.Fatalf("status=%s", got.Status)
	}
}

func TestDuplicateStartRejectedWhileFirstStartReserved(t *testing.T) {
	manager, provider := newTestManager(t, newMemorySessionRepository(), domain.AgentCapabilities{})
	provider.startEntered = make(chan struct{}, 1)
	release := make(chan struct{})
	provider.startRelease = release
	task := testTask(t)
	s, err := manager.Create(context.Background(), task)
	if err != nil {
		t.Fatal(err)
	}
	first := make(chan error, 1)
	go func() { _, e := manager.Start(context.Background(), s.ID, task); first <- e }()
	<-provider.startEntered
	if _, err := manager.Start(context.Background(), s.ID, task); !errors.Is(err, domain.ErrInvalidTransition) {
		t.Fatalf("duplicate Start error=%v", err)
	}
	close(release)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	starts, _, _, _ := provider.counts()
	if starts != 1 {
		t.Fatalf("starts=%d", starts)
	}
}

func TestCancelDuringBlockedResumeWaitsForResumeResult(t *testing.T) {
	repository := newMemorySessionRepository()
	repository.updateNotify = make(chan domain.Session, 8)
	manager, provider := newTestManager(t, repository, domain.AgentCapabilities{Interruption: true, Resume: true})
	task := testTask(t)
	s, err := manager.CreateAndStart(context.Background(), task)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = manager.lifecycle.Transition(context.Background(), s.ID, domain.SessionWaitingForInput, nil); err != nil {
		t.Fatal(err)
	}
	provider.resumeEntered = make(chan struct{}, 1)
	release := make(chan struct{})
	provider.resumeRelease = release
	resumed := make(chan error, 1)
	go func() { _, e := manager.Resume(context.Background(), s.ID); resumed <- e }()
	<-provider.resumeEntered
	cancelled := make(chan domain.Session, 1)
	go func() { v, _ := manager.Interrupt(context.Background(), s.ID); cancelled <- v }()
	waitForStatusUpdate(t, repository.updateNotify, domain.SessionCancelling)
	close(release)
	if err := <-resumed; err != nil {
		t.Fatal(err)
	}
	got := <-cancelled
	if got.Status != domain.SessionInterrupted {
		t.Fatalf("status=%s", got.Status)
	}
	_, interrupts, resumes, _ := provider.counts()
	if interrupts != 1 || resumes != 1 {
		t.Fatalf("interrupts=%d resumes=%d", interrupts, resumes)
	}
}

func (p *mockAgentProvider) Close(_ context.Context, ref ports.SessionRef) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closeCalls++
	p.lastCloseRef = ref
	return p.closeErr
}

func (p *mockAgentProvider) counts() (starts, interrupts, resumes, closes int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.startCalls, p.interruptCalls, p.resumeCalls, p.closeCalls
}

func newTestManager(t *testing.T, repository *memorySessionRepository, capability domain.AgentCapabilities) (*Manager, *mockAgentProvider) {
	t.Helper()
	registry := providers.NewRegistry()
	provider := &mockAgentProvider{name: domain.ProviderCodex, capabilities: capability}
	if err := registry.Register(provider); err != nil {
		t.Fatalf("Register() error = %v", err)
	}
	manager, err := NewManager(repository, registry)
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	return manager, provider
}

func testTask(t *testing.T) domain.Task {
	t.Helper()
	return domain.Task{
		ID:               "task-1",
		Description:      "implement a focused task",
		Provider:         domain.ProviderCodex,
		WorkingDirectory: t.TempDir(),
		CreatedAt:        time.Now().UTC(),
	}
}

func TestCreateAndStartSession(t *testing.T) {
	repository := newMemorySessionRepository()
	manager, provider := newTestManager(t, repository, domain.AgentCapabilities{Interruption: true})

	session, err := manager.CreateAndStart(context.Background(), testTask(t))
	if err != nil {
		t.Fatalf("CreateAndStart() error = %v", err)
	}
	if session.Status != domain.SessionRunning {
		t.Fatalf("session status = %q, want running", session.Status)
	}
	if session.UpdatedAt.Before(session.CreatedAt) {
		t.Fatalf("updated_at %s precedes created_at %s", session.UpdatedAt, session.CreatedAt)
	}
	if session.NativeProviderSessionID != "native-session-1" {
		t.Fatalf("native session ID = %q, want native-session-1", session.NativeProviderSessionID)
	}
	stored, err := manager.Get(context.Background(), session.ID)
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	if stored.Status != domain.SessionRunning {
		t.Fatalf("stored status = %q, want running", stored.Status)
	}
	starts, _, _, _ := provider.counts()
	if starts != 1 {
		t.Fatalf("provider start calls = %d, want 1", starts)
	}
}

type waitAwareProvider struct {
	*mockAgentProvider
	results chan error
}

type multiWaitProvider struct {
	*mockAgentProvider
	mu       sync.Mutex
	outcomes map[domain.SessionID]chan error
}

func (p *multiWaitProvider) Start(ctx context.Context, req ports.StartRequest) (ports.SessionRef, error) {
	p.mu.Lock()
	p.outcomes[req.SessionID] = make(chan error, 1)
	p.mu.Unlock()
	return p.mockAgentProvider.Start(ctx, req)
}
func (p *multiWaitProvider) Wait(ctx context.Context, ref ports.SessionRef) error {
	p.mu.Lock()
	ch := p.outcomes[ref.SessionID]
	p.mu.Unlock()
	select {
	case err := <-ch:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

type terminalFailRepository struct {
	*memorySessionRepository
	muFail sync.RWMutex
	fail   bool
}

func (r *terminalFailRepository) Update(ctx context.Context, s domain.Session) error {
	r.muFail.RLock()
	fail := r.fail
	r.muFail.RUnlock()
	if fail && s.Status.Terminal() {
		return errRepoUpdate
	}
	return r.memorySessionRepository.Update(ctx, s)
}
func (r *terminalFailRepository) setFail(fail bool) {
	r.muFail.Lock()
	r.fail = fail
	r.muFail.Unlock()
}

type asyncInterruptProvider struct {
	*waitAwareProvider
	requests   int
	requestErr error
	requested  chan struct{}
}

func (p *asyncInterruptProvider) RequestInterrupt(context.Context, ports.SessionRef) error {
	p.requests++
	if p.requested != nil {
		close(p.requested)
	}
	return p.requestErr
}

func (p *waitAwareProvider) Wait(ctx context.Context, _ ports.SessionRef) error {
	select {
	case err := <-p.results:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

type notifyingSessionRepository struct {
	*memorySessionRepository
	updates chan domain.Session
}

type providerFailureReasonError struct {
	error
	reason string
}

func (e providerFailureReasonError) ProviderFailureReason() string { return e.reason }

func (r *notifyingSessionRepository) Update(ctx context.Context, value domain.Session) error {
	if err := r.memorySessionRepository.Update(ctx, value); err != nil {
		return err
	}
	r.updates <- value
	return nil
}

func TestOptionalExecutionWaiterPersistsTerminalState(t *testing.T) {
	for _, test := range []struct {
		name        string
		result      error
		want        domain.SessionStatus
		wantError   string
		wantMessage string
	}{
		{name: "normal completion", want: domain.SessionCompleted},
		{name: "unattributed cancellation", result: context.Canceled, want: domain.SessionFailed, wantError: "provider_execution_failed"},
		{name: "process failure", result: errors.New("exit code 9"), want: domain.SessionFailed, wantError: "provider_execution_failed", wantMessage: `provider "codex" failed`},
		{name: "provider failure reason", result: providerFailureReasonError{error: errors.New("exit code 9"), reason: "The model is not supported"}, want: domain.SessionFailed, wantError: "provider_execution_failed", wantMessage: "provider \"codex\" failed: The model is not supported\nCause: Invalid agent configuration\nSuggested action: correct the model, mode or login method in the agent's configuration; 'agent-orchestrator doctor' lists what an ACP agent offers"},
	} {
		t.Run(test.name, func(t *testing.T) {
			repository := &notifyingSessionRepository{memorySessionRepository: newMemorySessionRepository(), updates: make(chan domain.Session, 4)}
			provider := &waitAwareProvider{mockAgentProvider: &mockAgentProvider{name: domain.ProviderCodex, capabilities: domain.AgentCapabilities{Interruption: true}}, results: make(chan error, 1)}
			registry := providers.NewRegistry()
			if err := registry.Register(provider); err != nil {
				t.Fatal(err)
			}
			manager, err := NewManager(repository, registry)
			if err != nil {
				t.Fatal(err)
			}
			started, err := manager.CreateAndStart(context.Background(), testTask(t))
			if err != nil {
				t.Fatal(err)
			}
			if started.Status != domain.SessionRunning {
				t.Fatalf("start status=%s", started.Status)
			}
			provider.results <- test.result
			deadline := time.After(3 * time.Second)
			for {
				select {
				case updated := <-repository.updates:
					if updated.Status.Terminal() {
						if updated.Status != test.want {
							t.Fatalf("terminal status=%s want=%s", updated.Status, test.want)
						}
						if test.wantError != "" && (updated.Error == nil || updated.Error.Code != test.wantError) {
							t.Fatalf("failure info=%#v", updated.Error)
						}
						if test.name == "provider failure reason" && !strings.Contains(updated.Error.Message, ": The model is not supported\n") {
							t.Fatalf("failure message=%q", updated.Error.Message)
						}
						if test.wantMessage != "" && updated.Error.Message != test.wantMessage {
							t.Fatalf("failure message=%q want=%q", updated.Error.Message, test.wantMessage)
						}
						return
					}
				case <-deadline:
					t.Fatalf("session did not reach terminal state %s", test.want)
				}
			}
		})
	}
}

func TestCreateAndStartMissingProvider(t *testing.T) {
	repository := newMemorySessionRepository()
	manager, err := NewManager(repository, providers.NewRegistry())
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}

	session, err := manager.CreateAndStart(context.Background(), testTask(t))
	if !errors.Is(err, providers.ErrProviderNotFound) {
		t.Fatalf("CreateAndStart() error = %v, want ErrProviderNotFound", err)
	}
	if session.Status != domain.SessionFailed {
		t.Fatalf("session status = %q, want failed", session.Status)
	}
	if session.Error == nil || session.Error.Code != errorCodeProviderUnavailable {
		t.Fatalf("session error = %#v, want provider unavailable", session.Error)
	}
}

func TestCreateAndStartProviderFailure(t *testing.T) {
	repository := newMemorySessionRepository()
	manager, provider := newTestManager(t, repository, domain.AgentCapabilities{})
	provider.startErr = errProviderStart

	session, err := manager.CreateAndStart(context.Background(), testTask(t))
	if !errors.Is(err, errProviderStart) {
		t.Fatalf("CreateAndStart() error = %v, want provider start cause", err)
	}
	if session.Status != domain.SessionFailed {
		t.Fatalf("session status = %q, want failed", session.Status)
	}
	if session.Error == nil || session.Error.Code != errorCodeProviderStartFailed {
		t.Fatalf("session error = %#v, want provider start failure", session.Error)
	}
	starts, _, _, closes := provider.counts()
	if starts != 1 || closes != 1 {
		t.Fatalf("provider calls: starts=%d closes=%d, want 1 each", starts, closes)
	}
}

func TestCreateAndStartPersistenceFailures(t *testing.T) {
	t.Run("create fails before provider starts", func(t *testing.T) {
		repository := newMemorySessionRepository()
		repository.createErr = errRepoUpdate
		manager, provider := newTestManager(t, repository, domain.AgentCapabilities{})
		if _, err := manager.CreateAndStart(context.Background(), testTask(t)); !errors.Is(err, errRepoUpdate) {
			t.Fatalf("CreateAndStart() error = %v, want repository error", err)
		}
		starts, _, _, _ := provider.counts()
		if starts != 0 {
			t.Fatalf("provider start calls = %d, want 0", starts)
		}
	})

	t.Run("starting transition fails before provider starts", func(t *testing.T) {
		repository := newMemorySessionRepository()
		repository.updateErrAt[1] = errRepoUpdate
		manager, provider := newTestManager(t, repository, domain.AgentCapabilities{})
		task := testTask(t)
		session, err := manager.Create(context.Background(), task)
		if err != nil {
			t.Fatalf("Create() error = %v", err)
		}
		if _, err := manager.Start(context.Background(), session.ID, task); !errors.Is(err, errRepoUpdate) {
			t.Fatalf("Start() error = %v, want repository error", err)
		}
		stored, _ := repository.Get(context.Background(), session.ID)
		if stored.Status != domain.SessionPending {
			t.Fatalf("stored status = %q, want pending", stored.Status)
		}
		starts, _, _, _ := provider.counts()
		if starts != 0 {
			t.Fatalf("provider start calls = %d, want 0", starts)
		}
	})

	t.Run("running transition failure closes provider and records failure", func(t *testing.T) {
		repository := newMemorySessionRepository()
		repository.updateErrAt[2] = errRepoUpdate
		manager, provider := newTestManager(t, repository, domain.AgentCapabilities{})

		session, err := manager.CreateAndStart(context.Background(), testTask(t))
		if !errors.Is(err, errRepoUpdate) {
			t.Fatalf("CreateAndStart() error = %v, want repository error", err)
		}
		if session.Status != domain.SessionFailed {
			t.Fatalf("returned status = %q, want failed", session.Status)
		}
		stored, getErr := repository.Get(context.Background(), session.ID)
		if getErr != nil {
			t.Fatalf("repository Get() error = %v", getErr)
		}
		if stored.Status != domain.SessionFailed || stored.Error == nil || stored.Error.Code != errorCodeSessionPersistFailed {
			t.Fatalf("stored session = %#v, want failed with persistence error", stored)
		}
		starts, _, _, closes := provider.counts()
		if starts != 1 || closes != 1 {
			t.Fatalf("provider calls: starts=%d closes=%d, want 1 each", starts, closes)
		}
	})
}

func TestInterruptRunningSession(t *testing.T) {
	manager, provider := newTestManager(t, newMemorySessionRepository(), domain.AgentCapabilities{Interruption: true})
	session, err := manager.CreateAndStart(context.Background(), testTask(t))
	if err != nil {
		t.Fatalf("CreateAndStart() error = %v", err)
	}

	interrupted, err := manager.Interrupt(context.Background(), session.ID)
	if err != nil {
		t.Fatalf("Interrupt() error = %v", err)
	}
	if interrupted.Status != domain.SessionInterrupted {
		t.Fatalf("status = %q, want interrupted", interrupted.Status)
	}
	_, interrupts, _, _ := provider.counts()
	if interrupts != 1 {
		t.Fatalf("provider interrupt calls = %d, want 1", interrupts)
	}
}

func TestAsyncInterruptWaitsForAuthoritativeExecutionOutcome(t *testing.T) {
	for _, test := range []struct {
		name   string
		result error
		want   domain.SessionStatus
	}{
		{name: "user cancellation", result: context.Canceled, want: domain.SessionInterrupted},
		{name: "normal completion wins", want: domain.SessionCompleted},
		{name: "provider failure wins", result: errors.New("provider failed"), want: domain.SessionFailed},
	} {
		t.Run(test.name, func(t *testing.T) {
			repository := newMemorySessionRepository()
			waiter := &waitAwareProvider{mockAgentProvider: &mockAgentProvider{name: domain.ProviderCodex, capabilities: domain.AgentCapabilities{Interruption: true}}, results: make(chan error, 1)}
			provider := &asyncInterruptProvider{waitAwareProvider: waiter, requested: make(chan struct{})}
			registry := providers.NewRegistry()
			if err := registry.Register(provider); err != nil {
				t.Fatal(err)
			}
			manager, err := NewManager(repository, registry)
			if err != nil {
				t.Fatal(err)
			}
			started, err := manager.CreateAndStart(context.Background(), testTask(t))
			if err != nil {
				t.Fatal(err)
			}
			result := make(chan domain.Session, 1)
			go func() { got, _ := manager.Interrupt(context.Background(), started.ID); result <- got }()
			<-provider.requested
			current, err := manager.Get(context.Background(), started.ID)
			if err != nil || current.Status != domain.SessionCancelling {
				t.Fatalf("status after acknowledgement = %s, %v", current.Status, err)
			}
			if provider.requests != 1 {
				t.Fatalf("request count = %d, want 1", provider.requests)
			}
			waiter.results <- test.result
			select {
			case got := <-result:
				if got.Status != test.want {
					t.Fatalf("final status = %s, want %s", got.Status, test.want)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("interrupt did not reconcile waiter outcome")
			}
		})
	}
}

func TestRepeatedAsyncInterruptIsIdempotent(t *testing.T) {
	repository := newMemorySessionRepository()
	waiter := &waitAwareProvider{mockAgentProvider: &mockAgentProvider{name: domain.ProviderCodex, capabilities: domain.AgentCapabilities{Interruption: true}}, results: make(chan error, 1)}
	provider := &asyncInterruptProvider{waitAwareProvider: waiter, requested: make(chan struct{})}
	registry := providers.NewRegistry()
	if err := registry.Register(provider); err != nil {
		t.Fatal(err)
	}
	manager, err := NewManager(repository, registry)
	if err != nil {
		t.Fatal(err)
	}
	started, err := manager.CreateAndStart(context.Background(), testTask(t))
	if err != nil {
		t.Fatal(err)
	}
	firstDone := make(chan struct{})
	go func() { _, _ = manager.Interrupt(context.Background(), started.ID); close(firstDone) }()
	<-provider.requested
	repeated, err := manager.Interrupt(context.Background(), started.ID)
	if err != nil || repeated.Status != domain.SessionCancelling {
		t.Fatalf("repeated interrupt = %s, %v", repeated.Status, err)
	}
	if provider.requests != 1 {
		t.Fatalf("request count = %d, want 1", provider.requests)
	}
	waiter.results <- context.Canceled
	select {
	case <-firstDone:
	case <-time.After(3 * time.Second):
		t.Fatal("first interrupt did not finish")
	}
}

type logNotificationWriter struct{ entries chan []byte }

func (w logNotificationWriter) Write(data []byte) (int, error) {
	w.entries <- append([]byte(nil), data...)
	return len(data), nil
}

func TestAsyncOutcomePersistenceFailureIsLogged(t *testing.T) {
	repository := newMemorySessionRepository()
	provider := &waitAwareProvider{mockAgentProvider: &mockAgentProvider{name: domain.ProviderCodex, capabilities: domain.AgentCapabilities{Interruption: true}}, results: make(chan error, 1)}
	registry := providers.NewRegistry()
	if err := registry.Register(provider); err != nil {
		t.Fatal(err)
	}
	logs := logNotificationWriter{entries: make(chan []byte, 8)}
	manager, err := NewManagerWithLogger(repository, registry, slog.New(slog.NewTextHandler(logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	started, err := manager.CreateAndStart(context.Background(), testTask(t))
	if err != nil {
		t.Fatal(err)
	}
	repository.mu.Lock()
	repository.updateErrAt[3] = errRepoUpdate
	repository.updateErrAt[4] = errRepoUpdate
	repository.updateErrAt[5] = errRepoUpdate
	repository.mu.Unlock()
	provider.results <- nil
	select {
	case entry := <-logs.entries:
		if !bytes.Contains(entry, []byte(string(started.ID))) || !bytes.Contains(entry, []byte(errRepoUpdate.Error())) {
			t.Fatalf("async persistence error was not logged: %s", entry)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("async persistence error was not logged")
	}
	repository.mu.Lock()
	delete(repository.updateErrAt, 3)
	delete(repository.updateErrAt, 4)
	delete(repository.updateErrAt, 5)
	repository.mu.Unlock()
	got, err := manager.Get(context.Background(), started.ID)
	if err != nil || got.Status != domain.SessionCompleted {
		t.Fatalf("reconciled outcome=%+v err=%v", got, err)
	}
}

func TestMultipleRetainedOutcomesReconcileAfterPersistenceRecovers(t *testing.T) {
	repository := &terminalFailRepository{memorySessionRepository: newMemorySessionRepository()}
	provider := &multiWaitProvider{mockAgentProvider: &mockAgentProvider{name: domain.ProviderCodex, capabilities: domain.AgentCapabilities{}}, outcomes: make(map[domain.SessionID]chan error)}
	registry := providers.NewRegistry()
	if err := registry.Register(provider); err != nil {
		t.Fatal(err)
	}
	manager, err := NewManager(repository, registry)
	if err != nil {
		t.Fatal(err)
	}
	sessions := make([]domain.Session, 3)
	observations := make([]*executionObservation, 3)
	for i := range sessions {
		task := testTask(t)
		task.ID = domain.TaskID(fmt.Sprintf("task-%d", i))
		started, err := manager.CreateAndStart(context.Background(), task)
		if err != nil {
			t.Fatal(err)
		}
		sessions[i] = started
		manager.observeMu.Lock()
		observations[i] = manager.observed[started.ID]
		manager.observeMu.Unlock()
		if observations[i] == nil {
			t.Fatalf("session %s has no waiter observation", started.ID)
		}
	}
	repository.setFail(true)
	for _, s := range sessions {
		provider.mu.Lock()
		ch := provider.outcomes[s.ID]
		provider.mu.Unlock()
		ch <- nil
	}
	for _, observation := range observations {
		select {
		case <-observation.done:
		case <-time.After(3 * time.Second):
			t.Fatal("observer did not finish bounded retries")
		}
	}
	manager.observeMu.Lock()
	retained := len(manager.observed)
	manager.observeMu.Unlock()
	if retained != len(sessions) {
		t.Fatalf("retained outcomes=%d, want %d", retained, len(sessions))
	}
	repository.setFail(false)
	for _, s := range sessions {
		got, err := manager.Get(context.Background(), s.ID)
		if err != nil || got.Status != domain.SessionCompleted {
			t.Fatalf("reconciled %s: session=%+v err=%v", s.ID, got, err)
		}
	}
	manager.observeMu.Lock()
	remaining := len(manager.observed)
	manager.observeMu.Unlock()
	if remaining != 0 {
		t.Fatalf("retained outcomes after successful persistence=%d, want 0", remaining)
	}
}

func TestInterruptProviderFailureLeavesSessionRunning(t *testing.T) {
	manager, provider := newTestManager(t, newMemorySessionRepository(), domain.AgentCapabilities{Interruption: true})
	session, err := manager.CreateAndStart(context.Background(), testTask(t))
	if err != nil {
		t.Fatalf("CreateAndStart() error = %v", err)
	}
	provider.interruptErr = errInterrupt

	if _, err := manager.Interrupt(context.Background(), session.ID); !errors.Is(err, errInterrupt) {
		t.Fatalf("Interrupt() error = %v, want provider error", err)
	}
	stored, err := manager.Get(context.Background(), session.ID)
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	if stored.Status != domain.SessionRunning {
		t.Fatalf("status = %q, want running after provider failure", stored.Status)
	}
}

func TestResumeRequiresCapabilityAndNonterminalState(t *testing.T) {
	manager, provider := newTestManager(t, newMemorySessionRepository(), domain.AgentCapabilities{Interruption: true})
	session, err := manager.CreateAndStart(context.Background(), testTask(t))
	if err != nil {
		t.Fatalf("CreateAndStart() error = %v", err)
	}
	waiting, err := manager.lifecycle.Transition(context.Background(), session.ID, domain.SessionWaitingForInput, nil)
	if err != nil {
		t.Fatalf("Transition() error = %v", err)
	}

	if _, err := manager.Resume(context.Background(), waiting.ID); !errors.Is(err, ErrUnsupportedCapability) {
		t.Fatalf("Resume() error = %v, want ErrUnsupportedCapability", err)
	}
	_, _, resumes, _ := provider.counts()
	if resumes != 0 {
		t.Fatalf("provider resume calls = %d, want 0", resumes)
	}

	if _, err := manager.Interrupt(context.Background(), waiting.ID); err != nil {
		t.Fatalf("Interrupt() error = %v", err)
	}
	if _, err := manager.Resume(context.Background(), waiting.ID); !errors.Is(err, domain.ErrInvalidTransition) {
		t.Fatalf("Resume() of terminal session error = %v, want ErrInvalidTransition", err)
	}
	_, _, resumes, _ = provider.counts()
	if resumes != 0 {
		t.Fatalf("provider resume calls after terminal attempt = %d, want 0", resumes)
	}
}

func TestResumeWaitingSessionWhenSupported(t *testing.T) {
	manager, provider := newTestManager(t, newMemorySessionRepository(), domain.AgentCapabilities{Resume: true})
	session, err := manager.CreateAndStart(context.Background(), testTask(t))
	if err != nil {
		t.Fatalf("CreateAndStart() error = %v", err)
	}
	waiting, err := manager.lifecycle.Transition(context.Background(), session.ID, domain.SessionWaitingForInput, nil)
	if err != nil {
		t.Fatalf("Transition() error = %v", err)
	}

	resumed, err := manager.Resume(context.Background(), waiting.ID)
	if err != nil {
		t.Fatalf("Resume() error = %v", err)
	}
	if resumed.Status != domain.SessionRunning {
		t.Fatalf("status = %q, want running", resumed.Status)
	}
	_, _, resumes, _ := provider.counts()
	if resumes != 1 {
		t.Fatalf("provider resume calls = %d, want 1", resumes)
	}
}

func TestLifecycleRejectsInvalidTransition(t *testing.T) {
	repository := newMemorySessionRepository()
	manager, _ := newTestManager(t, repository, domain.AgentCapabilities{})
	session, err := manager.Create(context.Background(), testTask(t))
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if _, err := manager.lifecycle.Transition(context.Background(), session.ID, domain.SessionCompleted, nil); !errors.Is(err, domain.ErrInvalidTransition) {
		t.Fatalf("Transition() error = %v, want ErrInvalidTransition", err)
	}
	stored, _ := repository.Get(context.Background(), session.ID)
	if stored.Status != domain.SessionPending {
		t.Fatalf("stored status = %q, want pending", stored.Status)
	}
}

func TestCloseReleasesProviderAndInterruptsActiveSession(t *testing.T) {
	manager, provider := newTestManager(t, newMemorySessionRepository(), domain.AgentCapabilities{})
	session, err := manager.CreateAndStart(context.Background(), testTask(t))
	if err != nil {
		t.Fatalf("CreateAndStart() error = %v", err)
	}
	if err := manager.Close(context.Background(), session.ID); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	stored, err := manager.Get(context.Background(), session.ID)
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	if stored.Status != domain.SessionInterrupted {
		t.Fatalf("status = %q, want interrupted", stored.Status)
	}
	_, _, _, closes := provider.counts()
	if closes != 1 {
		t.Fatalf("provider close calls = %d, want 1", closes)
	}
}

func TestConcurrentStartOfRunningSessionDoesNotRestartProvider(t *testing.T) {
	manager, provider := newTestManager(t, newMemorySessionRepository(), domain.AgentCapabilities{})
	task := testTask(t)
	session, err := manager.CreateAndStart(context.Background(), task)
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		session domain.Session
		err     error
	}
	results := make(chan result, 2)
	for i := 0; i < 2; i++ {
		go func() {
			got, err := manager.Start(context.Background(), session.ID, task)
			results <- result{session: got, err: err}
		}()
	}
	for i := 0; i < 2; i++ {
		got := <-results
		if got.err != nil {
			t.Fatalf("Start() error = %v", got.err)
		}
		if got.session.Status != domain.SessionRunning {
			t.Fatalf("returned status = %q, want running", got.session.Status)
		}
	}
	starts, _, _, _ := provider.counts()
	if starts != 1 {
		t.Fatalf("provider start calls = %d, want 1", starts)
	}
}
func TestConcurrentInterruptIsSerializedPerSession(t *testing.T) {
	manager, provider := newTestManager(t, newMemorySessionRepository(), domain.AgentCapabilities{Interruption: true})
	session, err := manager.CreateAndStart(context.Background(), testTask(t))
	if err != nil {
		t.Fatalf("CreateAndStart() error = %v", err)
	}
	provider.interruptEntered = make(chan struct{}, 1)
	interruptRelease := make(chan struct{})
	provider.interruptRelease = interruptRelease

	results := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			_, err := manager.Interrupt(context.Background(), session.ID)
			results <- err
		}()
		if i == 0 {
			<-provider.interruptEntered
		}
	}
	close(interruptRelease)
	for i := 0; i < 2; i++ {
		if err := <-results; err != nil {
			t.Fatalf("Interrupt() error = %v", err)
		}
	}
	_, interrupts, _, _ := provider.counts()
	if interrupts != 1 {
		t.Fatalf("provider interrupt calls = %d, want 1", interrupts)
	}
}

func TestSessionLockerCancellationAndDifferentSessionScope(t *testing.T) {
	locks := newSessionLocker()
	firstUnlock, err := locks.acquire(context.Background(), "session-a")
	if err != nil {
		t.Fatalf("first acquire() error = %v", err)
	}
	otherUnlock, err := locks.acquire(context.Background(), "session-b")
	if err != nil {
		t.Fatalf("different session acquire() error = %v", err)
	}
	otherUnlock()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := locks.acquire(ctx, "session-a"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled acquire() error = %v, want context.Canceled", err)
	}
	firstUnlock()
}

func TestCreateValidatesTask(t *testing.T) {
	manager, _ := newTestManager(t, newMemorySessionRepository(), domain.AgentCapabilities{})
	task := testTask(t)
	task.WorkingDirectory = filepath.Join("relative", "path")
	if _, err := manager.Create(context.Background(), task); !errors.Is(err, domain.ErrInvalidTask) {
		t.Fatalf("Create() error = %v, want ErrInvalidTask", err)
	}
}

func TestGetMissingSessionPreservesDomainError(t *testing.T) {
	manager, _ := newTestManager(t, newMemorySessionRepository(), domain.AgentCapabilities{})
	if _, err := manager.Get(context.Background(), "missing"); !errors.Is(err, domain.ErrSessionNotFound) {
		t.Fatalf("Get() error = %v, want domain.ErrSessionNotFound", err)
	}
}

func TestCloseFailureDoesNotMarkSessionInterrupted(t *testing.T) {
	manager, provider := newTestManager(t, newMemorySessionRepository(), domain.AgentCapabilities{})
	session, err := manager.CreateAndStart(context.Background(), testTask(t))
	if err != nil {
		t.Fatalf("CreateAndStart() error = %v", err)
	}
	provider.closeErr = errors.New("provider close failed")

	if err := manager.Close(context.Background(), session.ID); err == nil {
		t.Fatal("Close() error = nil, want provider close error")
	}
	stored, err := manager.Get(context.Background(), session.ID)
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	if stored.Status != domain.SessionRunning {
		t.Fatalf("status = %q, want running after close failure", stored.Status)
	}
}

type usageProvider struct {
	*waitAwareProvider
	usage domain.TokenUsage
}

func (p *usageProvider) Usage(ports.SessionRef) (domain.TokenUsage, bool) { return p.usage, true }

func TestReportedUsageIsPersistedEvenWhenFirstWritesFail(t *testing.T) {
	for _, failFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("failFirst=%v", failFirst), func(t *testing.T) {
			repository := &terminalFailRepository{memorySessionRepository: newMemorySessionRepository()}
			want := domain.TokenUsage{InputTokens: 100, CachedInputTokens: 60, OutputTokens: 20}
			provider := &usageProvider{waitAwareProvider: &waitAwareProvider{mockAgentProvider: &mockAgentProvider{name: domain.ProviderCodex}, results: make(chan error, 1)}, usage: want}
			registry := providers.NewRegistry()
			if err := registry.Register(provider); err != nil {
				t.Fatal(err)
			}
			manager, err := NewManager(repository, registry)
			if err != nil {
				t.Fatal(err)
			}
			started, err := manager.CreateAndStart(context.Background(), testTask(t))
			if err != nil {
				t.Fatal(err)
			}
			manager.observeMu.Lock()
			observation := manager.observed[started.ID]
			manager.observeMu.Unlock()
			repository.setFail(failFirst)
			// A failed run still spent tokens, so its usage must be kept too.
			provider.results <- errors.New("exit code 1")
			select {
			case <-observation.done:
			case <-time.After(3 * time.Second):
				t.Fatal("outcome was not observed")
			}
			repository.setFail(false)
			got, err := manager.Get(context.Background(), started.ID)
			if err != nil || got.Status != domain.SessionFailed || got.Usage == nil || *got.Usage != want {
				t.Fatalf("session = %+v, usage = %+v, err = %v", got, got.Usage, err)
			}
		})
	}
}

func TestStartWithMemoryRecordsSuppliedRecords(t *testing.T) {
	record := memory.Result{Memory: domain.Memory{ID: "m1", Content: "use tabs"}, Score: 7, Reasons: []string{"match"}}
	for _, test := range []struct {
		name       string
		result     memory.TaskContext
		wantStatus string
		wantItems  int
	}{
		{name: "supplied", result: memory.TaskContext{Results: []memory.Result{record}, Text: "use tabs", MaxBytes: 100}, wantStatus: "supplied", wantItems: 1},
		{name: "no matches", result: memory.TaskContext{MaxBytes: 100}, wantStatus: "no_matches"},
		{name: "over budget", result: memory.TaskContext{MaxBytes: 1, Truncated: true}, wantStatus: "over_budget"},
		{name: "memory disabled", result: memory.TaskContext{}},
	} {
		t.Run(test.name, func(t *testing.T) {
			repository := newMemorySessionRepository()
			registry := providers.NewRegistry()
			if err := registry.Register(&mockAgentProvider{name: domain.ProviderCodex}); err != nil {
				t.Fatal(err)
			}
			manager, err := NewManager(repository, registry)
			if err != nil {
				t.Fatal(err)
			}
			task := testTask(t)
			created, err := manager.Create(context.Background(), task)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := manager.StartWithMemory(context.Background(), created.ID, task, test.result); err != nil {
				t.Fatal(err)
			}
			trace, saved := repository.traces[created.ID]
			if saved != (test.wantStatus != "") {
				t.Fatalf("trace saved = %v: %+v", saved, trace)
			}
			if trace.Status != test.wantStatus || len(trace.Items) != test.wantItems || trace.SuppliedToAdapter != (test.wantItems > 0) {
				t.Fatalf("trace = %+v", trace)
			}
		})
	}
}

func TestContinuationResolvesEndedConversation(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	add := func(r *memorySessionRepository, id, native string, status domain.SessionStatus, input int64) {
		t.Helper()
		if err := r.Create(ctx, domain.Session{ID: domain.SessionID(id), TaskID: "old", Provider: domain.ProviderCodex, NativeProviderSessionID: native, Status: status, CreatedAt: now, UpdatedAt: now, Usage: &domain.TokenUsage{InputTokens: input}}); err != nil {
			t.Fatal(err)
		}
	}
	repository := newMemorySessionRepository()
	add(repository, "first", "thread", domain.SessionCompleted, 100)
	add(repository, "second", "thread", domain.SessionCompleted, 40)
	add(repository, "unrelated", "other", domain.SessionCompleted, 7)
	add(repository, "active", "busy", domain.SessionRunning, 0)
	add(repository, "never-started", "", domain.SessionFailed, 0)
	manager, _ := newTestManager(t, repository, domain.AgentCapabilities{Continuation: true})
	task := testTask(t)
	task.ContinueSessionID = "second"
	got, err := manager.continuation(ctx, task)
	if err != nil || got.NativeProviderSessionID != "thread" || got.PriorUsage.InputTokens != 140 {
		t.Fatalf("continuation = %+v, %v", got, err)
	}
	for id, want := range map[domain.SessionID]error{"active": domain.ErrInvalidTransition, "never-started": domain.ErrInvalidTask, "missing": domain.ErrSessionNotFound} {
		task.ContinueSessionID = id
		if _, err := manager.Create(ctx, task); !errors.Is(err, want) {
			t.Errorf("Create(continue %s) error = %v, want %v", id, err, want)
		}
	}
	unsupported, _ := newTestManager(t, repository, domain.AgentCapabilities{})
	task.ContinueSessionID = "second"
	if _, err := unsupported.Create(ctx, task); !errors.Is(err, ErrUnsupportedCapability) {
		t.Errorf("unsupported provider error = %v", err)
	}
}

type liveUsageProvider struct{ *mockAgentProvider }

func (liveUsageProvider) Usage(ports.SessionRef) (domain.TokenUsage, bool) {
	return domain.TokenUsage{InputTokens: 7}, true
}

func TestGetReportsUsageOfRunningSessionWithoutSavingIt(t *testing.T) {
	repository := newMemorySessionRepository()
	registry := providers.NewRegistry()
	if err := registry.Register(liveUsageProvider{&mockAgentProvider{name: domain.ProviderCodex}}); err != nil {
		t.Fatal(err)
	}
	manager, err := NewManager(repository, registry)
	if err != nil {
		t.Fatal(err)
	}
	started, err := manager.CreateAndStart(context.Background(), testTask(t))
	if err != nil {
		t.Fatal(err)
	}
	got, err := manager.Get(context.Background(), started.ID)
	if err != nil || got.Usage == nil || got.Usage.InputTokens != 7 {
		t.Fatalf("Get() = %+v, %v", got, err)
	}
	if stored, err := repository.Get(context.Background(), started.ID); err != nil || stored.Usage != nil {
		t.Fatalf("stored usage = %+v, %v", stored.Usage, err)
	}
}
