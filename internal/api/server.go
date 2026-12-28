// Package api exposes the orchestration application over HTTP.
package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	appconfig "github.com/Imkumar80/agent-orchestrator-/internal/config"
	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
	"github.com/Imkumar80/agent-orchestrator-/internal/memory"
	"github.com/Imkumar80/agent-orchestrator-/internal/ports"
	"github.com/Imkumar80/agent-orchestrator-/internal/providers/readiness"
	"github.com/Imkumar80/agent-orchestrator-/internal/workspace"
)

const (
	defaultAddress         = "127.0.0.1:8080"
	defaultReadHeader      = 5 * time.Second
	defaultReadTimeout     = 15 * time.Second
	defaultIdleTimeout     = 60 * time.Second
	defaultMaxRequestBytes = 1 << 20
)

// Config controls HTTP listener and bounded request handling.
type Config struct {
	Address            string
	ReadHeaderTimeout  time.Duration
	ReadTimeout        time.Duration
	IdleTimeout        time.Duration
	MaxRequestBodySize int64
	Logger             *slog.Logger
	// Token, when set, is required as a bearer token on every request except
	// /health. An address other computers can reach is refused without one.
	Token string
}

// TaskCoordinator is the narrow orchestration entry point used by handlers.
type TaskCoordinator interface {
	Execute(context.Context, domain.Task) (domain.Session, error)
}

// SessionManager contains only the session reads and lifecycle action used by
// this API. The HTTP layer never manipulates provider processes directly.
type SessionManager interface {
	Get(context.Context, domain.SessionID) (domain.Session, error)
	Interrupt(context.Context, domain.SessionID) (domain.Session, error)
}

type ProviderCatalog interface {
	Has(domain.AgentProvider) bool
}

type MemoryManager interface {
	Store(context.Context, domain.Memory) (domain.Memory, error)
	Get(context.Context, domain.MemoryID) (domain.Memory, error)
	Update(context.Context, domain.Memory) (domain.Memory, error)
	Search(context.Context, domain.MemorySearchQuery) ([]memory.Result, error)
	Archive(context.Context, domain.MemoryID) (domain.Memory, error)
	Delete(context.Context, domain.MemoryID) error
}

// Dependencies are provided by the application's composition root.
type Dependencies struct {
	Coordinator      TaskCoordinator
	Sessions         SessionManager
	Events           ports.EventPublisher
	ExecutionContext context.Context
	Providers        ProviderCatalog
	Memories         MemoryManager
	// Bookmarks serves experimental RCM bookmarks. Nil or disabled answers 404.
	Bookmarks   BookmarkReader
	Diagnostics interface {
		Report(context.Context, bool) readiness.Report
		ModelVerified(domain.AgentProvider)
	}
	InspectWorkspace func(string) (workspace.Result, error)
	// ResolveWorkspace returns the directory a task may use for a requested path,
	// or an error if it is not allowed. Nil accepts every directory.
	ResolveWorkspace func(string) (string, error)
}

// Server owns HTTP routing and timeouts but not application dependencies.
type Server struct {
	httpServer *http.Server
	handler    *Handler
	routes     http.Handler
}

// NewServer wires handlers to injected application ports. WriteTimeout is
// intentionally left unset: it applies to a response's entire lifetime and
// would terminate long-lived SSE streams.
func NewServer(config Config, dependencies Dependencies) (*Server, error) {
	if dependencies.Coordinator == nil || dependencies.Sessions == nil ||
		dependencies.Events == nil || dependencies.ExecutionContext == nil {
		return nil, fmt.Errorf("%w: coordinator, session manager, event publisher, and execution context are required", ErrInvalidDependency)
	}
	if config.Address == "" {
		config.Address = defaultAddress
	}
	if config.Token == "" && !appconfig.IsLoopback(config.Address) {
		return nil, fmt.Errorf("%w: address %q is not loopback and needs a token", ErrInvalidConfig, config.Address)
	}
	if config.ReadHeaderTimeout < 0 || config.ReadTimeout < 0 || config.IdleTimeout < 0 || config.MaxRequestBodySize < 0 {
		return nil, fmt.Errorf("%w: HTTP timeouts and request limit must not be negative", ErrInvalidConfig)
	}
	if config.ReadHeaderTimeout == 0 {
		config.ReadHeaderTimeout = defaultReadHeader
	}
	if config.ReadTimeout == 0 {
		config.ReadTimeout = defaultReadTimeout
	}
	if config.IdleTimeout == 0 {
		config.IdleTimeout = defaultIdleTimeout
	}
	if config.MaxRequestBodySize == 0 {
		config.MaxRequestBodySize = defaultMaxRequestBytes
	}
	if config.Logger == nil {
		config.Logger = slog.Default()
	}
	handler := newHandler(config.MaxRequestBodySize, dependencies, config.Logger)
	routes := handler.routes()
	return &Server{
		handler: handler,
		routes:  routes,
		httpServer: &http.Server{
			Addr:              config.Address,
			Handler:           newGuard(routes, config.Address, config.Token),
			ReadHeaderTimeout: config.ReadHeaderTimeout,
			ReadTimeout:       config.ReadTimeout,
			IdleTimeout:       config.IdleTimeout,
		},
	}, nil
}

// Handler exposes the routes for embedding and httptest use. It has none of the
// Host, Origin and token checks that ListenAndServe and Serve apply; a program
// that serves it to a network must add its own.
func (s *Server) Handler() http.Handler {
	if s == nil || s.httpServer == nil {
		return http.NotFoundHandler()
	}
	return s.routes
}

// ListenAndServe starts the configured HTTP listener.
func (s *Server) ListenAndServe() error {
	if s == nil || s.httpServer == nil {
		return ErrInvalidDependency
	}
	return s.httpServer.ListenAndServe()
}

// Serve accepts an already-created listener, primarily for controlled hosting
// and tests.
func (s *Server) Serve(listener net.Listener) error {
	if s == nil || s.httpServer == nil {
		return ErrInvalidDependency
	}
	if listener == nil {
		return errors.New("HTTP listener must not be nil")
	}
	return s.httpServer.Serve(listener)
}

// Shutdown stops accepting connections and waits for active requests. If the
// deadline expires, it force-closes active connections so SSE contexts end.
func (s *Server) Shutdown(ctx context.Context) error {
	if s == nil || s.httpServer == nil {
		return ErrInvalidDependency
	}
	if ctx == nil {
		return errors.New("HTTP shutdown context must not be nil")
	}
	// Long-lived streams cannot finish by waiting for provider completion:
	// application session cleanup follows HTTP draining. Release only this
	// server's subscriptions; accepted execution keeps its separate context.
	if s.handler != nil {
		s.handler.stopEventStreams()
	}
	err := s.httpServer.Shutdown(ctx)
	if err != nil {
		closeErr := s.httpServer.Close()
		return errors.Join(fmt.Errorf("gracefully shut down HTTP server: %w", err), closeErr)
	}
	return nil
}
