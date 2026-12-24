package acp

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	protocol "github.com/Imkumar80/agent-orchestrator-/internal/acp"
	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
	"github.com/Imkumar80/agent-orchestrator-/internal/ports"
	"github.com/Imkumar80/agent-orchestrator-/internal/process"
	"github.com/Imkumar80/agent-orchestrator-/internal/providers"
	"github.com/Imkumar80/agent-orchestrator-/internal/session"
	"github.com/Imkumar80/agent-orchestrator-/internal/storage/sqlite"
)

func TestManagerPersistenceAndCancellation(t *testing.T) {
	for _, mode := range []string{"success", "wait", "prompt-rpc-error"} {
		t.Run(mode, func(t *testing.T) {
			p, publisher, request := fixture(t, mode, nil)
			ready := make(chan struct{}, 1)
			publisher.hook = func(_ context.Context, e domain.AgentEvent) error {
				if e.Type == "provider.output" {
					select {
					case ready <- struct{}{}:
					default:
					}
				}
				return nil
			}
			repository, err := sqlite.Open(context.Background(), sqlite.Config{Path: filepath.Join(t.TempDir(), "sessions.db")})
			if err != nil {
				t.Fatal(err)
			}
			defer repository.Close()
			registry := providers.NewRegistry()
			if err := registry.Register(p); err != nil {
				t.Fatal(err)
			}
			manager, err := session.NewManager(repository, registry)
			if err != nil {
				t.Fatal(err)
			}
			current, err := manager.CreateAndStart(bounded(t), request.Task)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "wait" {
				select {
				case <-ready:
				case <-bounded(t).Done():
					t.Fatal("no pending turn")
				}
				current, err = manager.Interrupt(bounded(t), current.ID)
				if err != nil {
					t.Fatal(err)
				}
			}
			tick := time.NewTicker(time.Millisecond)
			defer tick.Stop()
			ctx := bounded(t)
			for !current.Status.Terminal() {
				select {
				case <-tick.C:
					current, err = manager.Get(ctx, current.ID)
					if err != nil {
						t.Fatal(err)
					}
				case <-ctx.Done():
					t.Fatal("canonical outcome not persisted")
				}
			}
			expected := domain.SessionCompleted
			if mode == "wait" {
				expected = domain.SessionInterrupted
				if current.Error == nil || current.Error.Code != "user_cancelled" {
					t.Fatalf("cancellation intent lost: %+v", current)
				}
			}
			if mode == "prompt-rpc-error" {
				expected = domain.SessionFailed
			}
			stored, err := repository.Get(ctx, current.ID)
			if err != nil || stored.Status != expected || stored.NativeProviderSessionID == "" {
				t.Fatalf("stored=%+v err=%v", stored, err)
			}
			if err := p.Close(ctx, ports.SessionRef{SessionID: current.ID, NativeProviderSessionID: current.NativeProviderSessionID}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestConcurrentCloseInterruptAndParentCancellation(t *testing.T) {
	p, out, request := fixture(t, "wait", nil)
	stream, err := out.Subscribe(bounded(t), request.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ref, err := p.Start(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	waitUpdate(t, stream)
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := p.Close(bounded(t), ref); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Add(1)
	go func() { defer wg.Done(); cancel() }()
	wg.Wait()
	if err := p.Wait(bounded(t), ref); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	terminals := 0
	for _, e := range out.snapshot() {
		if e.Terminal {
			terminals++
		}
	}
	if terminals != 1 {
		t.Fatal(terminals)
	}
}

func TestBackpressureAndUnknownSessionIsolation(t *testing.T) {
	for _, mode := range []string{"burst", "wrong-native"} {
		t.Run(mode, func(t *testing.T) {
			p, out, request := fixture(t, mode, func(c *Config) {
				if mode == "burst" {
					c.Buffer = 4
					c.EventTimeout = 10 * time.Millisecond
				}
			})
			if mode == "burst" {
				out.hook = func(ctx context.Context, e domain.AgentEvent) error {
					if !e.Terminal {
						<-ctx.Done()
						return ctx.Err()
					}
					return nil
				}
			}
			ref, err := p.Start(bounded(t), request)
			if err != nil {
				t.Fatal(err)
			}
			err = p.Wait(bounded(t), ref)
			if !errors.Is(err, ErrExecutionFailed) {
				t.Fatalf("silent event failure: %v", err)
			}
			if mode == "wrong-native" {
				if !errors.Is(err, protocol.ErrSessionUnknown) {
					t.Fatal(err)
				}
				for _, e := range out.snapshot() {
					if !e.Terminal {
						t.Fatal("foreign session data exposed")
					}
				}
			}
		})
	}
}

type alteredCleanup struct {
	processHandle
	err error
}

func (p alteredCleanup) WaitCleanup(ctx context.Context) process.CleanupOutcome {
	out := p.processHandle.WaitCleanup(ctx)
	out.Confirmed = false
	out.Err = errors.Join(out.Err, p.err)
	return out
}

type brokenInput struct{ processHandle }

func (p brokenInput) Stdin() io.Writer { return errorWriter{} }

type errorWriter struct{}

func (errorWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestCleanupUncertaintyDoesNotRewriteSuccessfulTurn(t *testing.T) {
	for _, mode := range []string{"success", "wait"} {
		t.Run(mode, func(t *testing.T) {
			p, out, request := fixture(t, mode, nil)
			start := p.start
			want := errors.New("controlled cleanup uncertainty")
			p.start = func(s process.Spec) (processHandle, error) {
				base, err := start(s)
				if err != nil {
					return nil, err
				}
				return alteredCleanup{base, want}, nil
			}
			stream, err := out.Subscribe(bounded(t), request.SessionID)
			if err != nil {
				t.Fatal(err)
			}
			ref, err := p.Start(bounded(t), request)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "wait" {
				waitUpdate(t, stream)
				if err := p.RequestInterrupt(bounded(t), ref); err != nil {
					t.Fatal(err)
				}
			}
			err = p.Wait(bounded(t), ref)
			if mode == "success" && err != nil {
				t.Fatalf("turn success overwritten by cleanup: %v", err)
			}
			if mode == "wait" && (!errors.Is(err, ErrExecutionFailed) || errors.Is(err, context.Canceled)) {
				t.Fatalf("unconfirmed cleanup became interruption: %v", err)
			}
			info, _ := p.Inspect(ref)
			if info.Cleanup.Confirmed || !errors.Is(info.CleanupError, want) {
				t.Fatalf("cleanup=%+v", info)
			}
			if err := p.Close(bounded(t), ref); !errors.Is(err, want) {
				t.Fatal(err)
			}
		})
	}
}

func TestBrokenStdinAndPartialStartupRelease(t *testing.T) {
	p, _, request := fixture(t, "success", nil)
	start := p.start
	p.start = func(s process.Spec) (processHandle, error) {
		base, err := start(s)
		if err != nil {
			return nil, err
		}
		return brokenInput{base}, nil
	}
	ref, err := p.Start(bounded(t), request)
	if !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("broken pipe cause lost: %v", err)
	}
	if err := p.Close(bounded(t), ref); err != nil {
		t.Fatal(err)
	}
	info, _ := p.Inspect(ref)
	if !info.RootObserved || !info.Cleanup.Confirmed {
		t.Fatalf("partial startup leaked process: %+v", info)
	}
}

func TestDescendantRetainingPipes(t *testing.T) {
	p, _, request := fixture(t, "descendant", func(c *Config) { c.Environment["ORCH_ACP_MARKERS"] = t.TempDir() })
	ref, err := p.Start(bounded(t), request)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Wait(bounded(t), ref); err != nil {
		t.Fatal(err)
	}
	info, _ := p.Inspect(ref)
	if !info.RootObserved || !info.Cleanup.Confirmed || info.Cleanup.OutputTruncated {
		t.Fatalf("inherited pipes not reconciled: %+v", info)
	}
}

func TestUnknownPermissionCategoryDenied(t *testing.T) {
	called := false
	p, out, request := fixture(t, "permission-unknown", func(c *Config) {
		c.PermissionPolicy = DelegatePermissions
		c.PermissionHandler = func(context.Context, ports.SessionRef, protocol.PermissionRequest) (protocol.PermissionOutcome, error) {
			called = true
			return protocol.PermissionOutcome{Outcome: "selected", OptionID: "allow"}, nil
		}
	})
	ref, err := p.Start(bounded(t), request)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Wait(bounded(t), ref); err != nil {
		t.Fatal(err)
	}
	if called {
		t.Fatal("unknown permission option reached approval callback")
	}
	if len(out.snapshot()) == 0 {
		t.Fatal("missing execution events")
	}
}

func TestAdapterDependencies(t *testing.T) {
	files, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	seenClient, seenProcess := false, false
	for _, entry := range files {
		if !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), entry.Name(), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			selector, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			for _, forbidden := range []string{"Command", "CommandContext", "StartProcess", "Kill"} {
				if selector.Sel.Name == forbidden {
					t.Errorf("adapter duplicates OS process operations: %s", selector.Sel.Name)
				}
			}
			return true
		})
		for _, dependency := range file.Imports {
			path := strings.Trim(dependency.Path.Value, "\"")
			seenClient = seenClient || strings.HasSuffix(path, "/internal/acp")
			seenProcess = seenProcess || strings.HasSuffix(path, "/internal/process")
			for _, forbidden := range []string{"/internal/providers/codex", "/internal/storage", "/internal/session", "/internal/app", "syscall", "golang.org/x/sys"} {
				if strings.Contains(path, forbidden) {
					t.Fatalf("adapter owns forbidden dependency: %s", path)
				}
			}
		}
	}
	if !seenClient || !seenProcess {
		t.Fatal("adapter bypasses audited foundations")
	}
}

func TestStartupCancellationAndInvalidDirectory(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "initializing")
	p, _, request := fixture(t, "init-timeout", func(c *Config) { c.Environment["ORCH_ACP_INIT_MARKER"] = marker })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := p.Start(ctx, request); done <- err }()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	deadline := bounded(t)
	for {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		select {
		case <-ticker.C:
		case <-deadline.Done():
			t.Fatal("initialization was not entered")
		}
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("startup cancellation cause=%v", err)
		}
	case <-deadline.Done():
		t.Fatal("startup cancellation hung")
	}
	info, err := p.Inspect(ports.SessionRef{SessionID: request.SessionID})
	if err != nil || !info.RootObserved || !info.Cleanup.Confirmed {
		t.Fatalf("startup cleanup=%+v err=%v", info, err)
	}
	request.SessionID = "invalid-dir"
	request.Task.WorkingDirectory = filepath.Join(t.TempDir(), "not-present")
	if _, err := p.Start(bounded(t), request); err == nil {
		t.Fatal("invalid working directory accepted")
	}
}

func TestLaunchSpecificationAndConfigurationCopies(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "space Ω")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	p, _, request := fixture(t, "echo", func(c *Config) {
		c.Directory = dir
		c.Args = append(c.Args, "--", "literal ; $(argument)")
		c.Environment["SENTINEL"] = "literal Ω"
	})
	p.config.Environment["ORCH_ACP_EXPECT_CWD"] = request.Task.WorkingDirectory
	start := p.start
	var spec process.Spec
	p.start = func(s process.Spec) (processHandle, error) { spec = s; return start(s) }
	ref, err := p.Start(bounded(t), request)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Wait(bounded(t), ref); err != nil {
		t.Fatal(err)
	}
	if !spec.InteractiveStdin || spec.Directory != dir || spec.Args[len(spec.Args)-1] != "literal ; $(argument)" {
		t.Fatalf("incorrect launch spec: directory=%q args=%q", spec.Directory, spec.Args)
	}
	found := false
	for _, entry := range spec.Environment {
		found = found || entry == "SENTINEL=literal Ω"
	}
	if !found {
		t.Fatal("environment override missing")
	}
	cfg := p.config
	cfg.Args = append([]string(nil), cfg.Args...)
	cfg.Environment = map[string]string{"copy": "original"}
	copyProvider, err := NewProvider(cfg)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Args[0] = "changed"
	cfg.Environment["copy"] = "changed"
	if copyProvider.config.Args[0] == "changed" || copyProvider.config.Environment["copy"] != "original" {
		t.Fatal("configuration is not isolated from caller mutation")
	}
}

func TestCancellationBeforeFirstUpdateNeverReportsSuccess(t *testing.T) {
	for i := 0; i < 8; i++ {
		p, _, request := fixture(t, "wait", nil)
		ref, err := p.Start(bounded(t), request)
		if err != nil {
			t.Fatal(err)
		}
		if err := p.RequestInterrupt(bounded(t), ref); err != nil {
			t.Fatal(err)
		}
		err = p.Wait(bounded(t), ref)
		if !errors.Is(err, context.Canceled) && !errors.Is(err, ErrExecutionFailed) {
			t.Fatalf("early cancellation invented success: %v", err)
		}
		info, _ := p.Inspect(ref)
		if !info.RootObserved || !info.Cleanup.Confirmed {
			t.Fatalf("early cancellation leaked process: %+v", info)
		}
	}
}

func TestStartupDeadlineReachesSupervisor(t *testing.T) {
	p, _, request := fixture(t, "success", func(c *Config) { c.StartupTimeout = 10 * time.Millisecond })
	p.start = func(spec process.Spec) (processHandle, error) { <-spec.Context.Done(); return nil, spec.Context.Err() }
	_, err := p.Start(bounded(t), request)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("startup deadline not propagated: %v", err)
	}
}
