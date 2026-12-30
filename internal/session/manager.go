package session

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
	"github.com/Imkumar80/agent-orchestrator-/internal/failure"
	"github.com/Imkumar80/agent-orchestrator-/internal/memory"
	"github.com/Imkumar80/agent-orchestrator-/internal/ports"
	"github.com/Imkumar80/agent-orchestrator-/internal/providers"
	"github.com/Imkumar80/agent-orchestrator-/internal/redact"
)

const (
	errorCodeProviderUnavailable    = "provider_unavailable"
	errorCodeProviderStartFailed    = "provider_start_failed"
	errorCodeSessionPersistFailed   = "session_persistence_failed"
	errorCodeInvalidProviderSession = "invalid_provider_session"
	errorCodeForced                 = "cancellation_forced"
)

// Manager coordinates durable sessions with registered agent providers.
type Manager struct {
	repository         ports.SessionRepository
	registry           *providers.Registry
	locks              *sessionLocker
	lifecycle          *LifecycleManager
	now                func() time.Time
	newID              func() (domain.SessionID, error)
	logger             *slog.Logger
	observeMu          sync.Mutex
	observed           map[domain.SessionID]*executionObservation
	operationMu        sync.Mutex
	operations         map[domain.SessionID]*sessionOperation
	ackMu              sync.Mutex
	acknowledged       map[domain.SessionID]bool
	ackStatus          map[domain.SessionID]string
	shutdownMu         sync.Mutex
	stoppedDuringStart map[domain.SessionID]bool
	startCancelMu      sync.Mutex
	startCancelErrors  map[domain.SessionID]error
}

type executionObservation struct {
	done     chan struct{}
	once     sync.Once
	ref      ports.SessionRef
	outcome  error
	usage    *domain.TokenUsage
	lastErr  error
	finished bool
}

type sessionOperation struct {
	kind string
	done chan struct{}
	once sync.Once
}

// NewManager creates a session manager using the given repository and registry.
func NewManager(repository ports.SessionRepository, registry *providers.Registry) (*Manager, error) {
	return NewManagerWithLogger(repository, registry, slog.Default())
}

// NewManagerWithLogger creates a manager that reports asynchronous lifecycle
// persistence failures through the application's logger.
func NewManagerWithLogger(repository ports.SessionRepository, registry *providers.Registry, logger *slog.Logger) (*Manager, error) {
	if repository == nil || registry == nil {
		return nil, ErrInvalidDependency
	}
	if logger == nil {
		logger = slog.Default()
	}
	locks := newSessionLocker()
	now := func() time.Time { return time.Now().UTC() }
	lifecycle := newLifecycleManager(repository, locks, now)
	return &Manager{
		repository: repository,
		registry:   registry,
		locks:      locks,
		lifecycle:  lifecycle,
		now:        now,
		newID:      newSessionID,
		logger:     logger,
		observed:   make(map[domain.SessionID]*executionObservation), operations: make(map[domain.SessionID]*sessionOperation), acknowledged: make(map[domain.SessionID]bool), ackStatus: make(map[domain.SessionID]string), stoppedDuringStart: make(map[domain.SessionID]bool), startCancelErrors: make(map[domain.SessionID]error),
	}, nil
}

// ErrTaskExists is returned by Create together with the session that an earlier,
// identical request for the task created. That session must not be started again.
var ErrTaskExists = errors.New("task already has a session")

// requestHash identifies what a task asks for, without its creation time.
func requestHash(task domain.Task) string {
	task.CreatedAt = time.Time{}
	raw, _ := json.Marshal(task) // strings and a time cannot fail
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// ExistingSession returns the session an identical earlier request created. A
// task ID reused for a different request returns domain.ErrTaskConflict.
func (m *Manager) ExistingSession(ctx context.Context, task domain.Task) (domain.Session, bool, error) {
	store, ok := m.repository.(ports.TaskSessionStore)
	if !ok {
		return domain.Session{}, false, nil
	}
	return store.SessionForTask(ctx, task.ID, requestHash(task))
}

// Create validates a task and persists a new pending session. If the task
// already has one, that session is returned with ErrTaskExists.
func (m *Manager) Create(ctx context.Context, task domain.Task) (domain.Session, error) {
	if m == nil || m.repository == nil {
		return domain.Session{}, ErrInvalidDependency
	}
	if err := ctx.Err(); err != nil {
		return domain.Session{}, err
	}
	if err := task.Validate(); err != nil {
		return domain.Session{}, err
	}
	// First, because a repeated request must not be judged by the effects of the
	// original one, such as its continued conversation now being active.
	if existing, found, err := m.ExistingSession(ctx, task); err != nil {
		return domain.Session{}, err
	} else if found {
		return existing, ErrTaskExists
	}
	if _, err := m.continuation(ctx, task); err != nil {
		return domain.Session{}, err
	}
	id, err := m.newID()
	if err != nil {
		return domain.Session{}, err
	}
	now := m.now().UTC()
	session := domain.Session{
		ID:        id,
		TaskID:    task.ID,
		Provider:  task.Provider,
		Status:    domain.SessionPending,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := session.Validate(); err != nil {
		return domain.Session{}, err
	}
	if store, ok := m.repository.(ports.TaskSessionStore); ok {
		stored, created, err := store.CreateForTask(ctx, session, requestHash(task))
		if err != nil {
			return domain.Session{}, fmt.Errorf("create session for task %q: %w", task.ID, err)
		}
		if !created {
			return stored, ErrTaskExists
		}
		return stored, nil
	}
	if err := m.repository.Create(ctx, session); err != nil {
		return domain.Session{}, fmt.Errorf("create session for task %q: %w", task.ID, err)
	}
	return session, nil
}

// continuation resolves the ended session a task continues, or returns nil when
// the task starts a new conversation.
func (m *Manager) continuation(ctx context.Context, task domain.Task) (*ports.Continuation, error) {
	if task.ContinueSessionID == "" {
		return nil, nil
	}
	if m.registry == nil {
		return nil, ErrInvalidDependency
	}
	provider, err := m.registry.Get(task.Provider)
	if err != nil {
		return nil, err
	}
	if !provider.Capabilities().Continuation {
		return nil, fmt.Errorf("%w: provider %q cannot continue a session", ErrUnsupportedCapability, task.Provider)
	}
	previous, err := m.get(ctx, task.ContinueSessionID)
	if err != nil {
		return nil, err
	}
	if previous.Provider != task.Provider || previous.NativeProviderSessionID == "" {
		return nil, fmt.Errorf("%w: session %q cannot be continued by provider %q", domain.ErrInvalidTask, previous.ID, task.Provider)
	}
	sessions, err := m.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("list sessions to continue %q: %w", previous.ID, err)
	}
	result := &ports.Continuation{NativeProviderSessionID: previous.NativeProviderSessionID}
	for _, item := range sessions {
		if item.Provider != previous.Provider || item.NativeProviderSessionID != previous.NativeProviderSessionID {
			continue
		}
		if !item.Status.Terminal() {
			return nil, fmt.Errorf("%w: session %q is still active", domain.ErrInvalidTransition, item.ID)
		}
		if item.Usage != nil {
			result.PriorUsage = result.PriorUsage.Add(*item.Usage)
		}
	}
	return result, nil
}

// CreateAndStart creates a durable session before starting its provider.
// On provider failure it returns the persisted failed session with the cause.
func (m *Manager) CreateAndStart(ctx context.Context, task domain.Task) (domain.Session, error) {
	return m.CreateAndStartWithContext(ctx, task, "")
}

// CreateAndStartWithContext passes optional provider-neutral reference context
// through the existing provider request without changing the user task.
func (m *Manager) CreateAndStartWithContext(ctx context.Context, task domain.Task, memoryContext string) (domain.Session, error) {
	session, err := m.Create(ctx, task)
	if errors.Is(err, ErrTaskExists) {
		return session, nil
	}
	if err != nil {
		return domain.Session{}, err
	}
	return m.StartWithContext(ctx, session.ID, task, memoryContext)
}

// Start starts a pending session. The task is supplied because the repository
// stores sessions only; its ID and provider must match the persisted session.
// Repeated calls for an already running or waiting session are harmless.
func (m *Manager) Start(ctx context.Context, id domain.SessionID, task domain.Task) (domain.Session, error) {
	return m.StartWithContext(ctx, id, task, "")
}

// StartWithContext starts a session with optional provider-neutral memory references.
func (m *Manager) StartWithContext(ctx context.Context, id domain.SessionID, task domain.Task, memoryContext string) (domain.Session, error) {
	return m.start(ctx, id, task, memoryContext, nil)
}

// StartWithMemory starts a session with retrieved memory and records exactly
// which records were supplied. Disabled memory leaves no trace.
func (m *Manager) StartWithMemory(ctx context.Context, id domain.SessionID, task domain.Task, result memory.TaskContext) (domain.Session, error) {
	if result.MaxBytes == 0 {
		return m.start(ctx, id, task, result.Text, nil)
	}
	return m.start(ctx, id, task, result.Text, memoryTrace(result))
}

func memoryTrace(result memory.TaskContext) *domain.SessionMemoryTrace {
	trace := &domain.SessionMemoryTrace{
		Status:            "no_matches",
		MaxBytes:          result.MaxBytes,
		Truncated:         result.Truncated,
		SuppliedToAdapter: result.Text != "",
		Items:             make([]domain.SessionMemoryItem, 0, len(result.Results)),
	}
	if trace.SuppliedToAdapter {
		trace.Status = "supplied"
	} else if result.Truncated {
		trace.Status = "over_budget"
	}
	for i, item := range result.Results {
		trace.Items = append(trace.Items, domain.SessionMemoryItem{
			ID: item.Memory.ID, Content: item.Memory.Content, Metadata: json.RawMessage(item.Memory.Metadata),
			Reasons: item.Reasons, Score: item.Score, Order: i + 1,
		})
	}
	return trace
}

func (m *Manager) start(ctx context.Context, id domain.SessionID, task domain.Task, memoryContext string, trace *domain.SessionMemoryTrace) (domain.Session, error) {
	if m == nil || m.repository == nil || m.registry == nil {
		return domain.Session{}, ErrInvalidDependency
	}
	if err := task.Validate(); err != nil {
		return domain.Session{}, err
	}
	continuation, err := m.continuation(ctx, task)
	if err != nil {
		return domain.Session{}, err
	}
	unlock, err := m.locks.acquire(ctx, id)
	if err != nil {
		return domain.Session{}, fmt.Errorf("lock session %q for start: %w", id, err)
	}
	defer func() {
		if unlock != nil {
			unlock()
		}
	}()
	session, err := m.get(ctx, id)
	if err != nil {
		return domain.Session{}, err
	}
	if task.ID != session.TaskID || task.Provider != session.Provider {
		return session, fmt.Errorf("%w: task %q/provider %q do not match session", ErrTaskSessionMismatch, task.ID, task.Provider)
	}
	if session.Status == domain.SessionRunning || session.Status == domain.SessionWaitingForInput {
		return session, nil
	}
	if session.Status != domain.SessionPending {
		return session, fmt.Errorf("%w: cannot start session %q from %q", domain.ErrInvalidTransition, id, session.Status)
	}

	starting, err := m.lifecycle.transitionLocked(ctx, session, domain.SessionStarting, nil, nil)
	if err != nil {
		unlock()
		unlock = nil
		return session, err
	}
	m.operationMu.Lock()
	op := &sessionOperation{kind: "start", done: make(chan struct{})}
	m.operations[id] = op
	m.operationMu.Unlock()
	defer m.finishOperation(id, op)
	unlock()
	unlock = nil
	provider, err := m.registry.Get(starting.Provider)
	if err != nil {
		cause := fmt.Errorf("resolve provider %q: %w", starting.Provider, err)
		return m.failIfStarting(ctx, starting.ID, cause, errorCodeProviderUnavailable, fmt.Sprintf("provider %q is unavailable", starting.Provider))
	}

	if trace != nil {
		if err := m.repository.SaveMemoryTrace(ctx, starting.ID, *trace); err != nil {
			m.logger.Warn("could not save session memory trace", "session_id", starting.ID, "error", err)
		}
	}
	ref, startErr := provider.Start(ctx, ports.StartRequest{SessionID: starting.ID, Task: task, MemoryContext: memoryContext, Continue: continuation})
	if startErr != nil {
		cleanupRef := ports.SessionRef{
			SessionID:               starting.ID,
			NativeProviderSessionID: ref.NativeProviderSessionID,
		}
		cleanupErr := closeProviderForCleanup(ctx, provider, cleanupRef)
		release(provider, cleanupRef)
		cause := fmt.Errorf("start provider %q: %w", starting.Provider, startErr)
		if cleanupErr != nil {
			cause = errors.Join(cause, fmt.Errorf("clean up failed provider start: %w", cleanupErr))
		}
		return m.failIfStarting(ctx, starting.ID, cause, errorCodeProviderStartFailed, withReason(fmt.Sprintf("provider %q failed to start the session", starting.Provider), startErr))
	}
	if ref.SessionID != starting.ID {
		cause := fmt.Errorf("%w: got session ID %q, want %q", ErrInvalidProviderSession, ref.SessionID, starting.ID)
		cleanupRef := ports.SessionRef{
			SessionID:               starting.ID,
			NativeProviderSessionID: ref.NativeProviderSessionID,
		}
		cleanupErr := closeProviderForCleanup(ctx, provider, cleanupRef)
		if cleanupErr != nil {
			cause = errors.Join(cause, fmt.Errorf("clean up invalid provider session: %w", cleanupErr))
		}
		return m.failIfStarting(ctx, starting.ID, cause, errorCodeInvalidProviderSession, "provider returned a session reference with a mismatched session ID")
	}

	unlock, err = m.locks.acquire(context.Background(), id)
	if err != nil {
		_ = closeProviderForCleanup(ctx, provider, ref)
		return starting, err
	}
	current, getErr := m.get(context.Background(), id)
	if getErr != nil {
		unlock()
		_ = closeProviderForCleanup(ctx, provider, ref)
		return starting, getErr
	}
	if current.Status == domain.SessionStarting {
		current, err = m.lifecycle.transitionLocked(context.Background(), current, domain.SessionRunning, nil, func(updated *domain.Session) { updated.NativeProviderSessionID = ref.NativeProviderSessionID })
	} else if current.Status == domain.SessionCancelling {
		current, err = m.persistNativeRefLocked(context.Background(), current, ref.NativeProviderSessionID)
	}
	lateTerminal := current.Status.Terminal()
	unlock()
	unlock = nil
	if err != nil {
		cleanupErr := closeProviderForCleanup(ctx, provider, ref)
		if cleanupErr == nil && current.Status == domain.SessionCancelling {
			terminal, terminalErr := m.finishCancellation(context.Background(), id)
			return terminal, errors.Join(err, terminalErr)
		}
		if cleanupErr == nil && current.Status == domain.SessionStarting {
			failed, failureErr := m.failLocked(context.Background(), current, err, errorCodeSessionPersistFailed, "could not persist the provider-started session")
			return failed, failureErr
		}
		return current, errors.Join(err, cleanupErr)
	}
	if lateTerminal {
		cleanupErr := closeProviderForCleanup(ctx, provider, ref)
		return current, cleanupErr
	}
	if waiter, ok := provider.(ports.AgentExecutionWaiter); ok {
		observation := &executionObservation{done: make(chan struct{}), ref: ref}
		m.observeMu.Lock()
		if m.observed[ref.SessionID] == nil {
			m.observed[ref.SessionID] = observation
		}
		m.observeMu.Unlock()
		go m.observeExecution(context.Background(), waiter, ref)
	}
	if current.Status == domain.SessionCancelling {
		var stopErr error
		if current.Error != nil && current.Error.Code == "application_shutdown" {
			stopErr = closeProviderForCleanup(ctx, provider, ref)
			if stopErr == nil {
				m.shutdownMu.Lock()
				m.stoppedDuringStart[id] = true
				m.shutdownMu.Unlock()
			}
		} else if requester, ok := provider.(ports.AgentInterruptRequester); ok {
			stopErr = requester.RequestInterrupt(ctx, ref)
			if stopErr == nil {
				m.recordAcknowledgement(id, "acknowledged")
			}
		} else {
			stopErr = provider.Interrupt(ctx, ref)
			if stopErr == nil {
				m.recordAcknowledgement(id, "acknowledged")
			}
		}
		if stopErr != nil && current.Error != nil && current.Error.Code == "user_cancelled" {
			status := "rejected"
			if errors.Is(stopErr, context.DeadlineExceeded) {
				status = "timed_out"
			} else if errors.Is(stopErr, context.Canceled) {
				status = "unknown"
			}
			m.recordAcknowledgement(id, status)
		}
		if stopErr != nil && current.Error != nil && current.Error.Code == "user_cancelled" && !errors.Is(stopErr, context.Canceled) && !errors.Is(stopErr, context.DeadlineExceeded) {
			_, rollbackErr := m.rollbackCancellation(context.Background(), id, domain.SessionRunning)
			stopErr = errors.Join(stopErr, rollbackErr)
		}
		if current.Error != nil && current.Error.Code == "user_cancelled" {
			m.startCancelMu.Lock()
			m.startCancelErrors[id] = stopErr
			m.startCancelMu.Unlock()
		}
		if stopErr != nil {
			return current, fmt.Errorf("provider started after cancellation; stop request failed: %w", stopErr)
		}
		if _, hasWaiter := provider.(ports.AgentExecutionWaiter); !hasWaiter {
			current, err = m.finishCancellation(context.Background(), id)
		}
	}
	m.finishOperation(id, op)
	return current, err
}

func (m *Manager) finishOperation(id domain.SessionID, op *sessionOperation) {
	op.once.Do(func() {
		m.operationMu.Lock()
		if m.operations[id] == op {
			delete(m.operations, id)
		}
		close(op.done)
		m.operationMu.Unlock()
	})
}

func (m *Manager) waitOperation(ctx context.Context, id domain.SessionID) error {
	m.operationMu.Lock()
	op := m.operations[id]
	m.operationMu.Unlock()
	if op == nil {
		return nil
	}
	select {
	case <-op.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (m *Manager) operationInProgress(id domain.SessionID) bool {
	m.operationMu.Lock()
	defer m.operationMu.Unlock()
	return m.operations[id] != nil
}

func (m *Manager) failIfStarting(ctx context.Context, id domain.SessionID, cause error, code, message string) (domain.Session, error) {
	u, err := m.locks.acquire(context.Background(), id)
	if err != nil {
		return domain.Session{}, errors.Join(cause, err)
	}
	defer u()
	current, err := m.get(context.Background(), id)
	if err != nil {
		return domain.Session{}, errors.Join(cause, err)
	}
	if current.Status != domain.SessionStarting && current.Status != domain.SessionCancelling {
		return current, cause
	}
	return m.failLocked(context.Background(), current, cause, code, message)
}

func (m *Manager) persistNativeRefLocked(ctx context.Context, current domain.Session, native string) (domain.Session, error) {
	updated := current
	updated.NativeProviderSessionID = native
	updated.UpdatedAt = orderedSessionTime(m.now(), current.UpdatedAt)
	if err := updated.Validate(); err != nil {
		return current, err
	}
	if err := m.repository.Update(ctx, updated); err != nil {
		return current, fmt.Errorf("persist provider session reference: %w", err)
	}
	return updated, nil
}

// observeExecution persists a provider's exit outcome without depending on
// provider-specific event names or payloads. Providers without the optional
// waiter capability retain the existing lifecycle behavior.
func (m *Manager) observeExecution(ctx context.Context, waiter ports.AgentExecutionWaiter, ref ports.SessionRef) {
	err := waiter.Wait(ctx, ref)
	var usage *domain.TokenUsage
	if reporter, ok := waiter.(ports.AgentUsageReporter); ok {
		if reported, found := reporter.Usage(ref); found {
			usage = &reported
		}
	}
	m.observeMu.Lock()
	observation := m.observed[ref.SessionID]
	if observation != nil {
		observation.outcome = err
		observation.usage = usage
		observation.finished = true
	}
	m.observeMu.Unlock()
	var persistErr error
	for attempt := 0; attempt < 3; attempt++ {
		observeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		persistErr = m.persistObservedOutcome(observeCtx, ref.SessionID, err, usage)
		cancel()
		if persistErr == nil {
			m.observeMu.Lock()
			delete(m.observed, ref.SessionID)
			m.observeMu.Unlock()
			release(waiter, ref)
			break
		}
		m.logger.Warn("asynchronous session outcome persistence attempt failed", "session_id", ref.SessionID, "attempt", attempt+1, "error", persistErr)
		if attempt < 2 {
			time.Sleep(time.Duration(25<<attempt) * time.Millisecond)
		}
	}
	if persistErr != nil {
		m.observeMu.Lock()
		if observation != nil {
			observation.lastErr = persistErr
			observation.once.Do(func() { close(observation.done) })
		}
		m.observeMu.Unlock()
		m.logger.Error("could not persist asynchronous session outcome after bounded retries; outcome retained for reconciliation", "session_id", ref.SessionID, "error", persistErr)
		return
	}
	if observation != nil {
		observation.once.Do(func() { close(observation.done) })
	}
}

func (m *Manager) persistObservedOutcome(ctx context.Context, id domain.SessionID, err error, usage *domain.TokenUsage) error {
	u, lockErr := m.locks.acquire(ctx, id)
	if lockErr != nil {
		return lockErr
	}
	defer u()
	current, getErr := m.get(ctx, id)
	if getErr != nil {
		return getErr
	}
	if current.Status.Terminal() {
		return nil
	}
	next := domain.SessionCompleted
	var failure *domain.ErrorInfo
	var forced ports.ProviderForcedStop
	if current.Status == domain.SessionCancelling && current.Error != nil && errors.As(err, &forced) && forced.ForcedStop() {
		// Stopped as requested, but not by the agent's own doing.
		next = domain.SessionInterrupted
		failure = &domain.ErrorInfo{Code: errorCodeForced, Message: current.Error.Message + "; the agent ignored it, so its process was terminated"}
	} else if errors.Is(err, context.Canceled) {
		if current.Status == domain.SessionCancelling && current.Error != nil {
			next = domain.SessionInterrupted
			failure = current.Error
		} else {
			next = domain.SessionFailed
			failure = &domain.ErrorInfo{Code: "provider_execution_failed", Message: "provider execution stopped without a recorded cancellation request"}
		}
	} else if errors.Is(err, context.DeadlineExceeded) {
		next = domain.SessionFailed
		failure = &domain.ErrorInfo{Code: "provider_execution_timeout", Message: "provider execution exceeded its time limit"}
	} else if err != nil {
		next = domain.SessionFailed
		failure = &domain.ErrorInfo{Code: "provider_execution_failed", Message: withReason(fmt.Sprintf("provider %q failed", current.Provider), err)}
	}
	_, err = m.lifecycle.transitionLocked(ctx, current, next, failure, func(updated *domain.Session) { updated.Usage = usage })
	if err == nil {
		m.clearShutdownStart(id)
		if next == domain.SessionFailed {
			// The message may quote the agent, so only the code is logged.
			m.logger.Warn("agent session failed", "session_id", id, "provider", current.Provider, "error_code", failure.Code)
		}
	}
	return err
}

// release lets the provider drop its state for an execution whose outcome is
// stored. The parameter is a provider or its waiter capability.
func release(provider any, ref ports.SessionRef) {
	if releaser, ok := provider.(ports.AgentExecutionReleaser); ok {
		releaser.Release(ref)
	}
}

func withReason(message string, err error) string {
	text := ""
	var reason ports.ProviderFailureReason
	var startup *ports.ProviderStartupError
	if errors.As(err, &reason) {
		text = reason.ProviderFailureReason()
	} else if errors.As(err, &startup) {
		text = startup.OSErrorSummary
	}
	if text = boundedFailureReason(text); text != "" {
		message += ": " + text
		if cause, action := failure.Explain(text); cause != "" {
			message += "\nCause: " + cause + "\nSuggested action: " + action
		}
	}
	return message
}

// urlLogin is the user name and password in an address such as a proxy's.
var urlLogin = regexp.MustCompile(`://[^/\s]+@`)

func boundedFailureReason(reason string) string {
	reason = strings.ToValidUTF8(reason, "�")
	reason = redact.Error(reason)
	// Agent text must not control the terminal. What is left of a terminal code can
	// look like the start of a value, so redact again.
	reason = strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && unicode.In(r, unicode.Cc, unicode.Cf) {
			return -1
		}
		return r
	}, reason)
	reason = redact.Error(reason)
	reason = urlLogin.ReplaceAllString(reason, "://[redacted]@")
	reason = strings.TrimSpace(reason)
	runes := []rune(reason)
	if len(runes) > 500 {
		reason = string(runes[:500])
	}
	return reason
}

func (m *Manager) clearShutdownStart(id domain.SessionID) {
	m.shutdownMu.Lock()
	delete(m.stoppedDuringStart, id)
	m.shutdownMu.Unlock()
}

// Get retrieves a validated session snapshot.
func (m *Manager) Get(ctx context.Context, id domain.SessionID) (domain.Session, error) {
	if m == nil || m.repository == nil {
		return domain.Session{}, ErrInvalidDependency
	}
	m.observeMu.Lock()
	observation := m.observed[id]
	finished := observation != nil && observation.finished
	var outcome error
	var usage *domain.TokenUsage
	if observation != nil {
		outcome = observation.outcome
		usage = observation.usage
	}
	m.observeMu.Unlock()
	if finished {
		reconcileCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := m.persistObservedOutcome(reconcileCtx, id, outcome, usage)
		cancel()
		if err == nil {
			m.observeMu.Lock()
			if m.observed[id] == observation {
				delete(m.observed, id)
			}
			m.observeMu.Unlock()
			if current, getErr := m.get(ctx, id); getErr == nil && m.registry != nil {
				if provider, getErr := m.registry.Get(current.Provider); getErr == nil {
					release(provider, observation.ref)
				}
			}
		} else {
			m.observeMu.Lock()
			if m.observed[id] == observation {
				observation.lastErr = err
			}
			m.observeMu.Unlock()
			m.logger.Error("could not reconcile retained provider outcome", "session_id", id, "error", err)
		}
	}
	current, err := m.get(ctx, id)
	if err != nil || current.Status.Terminal() || m.registry == nil {
		return current, err
	}
	// Usage so far, for callers that watch a running session. It is not saved.
	if provider, err := m.registry.Get(current.Provider); err == nil {
		if reporter, ok := provider.(ports.AgentUsageReporter); ok {
			if usage, found := reporter.Usage(providerSessionRef(current)); found {
				current.Usage = &usage
			}
		}
	}
	return current, nil
}

// List returns persisted session snapshots when the configured repository
// provides the optional listing capability.
func (m *Manager) List(ctx context.Context) ([]domain.Session, error) {
	if m == nil || m.repository == nil {
		return nil, ErrInvalidDependency
	}
	lister, ok := m.repository.(ports.SessionLister)
	if !ok {
		return nil, errors.New("session repository does not support listing")
	}
	items, err := lister.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("list sessions: %w", err)
	}
	return items, nil
}

// Interrupt interrupts an active provider session and persists its terminal state.
// Repeated interruption of an already interrupted session is a no-op.
func (m *Manager) Interrupt(ctx context.Context, id domain.SessionID) (domain.Session, error) {
	if m == nil || m.repository == nil || m.registry == nil {
		return domain.Session{}, ErrInvalidDependency
	}
	unlock, err := m.locks.acquire(ctx, id)
	if err != nil {
		return domain.Session{}, fmt.Errorf("lock session %q for interrupt: %w", id, err)
	}
	locked := true
	defer func() {
		if locked {
			unlock()
		}
	}()

	session, err := m.get(ctx, id)
	if err != nil {
		return domain.Session{}, err
	}
	if session.Status == domain.SessionInterrupted {
		return session, nil
	}
	if session.Status == domain.SessionCancelling {
		unlock()
		locked = false
		return session, nil
	}
	starting := session.Status == domain.SessionStarting
	if !starting && session.Status != domain.SessionRunning && session.Status != domain.SessionWaitingForInput {
		return session, fmt.Errorf("%w: cannot interrupt session %q from %q", domain.ErrInvalidTransition, id, session.Status)
	}
	provider, err := m.registry.Get(session.Provider)
	if err != nil {
		return session, fmt.Errorf("resolve provider %q for interrupt: %w", session.Provider, err)
	}
	if !provider.Capabilities().Interruption {
		return session, fmt.Errorf("%w: provider %q cannot interrupt", ErrUnsupportedCapability, session.Provider)
	}
	requester, asynchronous := provider.(ports.AgentInterruptRequester)
	if asynchronous {
		if _, hasWaiter := provider.(ports.AgentExecutionWaiter); !hasWaiter {
			return session, errors.New("asynchronous interrupt provider must implement AgentExecutionWaiter")
		}
	}
	previous := session.Status
	info := &domain.ErrorInfo{Code: "user_cancelled", Message: "user requested execution cancellation"}
	cancelling, err := m.lifecycle.transitionLocked(ctx, session, domain.SessionCancelling, info, nil)
	if err != nil {
		return session, err
	}
	unlock()
	locked = false
	if starting || m.operationInProgress(id) {
		if err := m.waitOperation(ctx, id); err != nil {
			return m.get(context.Background(), id)
		}
		cancelling, err = m.get(ctx, id)
		if err != nil {
			return domain.Session{}, err
		}
		if cancelling.Status.Terminal() {
			return cancelling, nil
		}
		if starting {
			previous = domain.SessionRunning
			m.startCancelMu.Lock()
			startErr, hasStartResult := m.startCancelErrors[id]
			delete(m.startCancelErrors, id)
			m.startCancelMu.Unlock()
			if hasStartResult {
				if startErr == nil {
					return m.waitForObservedOutcome(ctx, id)
				}
				if errors.Is(startErr, context.Canceled) || errors.Is(startErr, context.DeadlineExceeded) {
					return m.get(context.Background(), id)
				}
				return cancelling, fmt.Errorf("request cancellation after startup for session %q: %w", id, startErr)
			}
		}
		m.ackMu.Lock()
		acknowledged := m.acknowledged[id]
		m.ackMu.Unlock()
		if acknowledged {
			return m.waitForObservedOutcome(ctx, id)
		}
	}

	ref := providerSessionRef(cancelling)
	if asynchronous {
		if err := requester.RequestInterrupt(ctx, ref); err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				status := "unknown"
				if errors.Is(err, context.DeadlineExceeded) {
					status = "timed_out"
				}
				m.recordAcknowledgement(id, status)
				m.logger.Warn("provider cancellation request outcome is uncertain", "session_id", id, "error", err)
				return m.get(context.Background(), id)
			}
			m.recordAcknowledgement(id, "rejected")
			rolledBack, rollbackErr := m.rollbackCancellation(ctx, id, previous)
			if rolledBack.Status.Terminal() {
				return rolledBack, nil
			}
			if rollbackErr != nil {
				m.logger.Error("could not roll back rejected cancellation", "session_id", id, "error", rollbackErr)
				return rolledBack, errors.Join(fmt.Errorf("request cancellation for session %q: %w", id, err), rollbackErr)
			}
			return rolledBack, fmt.Errorf("request cancellation for session %q: %w", id, err)
		}
		m.recordAcknowledgement(id, "acknowledged")
		return m.waitForObservedOutcome(ctx, id)
	}

	// Legacy providers implement a blocking Interrupt: success confirms that
	// their execution has stopped. Do not hold the session lock across it.
	if err := provider.Interrupt(ctx, ref); err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			status := "unknown"
			if errors.Is(err, context.DeadlineExceeded) {
				status = "timed_out"
			}
			m.recordAcknowledgement(id, status)
			return m.get(context.Background(), id)
		}
		m.recordAcknowledgement(id, "rejected")
		rolledBack, rollbackErr := m.rollbackCancellation(ctx, id, previous)
		if rolledBack.Status.Terminal() {
			return rolledBack, nil
		}
		if rollbackErr != nil {
			m.logger.Error("could not roll back rejected cancellation", "session_id", id, "error", rollbackErr)
			return rolledBack, errors.Join(fmt.Errorf("interrupt provider session %q: %w", id, err), rollbackErr)
		}
		return rolledBack, fmt.Errorf("interrupt provider session %q: %w", id, err)
	}
	m.recordAcknowledgement(id, "acknowledged")
	if _, hasWaiter := provider.(ports.AgentExecutionWaiter); hasWaiter {
		return m.waitForObservedOutcome(ctx, id)
	}
	return m.finishCancellation(ctx, id)
}

// InterruptWithAcknowledgement preserves Interrupt's API while exposing the
// provider acknowledgement separately from the durable lifecycle status.
func (m *Manager) InterruptWithAcknowledgement(ctx context.Context, id domain.SessionID) (domain.Session, *bool, error) {
	s, acknowledged, _, err := m.InterruptWithDetails(ctx, id)
	if err != nil {
		return s, nil, err
	}
	return s, acknowledged, err
}

// InterruptWithDetails also reports whether provider acknowledgement timed out
// or remains unknown; it does not change the durable session state contract.
func (m *Manager) InterruptWithDetails(ctx context.Context, id domain.SessionID) (domain.Session, *bool, string, error) {
	s, err := m.Interrupt(ctx, id)
	m.ackMu.Lock()
	value, exists := m.acknowledged[id]
	status := m.ackStatus[id]
	m.ackMu.Unlock()
	if status == "" {
		status = "unknown"
	}
	if s.Status.Terminal() {
		m.ackMu.Lock()
		delete(m.acknowledged, id)
		delete(m.ackStatus, id)
		m.ackMu.Unlock()
	}
	// Delivering the request proves nothing about the execution. What the agent
	// did with it is only known from how the execution ended.
	no := false
	switch {
	case s.Status == domain.SessionInterrupted && s.Error != nil && s.Error.Code == errorCodeForced:
		return s, &no, "terminated", err
	case status != "acknowledged":
	case s.Status == domain.SessionCancelling:
		return s, nil, "requested", err
	case s.Status == domain.SessionCompleted:
		return s, &no, "finished_first", err
	case s.Status == domain.SessionFailed:
		return s, &no, "not_confirmed", err
	}
	if exists {
		return s, &value, status, err
	}
	return s, nil, status, err
}

// WaitOutcome waits until the outcome of a started execution is stored, or could
// not be stored, and returns the session. Without an execution it returns at once.
func (m *Manager) WaitOutcome(ctx context.Context, id domain.SessionID) (domain.Session, error) {
	return m.waitForObservedOutcome(ctx, id)
}

func (m *Manager) recordAcknowledgement(id domain.SessionID, status string) {
	m.ackMu.Lock()
	defer m.ackMu.Unlock()
	m.ackStatus[id] = status
	if status == "acknowledged" {
		m.acknowledged[id] = true
	} else if status == "rejected" {
		m.acknowledged[id] = false
	}
}

func (m *Manager) waitForObservedOutcome(ctx context.Context, id domain.SessionID) (domain.Session, error) {
	m.observeMu.Lock()
	observation := m.observed[id]
	m.observeMu.Unlock()
	if observation == nil {
		return m.get(ctx, id)
	}
	select {
	case <-observation.done:
		return m.get(ctx, id)
	case <-ctx.Done():
		return m.get(context.Background(), id)
	}
}

func (m *Manager) rollbackCancellation(ctx context.Context, id domain.SessionID, previous domain.SessionStatus) (domain.Session, error) {
	unlock, err := m.locks.acquire(ctx, id)
	if err != nil {
		return domain.Session{}, fmt.Errorf("lock session %q to roll back cancellation: %w", id, err)
	}
	locked := true
	defer func() {
		if locked {
			unlock()
		}
	}()
	current, err := m.get(ctx, id)
	if err != nil {
		return domain.Session{}, err
	}
	if current.Status != domain.SessionCancelling {
		return current, nil
	}
	updated := current
	updated.Error = nil
	result, err := m.lifecycle.transitionLocked(ctx, updated, previous, nil, nil)
	if err != nil {
		return current, fmt.Errorf("restore session %q after rejected cancellation: %w", id, err)
	}
	return result, nil
}

func (m *Manager) finishCancellation(ctx context.Context, id domain.SessionID) (domain.Session, error) {
	unlock, err := m.locks.acquire(ctx, id)
	if err != nil {
		return domain.Session{}, err
	}
	defer unlock()
	current, err := m.get(ctx, id)
	if err != nil || current.Status.Terminal() {
		return current, err
	}
	if current.Status != domain.SessionCancelling {
		return current, fmt.Errorf("%w: session %q left cancelling state", domain.ErrInvalidTransition, id)
	}
	return m.lifecycle.transitionLocked(ctx, current, domain.SessionInterrupted, current.Error, nil)
}

// Resume resumes a waiting, nonterminal provider session when the provider
// advertises resume support. Interrupted sessions remain terminal.
func (m *Manager) Resume(ctx context.Context, id domain.SessionID) (domain.Session, error) {
	if m == nil || m.repository == nil || m.registry == nil {
		return domain.Session{}, ErrInvalidDependency
	}
	unlock, err := m.locks.acquire(ctx, id)
	if err != nil {
		return domain.Session{}, fmt.Errorf("lock session %q for resume: %w", id, err)
	}

	session, err := m.get(ctx, id)
	if err != nil {
		unlock()
		return domain.Session{}, err
	}
	if session.Status == domain.SessionRunning {
		unlock()
		return session, nil
	}
	if session.Status != domain.SessionWaitingForInput {
		unlock()
		return session, fmt.Errorf("%w: cannot resume session %q from %q", domain.ErrInvalidTransition, id, session.Status)
	}
	provider, err := m.registry.Get(session.Provider)
	if err != nil {
		unlock()
		return session, fmt.Errorf("resolve provider %q for resume: %w", session.Provider, err)
	}
	if !provider.Capabilities().Resume {
		unlock()
		return session, fmt.Errorf("%w: provider %q cannot resume", ErrUnsupportedCapability, session.Provider)
	}
	m.operationMu.Lock()
	if existing := m.operations[id]; existing != nil {
		m.operationMu.Unlock()
		unlock()
		if err := m.waitOperation(ctx, id); err != nil {
			return domain.Session{}, err
		}
		return m.get(ctx, id)
	}
	op := &sessionOperation{kind: "resume", done: make(chan struct{})}
	m.operations[id] = op
	m.operationMu.Unlock()
	unlock()
	defer m.finishOperation(id, op)

	ref, err := provider.Resume(ctx, providerSessionRef(session))
	if err != nil {
		return session, fmt.Errorf("resume provider session %q: %w", id, err)
	}
	if ref.SessionID != session.ID {
		cause := fmt.Errorf("%w: got session ID %q, want %q", ErrInvalidProviderSession, ref.SessionID, session.ID)
		cleanupRef := ports.SessionRef{
			SessionID:               session.ID,
			NativeProviderSessionID: ref.NativeProviderSessionID,
		}
		if cleanupErr := provider.Interrupt(context.WithoutCancel(ctx), cleanupRef); cleanupErr != nil {
			cause = errors.Join(cause, fmt.Errorf("interrupt invalid resumed provider session: %w", cleanupErr))
		}
		return session, cause
	}
	unlock, err = m.locks.acquire(context.Background(), id)
	if err != nil {
		_ = provider.Interrupt(context.WithoutCancel(ctx), ref)
		return session, err
	}
	current, err := m.get(context.Background(), id)
	var running domain.Session
	if err == nil && current.Status == domain.SessionWaitingForInput {
		running, err = m.lifecycle.transitionLocked(context.Background(), current, domain.SessionRunning, nil, func(updated *domain.Session) {
			if ref.NativeProviderSessionID != "" {
				updated.NativeProviderSessionID = ref.NativeProviderSessionID
			}
		})
	} else if err == nil && current.Status == domain.SessionCancelling {
		running, err = m.persistNativeRefLocked(context.Background(), current, ref.NativeProviderSessionID)
	} else if err == nil {
		running = current
	}
	unlock()
	if err != nil {
		cleanupErr := provider.Interrupt(context.WithoutCancel(ctx), ref)
		if cleanupErr != nil {
			return session, errors.Join(err, fmt.Errorf("interrupt unpersisted resumed session: %w", cleanupErr))
		}
		return session, err
	}
	if waiter, ok := provider.(ports.AgentExecutionWaiter); ok {
		m.observeMu.Lock()
		if m.observed[id] == nil {
			m.observed[id] = &executionObservation{done: make(chan struct{}), ref: ref}
		}
		m.observeMu.Unlock()
		go m.observeExecution(context.Background(), waiter, ref)
	}
	return running, err
}

// Close releases provider resources. A nonterminal session becomes interrupted
// only after the provider confirms closure; completed or failed states remain.
func (m *Manager) Close(ctx context.Context, id domain.SessionID) error {
	if m == nil || m.repository == nil || m.registry == nil {
		return ErrInvalidDependency
	}
	unlock, err := m.locks.acquire(ctx, id)
	if err != nil {
		return fmt.Errorf("lock session %q for close: %w", id, err)
	}
	locked := true
	defer func() {
		if locked {
			unlock()
		}
	}()

	session, err := m.get(ctx, id)
	if err != nil {
		return err
	}
	if session.Status == domain.SessionPending {
		_, err := m.lifecycle.transitionLocked(ctx, session, domain.SessionInterrupted, nil, nil)
		return err
	}
	if session.Status.Terminal() {
		unlock()
		locked = false
		return nil
	}
	provider, err := m.registry.Get(session.Provider)
	if err != nil {
		return fmt.Errorf("resolve provider %q for close: %w", session.Provider, err)
	}
	previous := session.Status
	wasStarting := session.Status == domain.SessionStarting
	operationPending := m.operationInProgress(id)
	cancelling := session
	if session.Status != domain.SessionCancelling {
		info := &domain.ErrorInfo{Code: "application_shutdown", Message: "application shutdown requested execution stop"}
		cancelling, err = m.lifecycle.transitionLocked(ctx, session, domain.SessionCancelling, info, nil)
		if err != nil {
			return err
		}
	}
	unlock()
	locked = false
	if wasStarting || operationPending {
		if err := m.waitOperation(ctx, id); err != nil {
			return fmt.Errorf("wait for in-flight provider operation during close: %w", err)
		}
	}
	// Always reload after coordination: the operation may have finished and
	// removed its reservation immediately before the check above.
	refreshUnlock, err := m.locks.acquire(ctx, id)
	if err != nil {
		return err
	}
	cancelling, err = m.get(ctx, id)
	refreshUnlock()
	if err != nil {
		return err
	}
	if cancelling.Status.Terminal() {
		m.clearShutdownStart(id)
		return nil
	}
	if cancelling.NativeProviderSessionID == "" {
		return errors.New("cannot close provider execution without its persisted native session reference; session remains cancelling")
	}
	m.shutdownMu.Lock()
	stoppedByStart := m.stoppedDuringStart[id]
	m.shutdownMu.Unlock()
	if stoppedByStart {
		if _, hasWaiter := provider.(ports.AgentExecutionWaiter); hasWaiter {
			_, err = m.waitForObservedOutcome(ctx, id)
			return err
		}
		m.clearShutdownStart(id)
		return nil
	}
	if err := provider.Close(ctx, providerSessionRef(cancelling)); err != nil {
		if latest, getErr := m.get(ctx, id); getErr == nil && latest.Status.Terminal() {
			return nil // It ended, and was released, before the close reached it.
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return fmt.Errorf("close provider session %q: %w", id, err)
		}
		var rollbackErr error
		// A failed close during startup does not establish whether the newly
		// started execution is still active, so retain cancellation intent.
		if !wasStarting && previous != domain.SessionCancelling {
			_, rollbackErr = m.rollbackCancellation(ctx, id, previous)
		}
		if rollbackErr != nil {
			m.logger.Error("could not roll back shutdown cancellation", "session_id", id, "error", rollbackErr)
		}
		return errors.Join(fmt.Errorf("close provider session %q: %w", id, err), rollbackErr)
	}
	if _, hasWaiter := provider.(ports.AgentExecutionWaiter); hasWaiter {
		_, err := m.waitForObservedOutcome(ctx, id)
		return err
	}
	_, err = m.finishCancellation(ctx, id)
	return err
}

func (m *Manager) get(ctx context.Context, id domain.SessionID) (domain.Session, error) {
	if err := ctx.Err(); err != nil {
		return domain.Session{}, err
	}
	session, err := m.repository.Get(ctx, id)
	if err != nil {
		return domain.Session{}, fmt.Errorf("get session %q: %w", id, err)
	}
	if err := session.Validate(); err != nil {
		return domain.Session{}, fmt.Errorf("validate stored session %q: %w", id, err)
	}
	return session, nil
}

func (m *Manager) failLocked(ctx context.Context, current domain.Session, cause error, code, message string) (domain.Session, error) {
	failed, err := m.lifecycle.transitionLocked(ctx, current, domain.SessionFailed,
		&domain.ErrorInfo{Code: code, Message: message}, nil)
	if err != nil {
		return current, errors.Join(cause, fmt.Errorf("persist failed session %q: %w", current.ID, err))
	}
	return failed, cause
}

func providerSessionRef(session domain.Session) ports.SessionRef {
	return ports.SessionRef{
		SessionID:               session.ID,
		NativeProviderSessionID: session.NativeProviderSessionID,
	}
}

func closeProviderForCleanup(ctx context.Context, provider ports.AgentProvider, ref ports.SessionRef) error {
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return provider.Close(cleanupCtx, ref)
}
