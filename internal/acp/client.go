package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type ClientConfig struct {
	Info              Implementation
	UpdateBuffer      int
	PermissionHandler PermissionHandler
}

type Client struct {
	transport     *Transport
	config        ClientConfig
	mu            sync.Mutex
	initAttempted bool
	initialized   bool
	negotiated    InitializeResult
	sessions      map[SessionID]*Session
	updates       chan SessionUpdate
	updateDone    chan struct{}
}

func NewClient(t *Transport, config ClientConfig) (*Client, error) {
	if t == nil {
		return nil, errors.New("ACP transport is required")
	}
	if strings.TrimSpace(config.Info.Name) == "" || strings.TrimSpace(config.Info.Version) == "" {
		return nil, errors.New("ACP client implementation name/version are required")
	}
	if config.UpdateBuffer == 0 {
		config.UpdateBuffer = 64
	}
	if config.UpdateBuffer < 1 {
		return nil, errors.New("invalid ACP update buffer")
	}
	c := &Client{transport: t, config: config, sessions: make(map[SessionID]*Session), updates: make(chan SessionUpdate, config.UpdateBuffer), updateDone: make(chan struct{})}
	t.HandleNotification("session/update", c.onUpdate)
	t.HandleRequest("session/request_permission", c.onPermission)
	// Only the notification worker sends updates. Its completion must precede
	// closing Updates, so callbacks can never send on a closed channel.
	go func() { <-t.exited; close(c.updates); close(c.updateDone) }()
	return c, nil
}

func (c *Client) Updates() <-chan SessionUpdate { return c.updates }
func (c *Client) Close() error                  { return c.transport.Close() }
func (c *Client) WaitClosed(ctx context.Context) error {
	if ctx == nil {
		return errors.New("nil context")
	}
	select {
	case <-c.updateDone:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *Client) Initialize(ctx context.Context) (InitializeResult, error) {
	c.mu.Lock()
	if c.initAttempted {
		c.mu.Unlock()
		return InitializeResult{}, errors.New("ACP initialization already attempted or active")
	}
	c.initAttempted = true
	c.mu.Unlock()
	var raw json.RawMessage
	err := c.transport.Call(ctx, "initialize", struct {
		ProtocolVersion    int                `json:"protocolVersion"`
		ClientInfo         Implementation     `json:"clientInfo"`
		ClientCapabilities ClientCapabilities `json:"clientCapabilities"`
	}{ProtocolVersion, c.config.Info, ClientCapabilities{}}, &raw)
	if err != nil {
		return InitializeResult{}, err
	}
	var result InitializeResult
	if err = decodeObject(raw, &result); err != nil {
		return result, errors.Join(fmt.Errorf("decode initialize: %w", err), c.Close())
	}
	if result.ProtocolVersion != ProtocolVersion {
		return result, errors.Join(fmt.Errorf("%w: got %d", ErrVersionMismatch, result.ProtocolVersion), c.Close())
	}
	result.Raw = append(json.RawMessage(nil), raw...)
	c.mu.Lock()
	c.negotiated = cloneInitialization(result)
	c.initialized = true
	c.mu.Unlock()
	return result, nil
}

func cloneInitialization(value InitializeResult) InitializeResult {
	b, _ := json.Marshal(value)
	var result InitializeResult
	_ = json.Unmarshal(b, &result)
	result.Raw = append(json.RawMessage(nil), value.Raw...)
	return result
}

func (c *Client) initialization() (InitializeResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.initialized {
		return InitializeResult{}, ErrNotInitialized
	}
	return cloneInitialization(c.negotiated), nil
}

// Authenticate invokes only an explicitly selected advertised agent auth method.
// Terminal auth commands are not executed by this protocol package.
func (c *Client) Authenticate(ctx context.Context, methodID string) error {
	i, err := c.initialization()
	if err != nil {
		return err
	}
	for _, m := range i.AuthMethods {
		if m.ID == methodID && (m.Type == "" || m.Type == "agent") {
			var raw json.RawMessage
			if err := c.transport.Call(ctx, "authenticate", map[string]string{"methodId": methodID}, &raw); err != nil {
				return err
			}
			var object map[string]json.RawMessage
			return decodeObject(raw, &object)
		}
	}
	return fmt.Errorf("%w: authentication method %q", ErrUnsupported, methodID)
}

func (c *Client) NewSession(ctx context.Context, request SessionRequest) (*Session, error) {
	return c.openSession(ctx, "", request, false)
}
func (c *Client) Load(ctx context.Context, id SessionID, request SessionRequest) (*Session, error) {
	return c.openSession(ctx, id, request, true)
}

func (c *Client) openSession(ctx context.Context, id SessionID, request SessionRequest, load bool) (*Session, error) {
	i, err := c.initialization()
	if err != nil {
		return nil, err
	}
	if !filepath.IsAbs(request.CWD) {
		return nil, errors.New("ACP session cwd must be absolute")
	}
	// MCP launches are outside this initial foundation. Always send the required
	// empty list rather than advertising transports or silently activating tools.
	if len(request.MCPServers) > 0 {
		return nil, fmt.Errorf("%w: MCP configuration", ErrUnsupported)
	}
	request.MCPServers = []json.RawMessage{}
	method := "session/new"
	var params any = request
	if load {
		if !i.AgentCapabilities.LoadSession {
			return nil, fmt.Errorf("%w: session/load", ErrUnsupported)
		}
		if strings.TrimSpace(string(id)) == "" {
			return nil, ErrSessionUnknown
		}
		method = "session/load"
		params = struct {
			SessionRequest
			SessionID SessionID `json:"sessionId"`
		}{request, id}
	}
	var raw json.RawMessage
	if err = c.transport.Call(ctx, method, params, &raw); err != nil {
		return nil, err
	}
	var result SessionResult
	if err = decodeObject(raw, &result); err != nil {
		return nil, fmt.Errorf("decode %s: %w", method, err)
	}
	if load {
		result.SessionID = id
	}
	if strings.TrimSpace(string(result.SessionID)) == "" {
		return nil, fmt.Errorf("%w: missing sessionId", ErrProtocol)
	}
	result.Raw = append(json.RawMessage(nil), raw...)
	s := &Session{client: c, id: result.SessionID, cwd: request.CWD, initialization: i, result: result, state: PromptIdle}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sessions[s.id] != nil {
		return nil, fmt.Errorf("%w: duplicate native session ID", ErrProtocol)
	}
	c.sessions[s.id] = s
	return s, nil
}

func decodeObject(raw json.RawMessage, target any) error {
	trimmed := strings.TrimSpace(string(raw))
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return fmt.Errorf("%w: expected response object", ErrProtocol)
	}
	data := []byte(raw)
	var err error
	switch target.(type) {
	case *InitializeResult:
		data, err = projectObject(raw, []string{"protocolVersion", "agentInfo", "agentCapabilities", "authMethods", "_meta"}, "protocolVersion")
	case *SessionResult:
		data, err = projectObject(raw, []string{"sessionId", "modes", "configOptions", "_meta"})
	case *SessionUpdate:
		data, err = projectObject(raw, []string{"sessionId", "update", "_meta"}, "sessionId", "update")
	case *PermissionRequest:
		data, err = projectObject(raw, []string{"sessionId", "toolCall", "options", "_meta"}, "sessionId", "toolCall", "options")
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, target); err != nil {
		return fmt.Errorf("%w: %v", ErrProtocol, err)
	}
	return nil
}

func (c *Client) session(id SessionID) (*Session, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.sessions[id]
	if s == nil {
		return nil, ErrSessionUnknown
	}
	return s, nil
}

func (c *Client) Prompt(ctx context.Context, id SessionID, prompt []ContentBlock) (PromptResult, error) {
	s, err := c.session(id)
	if err != nil {
		return PromptResult{}, err
	}
	return s.Prompt(ctx, prompt)
}
func (c *Client) Cancel(ctx context.Context, id SessionID) error {
	if ctx == nil {
		return errors.New("nil context")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s, err := c.session(id)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.cancelRequested = true
	for _, p := range s.permissionCancels {
		p()
	}
	s.mu.Unlock()
	return c.transport.Notify(ctx, "session/cancel", map[string]SessionID{"sessionId": id})
}

func (c *Client) onUpdate(ctx context.Context, raw json.RawMessage) error {
	var update SessionUpdate
	if decodeObject(raw, &update) != nil || strings.TrimSpace(string(update.SessionID)) == "" {
		return fmt.Errorf("%w: session/update", ErrProtocol)
	}
	var fields map[string]json.RawMessage
	var kind string
	if json.Unmarshal(update.Update, &fields) != nil || json.Unmarshal(fields["sessionUpdate"], &kind) != nil || kind == "" {
		return fmt.Errorf("%w: session update discriminator", ErrProtocol)
	}
	update.Kind = kind
	update.Content = fields["content"]
	if id, exists := fields["toolCallId"]; exists {
		if err := json.Unmarshal(id, &update.ToolCallID); err != nil && (kind == "tool_call" || kind == "tool_call_update") {
			return fmt.Errorf("%w: toolCallId", ErrProtocol)
		}
	}
	update.Raw = append(json.RawMessage(nil), raw...)
	// Load can replay notifications before its response, so unknown native IDs
	// are preserved for the adapter rather than silently discarded.
	select {
	case c.updates <- update:
		return nil
	default:
	}
	timer := time.NewTimer(c.transport.config.StallTimeout)
	defer timer.Stop()
	select {
	case c.updates <- update:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return fmt.Errorf("%w: session updates", ErrBackpressure)
	}
}

func (c *Client) onPermission(ctx context.Context, raw json.RawMessage) (any, *RPCError) {
	var request PermissionRequest
	if decodeObject(raw, &request) != nil || request.SessionID == "" || request.ToolCall == nil || request.Options == nil {
		return nil, &RPCError{Code: InvalidParams, Message: "Invalid permission request"}
	}
	var tool struct {
		ID string `json:"toolCallId"`
	}
	exactTool, toolErr := projectObject(request.ToolCall, []string{"toolCallId"}, "toolCallId")
	if toolErr != nil || json.Unmarshal(exactTool, &tool) != nil || tool.ID == "" {
		return nil, &RPCError{Code: InvalidParams, Message: "Invalid permission tool call"}
	}
	for _, option := range request.Options {
		if option.OptionID == "" || option.Name == "" || option.Kind == "" {
			return nil, &RPCError{Code: InvalidParams, Message: "Invalid permission option"}
		}
		switch option.Kind {
		case "allow_once", "allow_always", "reject_once", "reject_always":
		default:
			return nil, &RPCError{Code: InvalidParams, Message: "Unsupported permission option kind"}
		}
	}
	offered := make(map[string]bool, len(request.Options))
	for _, option := range request.Options {
		offered[option.OptionID] = true
	}
	request.Raw = append(json.RawMessage(nil), raw...)
	response := func(outcome PermissionOutcome) (any, *RPCError) {
		return struct {
			Outcome PermissionOutcome `json:"outcome"`
		}{outcome}, nil
	}
	denied := PermissionOutcome{Outcome: "cancelled"}
	s, err := c.session(request.SessionID)
	if err != nil {
		return response(denied)
	}
	s.mu.Lock()
	if s.cancelRequested || c.config.PermissionHandler == nil {
		s.mu.Unlock()
		return response(denied)
	}
	permissionCtx, cancel := context.WithCancel(ctx)
	s.nextPermission++
	key := s.nextPermission
	if s.permissionCancels == nil {
		s.permissionCancels = make(map[uint64]context.CancelFunc)
	}
	s.permissionCancels[key] = cancel
	s.mu.Unlock()
	outcome, err := c.config.PermissionHandler(permissionCtx, request)
	pending := &permissionReply{session: s, key: key, ctx: permissionCtx, cancel: cancel, outcome: denied}
	if err != nil || permissionCtx.Err() != nil {
		return pending, nil
	}
	if outcome.Outcome == "cancelled" {
		return pending, nil
	}
	if outcome.Outcome == "selected" && offered[outcome.OptionID] {
		pending.outcome = outcome
		return pending, nil
	}
	pending.rpcErr = &RPCError{Code: InvalidParams, Message: "Permission decision did not select an offered option"}
	return pending, nil
}

// Keep cancellation evidence alive until the serial writer commits a reply.
// A later session/cancel can only be written after that committed reply, or
// can cancel this context before commitment. No mutex spans stream.Write.
type permissionReply struct {
	session *Session
	key     uint64
	ctx     context.Context
	cancel  context.CancelFunc
	outcome PermissionOutcome
	rpcErr  *RPCError
	once    sync.Once
}

func (p *permissionReply) prepareWire() (any, *RPCError) {
	p.session.mu.Lock()
	outcome := p.outcome
	rpcErr := p.rpcErr
	if p.ctx.Err() != nil || p.session.cancelRequested {
		outcome = PermissionOutcome{Outcome: "cancelled"}
		rpcErr = nil
	}
	p.session.mu.Unlock()
	p.finish()
	return struct {
		Outcome PermissionOutcome `json:"outcome"`
	}{outcome}, rpcErr
}
func (p *permissionReply) finish() {
	p.once.Do(func() {
		p.cancel()
		p.session.mu.Lock()
		delete(p.session.permissionCancels, p.key)
		p.session.mu.Unlock()
	})
}
