package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/Imkumar80/agent-orchestrator-/internal/api"
	"github.com/Imkumar80/agent-orchestrator-/internal/config"
	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
	"github.com/Imkumar80/agent-orchestrator-/internal/events"
	"github.com/Imkumar80/agent-orchestrator-/internal/memory"
	"github.com/Imkumar80/agent-orchestrator-/internal/orchestrator"
	"github.com/Imkumar80/agent-orchestrator-/internal/ports"
	"github.com/Imkumar80/agent-orchestrator-/internal/process"
	"github.com/Imkumar80/agent-orchestrator-/internal/providers"
	"github.com/Imkumar80/agent-orchestrator-/internal/providers/readiness"
	"github.com/Imkumar80/agent-orchestrator-/internal/rcm"
	"github.com/Imkumar80/agent-orchestrator-/internal/recovery"
	"github.com/Imkumar80/agent-orchestrator-/internal/session"
	"github.com/Imkumar80/agent-orchestrator-/internal/storage/sqlite"
	"github.com/Imkumar80/agent-orchestrator-/internal/workspace"
)

// Run builds the application composition and serves HTTP until ctx is cancelled.
func Run(shutdownSignal context.Context) error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("load configuration: %w", err)
	}
	return RunWithConfig(shutdownSignal, cfg)
}

func RunWithConfig(shutdownSignal context.Context, cfg config.Config) error {
	logger := slog.Default()
	executionCtx, cancelExecution := context.WithCancel(context.Background())
	defer cancelExecution()

	// Held until this function returns, after everything below has closed.
	var databaseLock *os.File
	if cfg.SQLitePath != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(cfg.SQLitePath), 0o700); err != nil {
			return fmt.Errorf("create session database directory: %w", err)
		}
		var err error
		if databaseLock, err = sqlite.LockDatabase(cfg.SQLitePath); errors.Is(err, sqlite.ErrDatabaseLocked) {
			return fmt.Errorf("another orchestrator instance owns the SQLite database lease: %w", err)
		} else if err != nil {
			return err
		}
		if databaseLock != nil {
			defer databaseLock.Close()
		}
	}
	repository, err := sqlite.Open(executionCtx, sqlite.Config{Path: cfg.SQLitePath})
	if err != nil {
		return fmt.Errorf("open session database: %w", err)
	}
	owner, err := recovery.NewOwnerID()
	if err != nil {
		_ = repository.Close()
		return err
	}
	leaseNow := time.Now().UTC()
	leaseTTL := 30 * time.Second
	acquire := repository.AcquireStartupLease
	if databaseLock != nil {
		// Our lock proves that a previous owner which used it has ended.
		owner, acquire = sqlite.LockOwnerPrefix+owner, repository.TakeOverStartupLease
	}
	acquired, err := acquire(executionCtx, owner, leaseNow, leaseNow.Add(leaseTTL))
	if err != nil {
		_ = repository.Close()
		return fmt.Errorf("acquire daemon startup lease: %w", err)
	}
	if !acquired {
		_ = repository.Close()
		return errors.New("another orchestrator instance owns the SQLite database lease")
	}
	leaseCtx, stopLease := context.WithCancel(executionCtx)
	leaseLost := make(chan error, 1)
	go renewLease(leaseCtx, repository, owner, leaseTTL, leaseLost, logger)
	stopLeftoverAgents(executionCtx, repository, logger)
	for _, name := range cfg.EnabledProviders {
		if _, withheld := providers.AgentEnvironment(cfg.LoginProvider(name), cfg.AgentEnvironment); len(withheld) > 0 {
			logger.Info("agent does not see these server variables", "provider", name, "names", withheld, "setting", config.EnvAgentEnvironment)
		}
	}
	broker, err := events.NewBroker(events.Config{BufferCapacity: 1024})
	if err != nil {
		stopLease()
		_ = repository.ReleaseStartupLease(context.Background(), owner)
		_ = repository.Close()
		return fmt.Errorf("create event broker: %w", err)
	}
	// Experimental RCM: off unless ORCHESTRATOR_RCM_ENABLED is true. When off the
	// providers receive the broker itself, exactly as before.
	var providerEvents ports.EventPublisher = broker
	rcmManager, err := rcm.NewManager(repository, rcm.Config{Enabled: cfg.RCMEnabled, MinBytes: cfg.RCMMinBytes}, nil)
	if err != nil {
		_ = broker.Shutdown()
		stopLease()
		_ = repository.ReleaseStartupLease(context.Background(), owner)
		_ = repository.Close()
		return fmt.Errorf("create RCM manager: %w", err)
	}
	if rcmManager.Enabled() {
		providerEvents = &rcm.CapturingPublisher{EventPublisher: broker, Manager: rcmManager}
	}
	registry := providers.NewRegistry()
	for _, providerName := range cfg.EnabledProviders {
		provider, err := configuredProvider(cfg, providerName, providerEvents)
		if err != nil {
			_ = broker.Shutdown()
			stopLease()
			_ = repository.ReleaseStartupLease(context.Background(), owner)
			_ = repository.Close()
			return fmt.Errorf("initialize provider %q: %w", providerName, err)
		}
		if err := registry.Register(provider); err != nil {
			_ = broker.Shutdown()
			stopLease()
			_ = repository.ReleaseStartupLease(context.Background(), owner)
			_ = repository.Close()
			return fmt.Errorf("register provider %q: %w", providerName, err)
		}
	}
	manager, err := session.NewManagerWithLogger(repository, registry, logger)
	if err != nil {
		_ = broker.Shutdown()
		stopLease()
		_ = repository.ReleaseStartupLease(context.Background(), owner)
		_ = repository.Close()
		return fmt.Errorf("create session manager: %w", err)
	}
	memoryManager, err := memory.NewManager(repository, memory.Config{Enabled: cfg.MemoryEnabled, ContextMaxBytes: cfg.MemoryContextMaxBytes})
	if err != nil {
		_ = broker.Shutdown()
		stopLease()
		_ = repository.ReleaseStartupLease(context.Background(), owner)
		_ = repository.Close()
		return fmt.Errorf("create memory manager: %w", err)
	}
	lifecycle, err := session.NewLifecycleManager(repository)
	if err != nil {
		_ = broker.Shutdown()
		stopLease()
		_ = repository.ReleaseStartupLease(context.Background(), owner)
		_ = repository.Close()
		return fmt.Errorf("create lifecycle manager: %w", err)
	}
	recoveryService, err := recovery.New(repository, repository, registry, lifecycle, broker)
	if err != nil {
		_ = broker.Shutdown()
		stopLease()
		_ = repository.ReleaseStartupLease(context.Background(), owner)
		_ = repository.Close()
		return fmt.Errorf("create recovery service: %w", err)
	}
	recoveryReport, err := recoveryService.Run(executionCtx)
	if err != nil {
		_ = broker.Shutdown()
		stopLease()
		_ = repository.ReleaseStartupLease(context.Background(), owner)
		_ = repository.Close()
		return fmt.Errorf("recover persisted sessions: %w", err)
	}
	logger.Info("startup session recovery finished", "inspected", recoveryReport.Inspected, "terminal_skipped", recoveryReport.TerminalSkipped, "reconciled", recoveryReport.Reconciled, "unrecoverable", recoveryReport.Unrecoverable, "errors", recoveryReport.Errors, "duration", recoveryReport.Duration)
	for _, issue := range recoveryReport.Issues {
		logger.Warn("session recovery issue", "session_id", issue.SessionID, "provider", issue.Provider, "category", issue.Category, "error", issue.Error)
	}
	tracked := newTrackedSessions(manager, logger)
	tracked.limit = cfg.MaxActiveTasks
	for _, id := range recoveryReport.RecoveredSessionIDs {
		tracked.Track(id)
	}
	coordinator, err := orchestrator.NewCoordinatorWithMemory(orchestrator.NewDeterministicPlanner(), tracked, memoryManager)
	if err != nil {
		_ = broker.Shutdown()
		stopLease()
		_ = repository.ReleaseStartupLease(context.Background(), owner)
		_ = repository.Close()
		return fmt.Errorf("create coordinator: %w", err)
	}
	server, err := api.NewServer(api.Config{Address: cfg.HTTPAddress, Logger: logger, Token: cfg.APIToken}, api.Dependencies{
		Coordinator: coordinator, Sessions: tracked, Events: broker, ExecutionContext: executionCtx, Providers: registry,
		Memories:         memoryManager,
		Bookmarks:        rcmManager,
		Diagnostics:      &readiness.Service{Config: cfg, DatabaseCheck: repository.Check},
		InspectWorkspace: func(path string) (workspace.Result, error) { return workspace.Inspect(cfg.Workspace, path) },
		ResolveWorkspace: taskDirectories(cfg, logger),
	})
	if err != nil {
		_ = broker.Shutdown()
		stopLease()
		_ = repository.ReleaseStartupLease(context.Background(), owner)
		_ = repository.Close()
		return fmt.Errorf("create HTTP server: %w", err)
	}

	serveResult := make(chan error, 1)
	go func() { serveResult <- server.ListenAndServe() }()
	logger.Info("HTTP server listening", "address", cfg.HTTPAddress, "providers", cfg.EnabledProviders)
	var serveErr error
	select {
	case err := <-serveResult:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("HTTP server failed", "error", err)
			serveErr = err
		}
	case <-shutdownSignal.Done():
		logger.Info("shutdown requested")
	case leaseErr := <-leaseLost:
		logger.Error("daemon startup lease was lost", "error", leaseErr)
		serveErr = fmt.Errorf("daemon lease lost: %w", leaseErr)
	}

	graceCtx, cancelGrace := context.WithTimeout(context.Background(), cfg.GracefulShutdown)
	shutdownErr := server.Shutdown(graceCtx)
	cancelGrace()
	if shutdownErr != nil {
		logger.Warn("HTTP graceful shutdown required forced connection close", "error", shutdownErr)
	}

	// Accepted provider work is owned by executionCtx, not by the HTTP request.
	// Ask tracked sessions to stop before cancelling the waiter context so the
	// manager can correlate execution termination with application shutdown.
	cleanupCtx, cancelCleanup := context.WithTimeout(context.Background(), cfg.GracefulShutdown)
	trackedErr := tracked.CloseAll(cleanupCtx)
	cancelCleanup()
	cancelExecution()
	if trackedErr != nil {
		logger.Error("session cleanup failed", "error", trackedErr)
	}
	brokerErr := broker.Shutdown()
	stopLease()
	leaseErr := repository.ReleaseStartupLease(context.Background(), owner)
	databaseErr := repository.Close()
	return errors.Join(serveErr, stageError("HTTP shutdown", shutdownErr), stageError("session cleanup", trackedErr), stageError("event broker shutdown", brokerErr), stageError("release daemon lease", leaseErr), stageError("database close", databaseErr))
}

func stageError(stage string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s: %w", stage, err)
}

type leaseRenewer interface {
	RenewStartupLease(ctx context.Context, owner string, now, expires time.Time) (bool, error)
}

// maxLeaseFailures is about five minutes of a database that cannot be written.
// Attempts are counted instead of time, because the computer may have slept.
const maxLeaseFailures = 30

// renewLease keeps the lease until ctx ends. A failed attempt says nothing about
// ownership and is retried; only a changed owner, or a database that stays
// unusable, is reported as lost.
func renewLease(ctx context.Context, repository leaseRenewer, owner string, ttl time.Duration, lost chan<- error, logger *slog.Logger) {
	interval := ttl / 3
	timer := time.NewTimer(interval)
	defer timer.Stop()
	failures := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		now := time.Now().UTC()
		ok, err := repository.RenewStartupLease(ctx, owner, now, now.Add(ttl))
		if ctx.Err() != nil {
			return
		}
		if err == nil && ok {
			if failures > 0 {
				logger.Info("daemon lease renewal recovered", "failed_attempts", failures)
			}
			failures = 0
			timer.Reset(interval)
			continue
		}
		if err != nil {
			failures++
			if failures < maxLeaseFailures {
				logger.Warn("daemon lease renewal failed; retrying", "attempt", failures, "error", err)
				timer.Reset(min(interval, interval/64<<min(failures, 6)))
				continue
			}
			err = fmt.Errorf("%d attempts failed: %w", failures, err)
		} else {
			err = errors.New("another server owns the lease")
		}
		wrapped := fmt.Errorf("renew daemon lease: %w", err)
		logger.Error("daemon lease lost; initiating shutdown", "error", wrapped)
		select {
		case lost <- wrapped:
		default:
		}
		return
	}
}

// stopLeftoverAgents ends agents that outlived a crashed server. It runs under
// the lease and only looks for sessions of this database that never ended.
func stopLeftoverAgents(ctx context.Context, repository *sqlite.Repository, logger *slog.Logger) {
	sessions, _ := repository.List(ctx) // Recovery reports list errors.
	var markers []string
	for _, item := range sessions {
		if !item.Status.Terminal() {
			markers = append(markers, providers.SessionMarker+"="+string(item.ID))
		}
	}
	if len(markers) == 0 {
		return
	}
	if count := process.StopMarked(markers); count > 0 {
		logger.Warn("stopped agent processes left over from a previous server", "processes", count)
	}
}

// taskDirectories confines tasks to the configured workspace and the worktrees
// of the run command. Without a workspace every directory is accepted.
func taskDirectories(cfg config.Config, logger *slog.Logger) func(string) (string, error) {
	if cfg.Workspace == "" {
		logger.Warn("no workspace is configured, so tasks may use any directory", "setting", config.EnvWorkspace)
		return nil
	}
	roots := []string{cfg.Workspace}
	if worktrees, err := config.WorktreeRoot(); err == nil {
		roots = append(roots, worktrees)
	}
	return func(path string) (string, error) { return workspace.Resolve(roots, path) }
}

// trackedSessions preserves the session manager's lifecycle ownership while
// allowing the process composition root to close all sessions started through
// this HTTP server at shutdown. It does not add repository list semantics.
type trackedSessions struct {
	manager   *session.Manager
	logger    *slog.Logger
	mu        sync.Mutex
	closing   bool
	active    sync.WaitGroup
	limit     int // Sessions that may run at once; zero means no limit.
	running   int
	ids       map[domain.SessionID]struct{}
	closeOnce sync.Once
	closeErr  error
}

// The coordinator discovers this capability at run time and would otherwise
// silently fall back to starting sessions without a memory trace.
var _ orchestrator.TraceableSessionStarter = (*trackedSessions)(nil)

func newTrackedSessions(manager *session.Manager, logger *slog.Logger) *trackedSessions {
	if logger == nil {
		logger = slog.Default()
	}
	return &trackedSessions{manager: manager, logger: logger, ids: make(map[domain.SessionID]struct{})}
}

func (s *trackedSessions) Track(id domain.SessionID) {
	if id == "" {
		return
	}
	s.mu.Lock()
	s.ids[id] = struct{}{}
	s.mu.Unlock()
}

func (s *trackedSessions) CreateAndStart(ctx context.Context, task domain.Task) (domain.Session, error) {
	return s.createAndStart(ctx, task, func(id domain.SessionID) (domain.Session, error) {
		return s.manager.Start(ctx, id, task)
	})
}

func (s *trackedSessions) CreateAndStartWithContext(ctx context.Context, task domain.Task, memoryContext string) (domain.Session, error) {
	return s.createAndStart(ctx, task, func(id domain.SessionID) (domain.Session, error) {
		return s.manager.StartWithContext(ctx, id, task, memoryContext)
	})
}

func (s *trackedSessions) CreateAndStartWithMemory(ctx context.Context, task domain.Task, result memory.TaskContext) (domain.Session, error) {
	return s.createAndStart(ctx, task, func(id domain.SessionID) (domain.Session, error) {
		return s.manager.StartWithMemory(ctx, id, task, result)
	})
}

func (s *trackedSessions) createAndStart(ctx context.Context, task domain.Task, start func(domain.SessionID) (domain.Session, error)) (domain.Session, error) {
	// A repeated request needs no slot: its session is already counted.
	if existing, found, err := s.manager.ExistingSession(ctx, task); err != nil || found {
		return existing, err
	}
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		return domain.Session{}, errors.New("application is shutting down")
	}
	if s.limit > 0 && s.running >= s.limit {
		s.mu.Unlock()
		return domain.Session{}, domain.ErrTooManyTasks
	}
	s.running++
	s.active.Add(1)
	s.mu.Unlock()
	defer s.active.Done()
	created, err := s.manager.Create(ctx, task)
	s.mu.Lock()
	if err != nil {
		s.running--
	} else {
		s.ids[created.ID] = struct{}{}
	}
	closing := s.closing
	s.mu.Unlock()
	if errors.Is(err, session.ErrTaskExists) {
		return created, nil // A simultaneous identical request came first.
	}
	if err != nil {
		return created, err
	}
	// However it ends, the execution frees its slot once its outcome is stored.
	defer func() { go s.finish(created.ID) }()
	if closing {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = s.manager.Close(cleanupCtx, created.ID)
		latest, getErr := s.manager.Get(cleanupCtx, created.ID)
		return latest, errors.Join(errors.New("application is shutting down"), getErr)
	}
	return start(created.ID)
}

func (s *trackedSessions) finish(id domain.SessionID) {
	ended, err := s.manager.WaitOutcome(context.Background(), id)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.running--
	if err == nil && ended.Status.Terminal() {
		delete(s.ids, id) // Shutdown has nothing left to close.
	}
}

func (s *trackedSessions) Get(ctx context.Context, id domain.SessionID) (domain.Session, error) {
	return s.manager.Get(ctx, id)
}

func (s *trackedSessions) List(ctx context.Context) ([]domain.Session, error) {
	return s.manager.List(ctx)
}

func (s *trackedSessions) Interrupt(ctx context.Context, id domain.SessionID) (domain.Session, error) {
	return s.manager.Interrupt(ctx, id)
}

func (s *trackedSessions) InterruptWithAcknowledgement(ctx context.Context, id domain.SessionID) (domain.Session, *bool, error) {
	return s.manager.InterruptWithAcknowledgement(ctx, id)
}

func (s *trackedSessions) InterruptWithDetails(ctx context.Context, id domain.SessionID) (domain.Session, *bool, string, error) {
	return s.manager.InterruptWithDetails(ctx, id)
}

func (s *trackedSessions) CloseAll(ctx context.Context) error {
	s.closeOnce.Do(func() { s.closeErr = s.closeAll(ctx) })
	return s.closeErr
}

func (s *trackedSessions) closeAll(ctx context.Context) error {
	s.mu.Lock()
	s.closing = true
	ids := make([]domain.SessionID, 0, len(s.ids))
	for id := range s.ids {
		ids = append(ids, id)
	}
	s.mu.Unlock()
	results := make(chan error, len(ids))
	for _, id := range ids {
		go func(id domain.SessionID) {
			if err := s.manager.Close(ctx, id); err != nil {
				s.logger.Warn("could not close session during shutdown", "session_id", id, "error", err)
				results <- fmt.Errorf("close session %q: %w", id, err)
				return
			}
			results <- nil
		}(id)
	}
	var result error
	completed := 0
	for completed < len(ids) {
		select {
		case err := <-results:
			completed++
			result = errors.Join(result, err)
		case <-ctx.Done():
			result = errors.Join(result, ctx.Err())
			completed = len(ids)
		}
	}
	done := make(chan struct{})
	go func() { s.active.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
		result = errors.Join(result, ctx.Err())
	}
	return result
}
