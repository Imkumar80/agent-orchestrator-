// Package acp adapts a configured ACP v1 subprocess to the orchestrator port.
// It implements no agent-specific CLI, authentication or tool behavior.
package acp

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	protocol "github.com/Imkumar80/agent-orchestrator-/internal/acp"
	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
	"github.com/Imkumar80/agent-orchestrator-/internal/ports"
)

var (
	ErrUnknownSession   = errors.New("unknown ACP provider session")
	ErrDuplicateSession = errors.New("ACP provider session already exists")
	ErrSessionClosed    = errors.New("ACP provider execution is closed")
	ErrUnsupported      = protocol.ErrUnsupported
	ErrExecutionFailed  = errors.New("ACP execution failed")
)

// Failure preserves its cause for errors.Is/As without rendering untrusted
// protocol messages, prompts, environment values or stderr into application logs.
type Failure struct {
	Code  string
	Cause error
}

func (e *Failure) Error() string             { return "ACP " + e.Code }
func (e *Failure) Unwrap() error             { return e.Cause }
func failure(code string, cause error) error { return &Failure{Code: code, Cause: cause} }

type PermissionPolicy string
type PermissionHandler func(context.Context, ports.SessionRef, protocol.PermissionRequest) (protocol.PermissionOutcome, error)

const (
	// DenyPermissions refuses every request.
	DenyPermissions PermissionPolicy = "deny"
	// AllowEdits approves, one at a time, file edits inside the task's directory
	// and refuses everything else, such as commands and network access.
	AllowEdits          PermissionPolicy = "allow_edits"
	DelegatePermissions PermissionPolicy = "callback"
)

type Config struct {
	Name              domain.AgentProvider
	Executable        string
	Args              []string
	Directory         string            // Launch cwd; native session cwd always comes from the task.
	Environment       map[string]string // Overrides, never logged or published.
	StartupTimeout    time.Duration
	ShutdownTimeout   time.Duration
	DrainTimeout      time.Duration
	EventTimeout      time.Duration
	Buffer            int
	MaxMessageBytes   int                  // Largest protocol message; zero selects the default.
	PassEnvironment   []string             // Secret-looking server variables the agent may see.
	LoginProvider     domain.AgentProvider // Whose login variables the agent may see; empty for none.
	CaptureStderr     bool                 // Opt-in trusted diagnostics, never events or logs.
	PermissionPolicy  PermissionPolicy
	PermissionHandler PermissionHandler
	AuthMethodID      string             // Explicit selection only; empty does not authenticate.
	LoadSessionID     protocol.SessionID // Explicit conversation load on a NEW task.
	Model             string             // Must be offered by the agent; empty keeps its default.
	Mode              string             // Must be offered by the agent; empty keeps its default.
	ThinkingLevel     string             // Must be offered for the selected model; empty keeps the default.
	Instructions      string             // Put in front of every task; empty adds nothing.
	Publisher         ports.EventPublisher
}

func validateConfig(c Config) (Config, error) {
	if err := c.Name.Validate(); err != nil {
		return c, err
	}
	if c.Publisher == nil {
		return c, errors.New("ACP event publisher is required")
	}
	if c.Executable == "" {
		return c, errors.New("ACP executable is required")
	}
	path, err := exec.LookPath(c.Executable)
	if err != nil {
		return c, failure("executable_lookup_failed", err)
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return c, failure("executable_path_invalid", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return c, failure("executable_invalid", err)
	}
	if !info.Mode().IsRegular() || runtime.GOOS != "windows" && info.Mode().Perm()&0111 == 0 {
		return c, errors.New("ACP executable must be an executable regular file")
	}
	if runtime.GOOS == "windows" && (strings.EqualFold(filepath.Ext(path), ".cmd") || strings.EqualFold(filepath.Ext(path), ".bat")) {
		return c, errors.New("configure an executable directly; ACP shell shims are unsupported")
	}
	c.Executable = path
	c.Args = append([]string(nil), c.Args...)
	for _, arg := range c.Args {
		if strings.ContainsRune(arg, 0) {
			return c, errors.New("ACP argument contains NUL")
		}
	}
	env := make(map[string]string, len(c.Environment))
	for k, v := range c.Environment {
		if k == "" || strings.ContainsAny(k, "=\x00") || strings.ContainsRune(v, 0) {
			return c, errors.New("invalid ACP environment override")
		}
		env[k] = v
	}
	c.Environment = env
	if c.Directory != "" {
		if err := validDirectory(c.Directory); err != nil {
			return c, err
		}
	}
	for _, item := range []struct {
		value    *time.Duration
		fallback time.Duration
	}{{&c.StartupTimeout, 2 * time.Minute}, {&c.ShutdownTimeout, 2 * time.Second}, {&c.DrainTimeout, 2 * time.Second}, {&c.EventTimeout, time.Second}} {
		if *item.value == 0 {
			*item.value = item.fallback
		}
		if *item.value < 0 {
			return c, errors.New("ACP timeouts must be positive")
		}
	}
	if c.Buffer == 0 {
		c.Buffer = 64
	}
	if c.Buffer < 1 || c.Buffer > 4096 {
		return c, errors.New("ACP buffer must be between 1 and 4096")
	}
	if c.MaxMessageBytes == 0 {
		c.MaxMessageBytes = protocol.DefaultMaxFrameBytes
	}
	if c.PermissionPolicy == "" {
		c.PermissionPolicy = DenyPermissions
	}
	if c.PermissionPolicy != DenyPermissions && c.PermissionPolicy != AllowEdits && c.PermissionPolicy != DelegatePermissions {
		return c, errors.New("unsupported ACP permission policy")
	}
	if c.PermissionPolicy == DelegatePermissions && c.PermissionHandler == nil {
		return c, errors.New("ACP callback permission policy requires a handler")
	}
	if c.PermissionPolicy != DelegatePermissions && c.PermissionHandler != nil {
		return c, errors.New("ACP permission handler requires explicit callback policy")
	}
	if c.LoadSessionID != "" && !validNativeID(string(c.LoadSessionID)) {
		return c, errors.New("invalid ACP load session identifier")
	}
	return c, nil
}

func validDirectory(path string) error {
	if !filepath.IsAbs(path) {
		return errors.New("ACP directory must be absolute")
	}
	info, err := os.Stat(path)
	if err != nil {
		return failure("working_directory_invalid", err)
	}
	if !info.IsDir() {
		return errors.New("ACP working directory is not a directory")
	}
	return nil
}
func validNativeID(s string) bool {
	return s != "" && len(s) <= 4096 && s == strings.TrimSpace(s) && !strings.ContainsAny(s, "\x00\r\n")
}
func checkContext(ctx context.Context) error {
	if ctx == nil {
		return errors.New("nil context")
	}
	return ctx.Err()
}
