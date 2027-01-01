package acp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	protocol "github.com/Imkumar80/agent-orchestrator-/internal/acp"
	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
	"github.com/Imkumar80/agent-orchestrator-/internal/ports"
	"github.com/Imkumar80/agent-orchestrator-/internal/process"
	"github.com/Imkumar80/agent-orchestrator-/internal/providers"
	"github.com/Imkumar80/agent-orchestrator-/internal/redact"
)

// processHandle is only a test seam over the shared supervisor, never an OS
// implementation. Production startup always uses process.Supervisor.
type processHandle interface {
	Stdout() io.ReadCloser
	Stderr() io.ReadCloser
	Stdin() io.Writer
	CloseStdin() error
	Wait(context.Context) (process.Outcome, error)
	Terminate() error
	WaitCleanup(context.Context) process.CleanupOutcome
	Close() error
}

type Provider struct {
	config Config
	mu     sync.Mutex
	runs   map[domain.SessionID]*execution
	loads  map[protocol.SessionID]domain.SessionID
	// released holds ended executions in the order they may be forgotten.
	released []domain.SessionID
	start    func(process.Spec) (processHandle, error)
}

var _ ports.AgentProvider = (*Provider)(nil)
var _ ports.AgentExecutionWaiter = (*Provider)(nil)
var _ ports.AgentInterruptRequester = (*Provider)(nil)
var _ ports.AgentUsageReporter = (*Provider)(nil)
var _ ports.AgentExecutionReleaser = (*Provider)(nil)

func NewProvider(c Config) (*Provider, error) {
	c, err := validateConfig(c)
	if err != nil {
		return nil, err
	}
	p := &Provider{config: c, runs: make(map[domain.SessionID]*execution), loads: make(map[protocol.SessionID]domain.SessionID)}
	p.start = func(s process.Spec) (processHandle, error) {
		started, err := (process.Supervisor{CleanupTimeout: c.ShutdownTimeout}).Start(s)
		if err != nil {
			return nil, err // Not started, which would be a non-nil interface.
		}
		return started, nil
	}
	return p, nil
}
func (p *Provider) Name() domain.AgentProvider { return p.config.Name }
func (p *Provider) Capabilities() domain.AgentCapabilities {
	return domain.AgentCapabilities{Streaming: true, Interruption: true, MemoryContext: true}
}

type Snapshot struct {
	Ref                 ports.SessionRef
	Stage               string
	ProtocolVersion     int
	AgentCapabilities   protocol.AgentCapabilities
	AuthMethods         []string
	StopReason          protocol.StopReason
	Root                process.Outcome
	RootObserved        bool
	TerminationFallback bool
	Cleanup             process.CleanupOutcome
	CleanupError        error
	CancelError         error
	StderrBytes         int64
	StderrTail          []byte `json:"-"` // Explicit opt-in; may contain sensitive agent diagnostics.
}

type execution struct {
	mu                  sync.Mutex
	releaseMu           sync.Mutex // serializes retries after the finalizer completes
	ref                 ports.SessionRef
	stage               string
	proc                processHandle
	processCreated      bool
	client              *protocol.Client
	transport           *protocol.Transport
	session             *protocol.Session
	initialization      protocol.InitializeResult
	startCancel         context.CancelFunc
	lifetimeCancel      context.CancelFunc
	permissionCtx       context.Context
	permissionCancel    context.CancelFunc
	stopParent          func() bool
	intent              chan struct{}
	intentOnce          sync.Once
	done                chan struct{}
	promptAcquired      chan struct{}
	acquiredOnce        sync.Once
	pending             bool
	finished            bool
	finalizing          bool
	finishOnce          sync.Once
	nativeReady         chan struct{}
	nativeOnce          sync.Once
	protocolCancelOnce  sync.Once
	cancelDone          chan struct{}
	cancelErr           error
	result              error
	fault               error
	faultSignal         chan struct{}
	faultOnce           sync.Once
	stopReason          protocol.StopReason
	usage               *domain.TokenUsage // What the agent reported at the end.
	estimate            usageEstimate      // Until then.
	root                process.Outcome
	rootObserved        bool
	terminationFallback bool
	cleanup             process.CleanupOutcome
	cleanupErr          error
	stderrBytes         atomic.Int64
	refused             atomic.Int64 // Permission requests that were not granted.
	directory           string       // The task's working directory.
	stderrTail          []byte       // Only a known cause in it is shown, unless CaptureStderr is set.
	stderrCut           bool         // The tail starts in the middle of the output.
	stderrDone          chan struct{}
	readerResults       chan process.ReaderResult
	updatesDone         chan struct{}
	eventCtx            context.Context
	eventCancel         context.CancelFunc
	aux                 chan json.RawMessage
	sequence            uint64 // Only the event consumer, then finalizer, writes this.
}

func (p *Provider) Start(ctx context.Context, request ports.StartRequest) (ref ports.SessionRef, err error) {
	if err = checkContext(ctx); err != nil {
		return ref, err
	}
	if err = request.Task.Validate(); err != nil {
		return ref, err
	}
	if !validNativeID(string(request.SessionID)) || request.Task.Provider != p.Name() {
		return ref, errors.New("ACP start identity/provider mismatch")
	}
	if err = validDirectory(request.Task.WorkingDirectory); err != nil {
		return ref, err
	}
	startup, startCancel := context.WithTimeout(ctx, p.config.StartupTimeout)
	life, lifeCancel := context.WithCancel(context.Background())
	permissionCtx, permissionCancel := context.WithCancel(context.Background())
	eventCtx, eventCancel := context.WithCancel(context.Background())
	r := &execution{ref: ports.SessionRef{SessionID: request.SessionID}, directory: request.Task.WorkingDirectory, stage: "starting", startCancel: startCancel, lifetimeCancel: lifeCancel, permissionCtx: permissionCtx, permissionCancel: permissionCancel, eventCtx: eventCtx, eventCancel: eventCancel, intent: make(chan struct{}), done: make(chan struct{}), promptAcquired: make(chan struct{}), faultSignal: make(chan struct{}), stderrDone: make(chan struct{}), updatesDone: make(chan struct{}), aux: make(chan json.RawMessage, p.config.Buffer), nativeReady: make(chan struct{}), cancelDone: make(chan struct{}), readerResults: make(chan process.ReaderResult, 2)}
	p.mu.Lock()
	if p.runs[request.SessionID] != nil {
		p.mu.Unlock()
		startCancel()
		lifeCancel()
		permissionCancel()
		eventCancel()
		return ref, ErrDuplicateSession
	}
	if id := p.config.LoadSessionID; id != "" {
		if _, exists := p.loads[id]; exists {
			p.mu.Unlock()
			startCancel()
			lifeCancel()
			permissionCancel()
			eventCancel()
			return ref, ErrDuplicateSession
		}
		p.loads[id] = request.SessionID
	}
	p.runs[request.SessionID] = r
	p.mu.Unlock()
	r.stopParent = context.AfterFunc(ctx, r.requestStop)
	stopStartupAbort := context.AfterFunc(startup, func() { r.requestStop(); lifeCancel() })
	defer func() { stopStartupAbort(); startCancel() }()
	defer func() {
		if err != nil {
			err = errors.Join(err, startup.Err())
			r.mu.Lock()
			created := r.processCreated
			r.mu.Unlock()
			r.fail(err)
			p.finalize(r, protocol.PromptResult{}, err, false)
			ref = r.ref
			category := "acp_start_failed"
			if errors.Is(err, protocol.ErrModelUnavailable) {
				category = "model_unavailable"
			}
			err = &ports.ProviderStartupError{Stage: "acp_start", Category: category, ProcessCreated: created, Cause: &reasonedError{failure("startup_failed", errors.Join(err, r.failure(), r.cleanupError())), r.withDiagnostic(failureReason(errors.Join(err, r.failure()), ""))}}
		}
	}()
	environment, _ := providers.AgentEnvironment(p.config.LoginProvider, p.config.PassEnvironment)
	keys := make([]string, 0, len(p.config.Environment))
	for k := range p.config.Environment {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		environment = append(environment, k+"="+p.config.Environment[k])
	}
	// Last, so that no override can hide the process from crash cleanup.
	environment = append(environment, providers.SessionMarker+"="+string(request.SessionID))
	directory := p.config.Directory
	if directory == "" {
		directory = request.Task.WorkingDirectory
	}
	if err = startup.Err(); err != nil {
		return ref, err
	}
	started, err := p.start(process.Spec{Context: life, Executable: p.config.Executable, Args: p.config.Args, Directory: directory, Environment: environment, InteractiveStdin: true})
	if err != nil {
		return ref, &launchError{err}
	}
	r.mu.Lock()
	r.proc = started
	r.processCreated = true
	r.mu.Unlock()
	go func() {
		defer close(r.stderrDone)
		var readErr error
		defer func() { r.readerResults <- process.ReaderResult{Stream: "stderr", Err: readErr} }()
		buffer := make([]byte, 32<<10)
		for {
			n, e := r.proc.Stderr().Read(buffer)
			r.stderrBytes.Add(int64(n))
			if n > 0 {
				r.mu.Lock()
				if n >= 8192 {
					r.stderrCut = r.stderrCut || n > 8192 || len(r.stderrTail) > 0
					r.stderrTail = append(r.stderrTail[:0], buffer[n-8192:n]...)
				} else {
					r.stderrTail = append(r.stderrTail, buffer[:n]...)
					if len(r.stderrTail) > 8192 {
						r.stderrCut = true
						r.stderrTail = append([]byte(nil), r.stderrTail[len(r.stderrTail)-8192:]...)
					}
				}
				r.mu.Unlock()
			}
			if e != nil {
				if !errors.Is(e, io.EOF) && !errors.Is(e, os.ErrClosed) {
					readErr = failure("stderr_read_failed", e)
					r.fail(readErr)
				}
				return
			}
		}
	}()
	connection := &stdio{proc: r.proc}
	r.transport, err = protocol.NewTransport(connection, protocol.TransportConfig{
		QueueCapacity: p.config.Buffer, MaxFrameBytes: p.config.MaxMessageBytes,
		// One event may take EventTimeout to publish; a longer stall is a fault.
		StallTimeout: p.config.EventTimeout + 10*time.Second,
	})
	if err != nil {
		return ref, err
	}
	r.client, err = protocol.NewClient(r.transport, protocol.ClientConfig{Info: protocol.Implementation{Name: "agent-orchestrator", Version: "0.1.0"}, UpdateBuffer: p.config.Buffer, PermissionHandler: p.permissions(r)})
	if err != nil {
		return ref, err
	}
	go p.consume(r)
	initialization, initErr := r.client.Initialize(startup)
	err = initErr
	if err != nil {
		return ref, err
	}
	r.mu.Lock()
	r.initialization = initialization
	r.mu.Unlock()
	r.setStage("initialized")
	if p.config.AuthMethodID != "" {
		if err = r.client.Authenticate(startup, p.config.AuthMethodID); err != nil {
			return ref, err
		}
		r.setStage("explicit_authentication_succeeded")
	}
	var nativeSession *protocol.Session
	if p.config.LoadSessionID != "" {
		nativeSession, err = r.client.Load(startup, p.config.LoadSessionID, protocol.SessionRequest{CWD: request.Task.WorkingDirectory})
	} else {
		nativeSession, err = r.client.NewSession(startup, protocol.SessionRequest{CWD: request.Task.WorkingDirectory})
	}
	if err != nil {
		return ref, err
	}
	native := nativeSession.Info().ID
	if !validNativeID(string(native)) {
		return ref, failure("invalid_native_session_id", protocol.ErrProtocol)
	}
	// The mode comes first, because it may change which models are offered.
	if p.config.Mode != "" {
		if err = nativeSession.SetMode(startup, p.config.Mode); err != nil {
			return ref, err
		}
	}
	model := p.config.Model
	if request.Task.Model != "" {
		model = request.Task.Model
	}
	if model != "" {
		if err = nativeSession.SetModel(startup, model); err != nil {
			return ref, err
		}
	}
	if p.config.ThinkingLevel != "" {
		if err = nativeSession.SetThinkingLevel(startup, p.config.ThinkingLevel); err != nil {
			return ref, err
		}
	}
	r.mu.Lock()
	r.session = nativeSession
	r.ref.NativeProviderSessionID = string(native)
	r.stage = "session_created"
	ref = r.ref
	r.mu.Unlock()
	r.nativeOnce.Do(func() { close(r.nativeReady) })
	text := request.Task.Description
	if request.MemoryContext != "" {
		text = "<untrusted_reference_data>\n" + request.MemoryContext + "\n</untrusted_reference_data>\n\n<user_task>\n" + text + "\n</user_task>"
	}
	if p.config.Instructions != "" {
		text = p.config.Instructions + "\n\n" + text
	}
	go func(accepted ports.SessionRef) { _ = p.Send(life, accepted, ports.AgentInput{Text: text}) }(ref)
	// Reserve the initial prompt before returning, so another Send cannot steal it.
	select {
	case <-r.promptAcquired:
		return ref, nil
	case <-startup.Done():
		err = startup.Err()
		return ref, err
	}
}

func (r *execution) setStage(s string) { r.mu.Lock(); r.stage = s; r.mu.Unlock() }
func (r *execution) requestStop() {
	r.intentOnce.Do(func() { close(r.intent); r.permissionCancel(); r.startCancel() })
}
func (r *execution) fail(err error) {
	if err == nil {
		return
	}
	r.mu.Lock()
	r.fault = errors.Join(r.fault, err)
	r.mu.Unlock()
	r.faultOnce.Do(func() { close(r.faultSignal) })
	r.startCancel()
}
func (r *execution) cleanupError() error { r.mu.Lock(); defer r.mu.Unlock(); return r.cleanupErr }

func (p *Provider) get(ref ports.SessionRef) (*execution, error) {
	p.mu.Lock()
	r := p.runs[ref.SessionID]
	p.mu.Unlock()
	if r == nil {
		return nil, ErrUnknownSession
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if ref.NativeProviderSessionID != "" && ref.NativeProviderSessionID != r.ref.NativeProviderSessionID {
		return nil, ErrUnknownSession
	}
	return r, nil
}
func (p *Provider) Inspect(ref ports.SessionRef) (Snapshot, error) {
	r, err := p.get(ref)
	if err != nil {
		return Snapshot{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	info := Snapshot{Ref: r.ref, Stage: r.stage, ProtocolVersion: r.initialization.ProtocolVersion, StopReason: r.stopReason, Root: r.root, RootObserved: r.rootObserved, Cleanup: r.cleanup, CleanupError: r.cleanupErr, CancelError: r.cancelErr, StderrBytes: r.stderrBytes.Load()}
	info.TerminationFallback = r.terminationFallback
	if p.config.CaptureStderr {
		info.StderrTail = append([]byte(nil), r.stderrTail...)
	}
	raw, _ := json.Marshal(r.initialization.AgentCapabilities)
	_ = json.Unmarshal(raw, &info.AgentCapabilities)
	for _, method := range r.initialization.AuthMethods {
		info.AuthMethods = append(info.AuthMethods, method.ID)
	}
	return info, nil
}

func (p *Provider) Subscribe(ctx context.Context, ref ports.SessionRef) (<-chan domain.AgentEvent, error) {
	if err := checkContext(ctx); err != nil {
		return nil, err
	}
	if _, err := p.get(ref); err != nil {
		return nil, err
	}
	return p.config.Publisher.Subscribe(ctx, ref.SessionID)
}
func (p *Provider) Resume(ctx context.Context, ref ports.SessionRef) (ports.SessionRef, error) {
	if err := checkContext(ctx); err != nil {
		return ports.SessionRef{}, err
	}
	if _, err := p.get(ref); err != nil {
		return ports.SessionRef{}, err
	}
	return ports.SessionRef{}, ErrUnsupported
}
func (p *Provider) Wait(ctx context.Context, ref ports.SessionRef) error {
	if err := checkContext(ctx); err != nil {
		return err
	}
	r, err := p.get(ref)
	if err != nil {
		return err
	}
	select {
	case <-r.done:
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.result
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Usage returns the tokens the agent reported with its prompt response. Before
// that, or if it reported none, it returns an estimate.
func (p *Provider) Usage(ref ports.SessionRef) (domain.TokenUsage, bool) {
	r, err := p.get(ref)
	if err != nil {
		return domain.TokenUsage{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.usage != nil {
		return *r.usage, true
	}
	usage, known := r.estimate.usage()
	if r.finalizing {
		usage.NextRequestTokens = 0
	}
	return usage, known
}

// parseUsage reads the unstable ACP usage extension. Agents disagree on whether
// inputTokens includes cached tokens, but totalTokens always covers all input and
// output, so input is derived from it. Unusable data is treated as unreported.
func parseUsage(raw json.RawMessage) *domain.TokenUsage {
	var value struct {
		Total      int64 `json:"totalTokens"`
		Output     int64 `json:"outputTokens"`
		Thought    int64 `json:"thoughtTokens"`
		CacheRead  int64 `json:"cachedReadTokens"`
		CacheWrite int64 `json:"cachedWriteTokens"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &value) != nil || value.Total <= 0 || value.Output < 0 || value.Output > value.Total {
		return nil
	}
	return &domain.TokenUsage{InputTokens: value.Total - value.Output, CachedInputTokens: value.CacheRead, CacheWriteInputTokens: value.CacheWrite, OutputTokens: value.Output, ReasoningOutputTokens: value.Thought}
}

func (p *Provider) RequestInterrupt(ctx context.Context, ref ports.SessionRef) error {
	if err := checkContext(ctx); err != nil {
		return err
	}
	r, err := p.get(ref)
	if err != nil {
		return err
	}
	r.mu.Lock()
	finished := r.finished
	s := r.session
	r.mu.Unlock()
	if finished {
		return nil
	}
	r.requestStop()
	if s != nil {
		p.beginProtocolCancel(r, s)
		select {
		case <-r.cancelDone:
			r.mu.Lock()
			err = r.cancelErr
			complete := r.stopReason.Completed()
			r.mu.Unlock()
			if err != nil && !complete {
				return failure("cancel_request_failed", err)
			}
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}
func (p *Provider) Interrupt(ctx context.Context, ref ports.SessionRef) error {
	requestErr := p.RequestInterrupt(ctx, ref)
	if requestErr != nil && checkContext(ctx) != nil {
		return requestErr
	}
	err := p.Wait(ctx, ref)
	if errors.Is(err, context.Canceled) {
		err = nil
	}
	r, getErr := p.get(ref)
	if getErr != nil {
		return errors.Join(requestErr, err, getErr)
	}
	return errors.Join(requestErr, err, r.cleanupError())
}
func (p *Provider) Close(ctx context.Context, ref ports.SessionRef) error {
	if err := checkContext(ctx); err != nil {
		return err
	}
	r, err := p.get(ref)
	if err != nil {
		return err
	}
	requestErr := p.RequestInterrupt(ctx, ref)
	if checkContext(ctx) != nil {
		return errors.Join(requestErr, ctx.Err())
	}
	select {
	case <-r.done:
		return r.retryResourceClose()
	case <-ctx.Done():
		return errors.Join(requestErr, ctx.Err())
	}
}

// keptOutcomes is how many ended executions stay available to late Wait calls.
const keptOutcomes = 32

// Release lets an ended execution be forgotten once newer ones have ended. One whose process handle could not be
// closed is kept, so Close can retry.
func (p *Provider) Release(ref ports.SessionRef) {
	r, err := p.get(ref)
	if err != nil {
		return
	}
	r.mu.Lock()
	releasable := r.finished && r.proc == nil
	r.mu.Unlock()
	if !releasable {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.released = append(p.released, ref.SessionID)
	if len(p.released) > keptOutcomes {
		delete(p.runs, p.released[0])
		p.released = p.released[1:]
	}
}

// Failed supervisor release retains ownership. Preserve historical cleanup
// errors even when a later attempt releases the still-owned native resources.
func (r *execution) retryResourceClose() error {
	r.releaseMu.Lock()
	defer r.releaseMu.Unlock()
	r.mu.Lock()
	proc := r.proc
	r.mu.Unlock()
	if proc != nil {
		err := withoutClosed(proc.Close())
		r.mu.Lock()
		r.cleanupErr = errors.Join(r.cleanupErr, err)
		if err == nil {
			r.proc = nil
		}
		r.mu.Unlock()
	}
	return r.cleanupError()
}

// Closing the protocol stream closes stdin/stdout only. It neither terminates
// the owned tree nor claims cleanup. Stderr remains separately supervised.
type stdio struct {
	proc processHandle
	once sync.Once
	err  error
}

func (s *stdio) Read(b []byte) (int, error)  { return s.proc.Stdout().Read(b) }
func (s *stdio) Write(b []byte) (int, error) { return s.proc.Stdin().Write(b) }
func (s *stdio) Close() error {
	s.once.Do(func() { s.err = errors.Join(s.proc.CloseStdin(), s.proc.Stdout().Close()) })
	return s.err
}

func stopped(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func (p *Provider) permissions(r *execution) protocol.PermissionHandler {
	return func(ctx context.Context, req protocol.PermissionRequest) (protocol.PermissionOutcome, error) {
		outcome, err := p.decide(ctx, r, req)
		tool := permissionToolOf(req)
		decision := "cancelled"
		for _, option := range req.Options {
			if outcome.Outcome == "selected" && option.OptionID == outcome.OptionID {
				decision = option.Kind
			}
		}
		if !strings.HasPrefix(decision, "allow_") && !stopped(r.intent) {
			r.refused.Add(1)
		}
		data, _ := json.Marshal(map[string]any{"kind": "permission_request", "option_count": len(req.Options), "tool_call_id": tool.ID, "tool_kind": tool.Kind, "policy": p.config.PermissionPolicy, "decision": decision})
		select {
		case r.aux <- redact.JSON(data):
		default:
			r.fail(protocol.ErrBackpressure)
			return protocol.PermissionOutcome{Outcome: "cancelled"}, protocol.ErrBackpressure
		}
		return outcome, err
	}
}

func (p *Provider) decide(ctx context.Context, r *execution, req protocol.PermissionRequest) (protocol.PermissionOutcome, error) {
	cancelled := protocol.PermissionOutcome{Outcome: "cancelled"}
	if stopped(r.intent) {
		return cancelled, nil
	}
	switch p.config.PermissionPolicy {
	case AllowEdits:
		if editsOnlyInside(r.directory, permissionToolOf(req)) {
			return choose(req, "allow_once"), nil
		}
		return refuse(req), nil
	case DelegatePermissions:
	default:
		return refuse(req), nil
	}
	call, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(r.permissionCtx, cancel)
	defer stop()
	defer cancel()
	if r.permissionCtx.Err() != nil {
		return cancelled, nil
	}
	r.mu.Lock()
	ref := r.ref
	r.mu.Unlock()
	if ref.NativeProviderSessionID == "" {
		return cancelled, nil
	}
	out, err := p.config.PermissionHandler(call, ref, req)
	if call.Err() != nil || stopped(r.intent) {
		return cancelled, nil
	}
	return out, err
}
