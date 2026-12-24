package acp

import (
	"bytes"
	"context"
	"encoding/json"
)

const ProtocolVersion = 1
const SchemaCommit = "ecd176573e2fe06ec67c4a7b223f71e11825df52"

type Implementation struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Title   string `json:"title,omitempty"`
}

func (i *Implementation) UnmarshalJSON(data []byte) error {
	type plain Implementation
	exact, err := projectObject(data, []string{"name", "version", "title"}, "name", "version")
	if err != nil {
		return err
	}
	return json.Unmarshal(exact, (*plain)(i))
}

// This foundation implements no client filesystem, terminal, auth-terminal,
// or elicitation service. Its initialize capabilities are deliberately empty.
type ClientCapabilities struct{}

type AgentCapabilities struct {
	LoadSession        bool `json:"loadSession,omitempty"`
	PromptCapabilities struct {
		Image           bool `json:"image,omitempty"`
		Audio           bool `json:"audio,omitempty"`
		EmbeddedContext bool `json:"embeddedContext,omitempty"`
	} `json:"promptCapabilities,omitempty"`
	MCPCapabilities struct {
		HTTP bool `json:"http,omitempty"`
		SSE  bool `json:"sse,omitempty"`
	} `json:"mcpCapabilities,omitempty"`
	SessionCapabilities map[string]json.RawMessage `json:"sessionCapabilities,omitempty"`
}

func (a *AgentCapabilities) UnmarshalJSON(data []byte) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		*a = AgentCapabilities{}
		return nil
	}
	type plain AgentCapabilities
	exact, err := projectObject(data, []string{"loadSession", "promptCapabilities", "mcpCapabilities", "sessionCapabilities"})
	if err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(exact, &fields)
	for key, keys := range map[string][]string{"promptCapabilities": {"image", "audio", "embeddedContext"}, "mcpCapabilities": {"http", "sse"}} {
		if value, ok := fields[key]; ok && string(value) != "null" {
			fields[key], err = projectObject(value, keys)
			if err != nil {
				return err
			}
		}
	}
	exact, err = json.Marshal(fields)
	if err != nil {
		return err
	}
	return json.Unmarshal(exact, (*plain)(a))
}

type AuthMethod struct {
	ID          string          `json:"id"`
	Name        string          `json:"name"`
	Type        string          `json:"type,omitempty"`
	Description string          `json:"description,omitempty"`
	Raw         json.RawMessage `json:"-"`
}

func (a *AuthMethod) UnmarshalJSON(data []byte) error {
	type plain AuthMethod
	exact, err := projectObject(data, []string{"id", "name", "type", "description", "_meta"}, "id", "name")
	if err != nil {
		return err
	}
	if err := json.Unmarshal(exact, (*plain)(a)); err != nil {
		return err
	}
	a.Raw = append(a.Raw[:0], data...)
	return nil
}

type InitializeResult struct {
	ProtocolVersion   int               `json:"protocolVersion"`
	AgentInfo         *Implementation   `json:"agentInfo,omitempty"`
	AgentCapabilities AgentCapabilities `json:"agentCapabilities"`
	AuthMethods       []AuthMethod      `json:"authMethods,omitempty"`
	Raw               json.RawMessage   `json:"-"`
}

type SessionID string
type SessionRequest struct {
	CWD        string            `json:"cwd"`
	MCPServers []json.RawMessage `json:"mcpServers"`
}
type SessionResult struct {
	SessionID     SessionID       `json:"sessionId"`
	Modes         json.RawMessage `json:"modes,omitempty"`
	ConfigOptions json.RawMessage `json:"configOptions,omitempty"`
	Raw           json.RawMessage `json:"-"`
}

// ContentBlock is kept raw so metadata and valid future content survive updates.
// Outgoing Prompt currently accepts text and resource_link, the v1 baseline.
type ContentBlock = json.RawMessage

func Text(text string) ContentBlock {
	b, _ := json.Marshal(map[string]string{"type": "text", "text": text})
	return b
}

type StopReason string

const (
	EndTurn         StopReason = "end_turn"
	MaxTokens       StopReason = "max_tokens"
	MaxTurnRequests StopReason = "max_turn_requests"
	Refusal         StopReason = "refusal"
	Cancelled       StopReason = "cancelled"
)

func (s StopReason) Known() bool {
	switch s {
	case EndTurn, MaxTokens, MaxTurnRequests, Refusal, Cancelled:
		return true
	}
	return false
}

// Completed is intentionally narrower than Known: refusal/limits are not success.
func (s StopReason) Completed() bool { return s == EndTurn }

type PromptResult struct {
	StopReason StopReason      `json:"stopReason"`
	Usage      json.RawMessage `json:"usage,omitempty"` // Unstable extension; may be absent or malformed.
	Raw        json.RawMessage `json:"-"`
}

type SessionUpdate struct {
	SessionID  SessionID       `json:"sessionId"`
	Kind       string          `json:"-"`
	Update     json.RawMessage `json:"update"`
	Content    json.RawMessage `json:"-"`
	ToolCallID string          `json:"-"`
	Raw        json.RawMessage `json:"-"`
}

type PermissionOption struct {
	OptionID string `json:"optionId"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
}

func (p *PermissionOption) UnmarshalJSON(data []byte) error {
	type plain PermissionOption
	exact, err := projectObject(data, []string{"optionId", "name", "kind", "_meta"}, "optionId", "name", "kind")
	if err != nil {
		return err
	}
	return json.Unmarshal(exact, (*plain)(p))
}

type PermissionRequest struct {
	SessionID SessionID          `json:"sessionId"`
	ToolCall  json.RawMessage    `json:"toolCall"`
	Options   []PermissionOption `json:"options"`
	Raw       json.RawMessage    `json:"-"`
}
type PermissionOutcome struct {
	Outcome  string `json:"outcome"`
	OptionID string `json:"optionId,omitempty"`
}

// PermissionHandler must obtain an explicit decision and honor cancellation.
// The foundation never chooses an approval option on the caller's behalf.
type PermissionHandler func(context.Context, PermissionRequest) (PermissionOutcome, error)
