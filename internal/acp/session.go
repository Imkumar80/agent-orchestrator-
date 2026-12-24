package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
)

type PromptState string

const (
	PromptIdle    PromptState = "idle"
	PromptPending PromptState = "pending"
	// A caller timeout does not prove the remote turn stopped. Reconnection or
	// explicit adapter reconciliation is required before another prompt.
	PromptUnresolved PromptState = "unresolved"
)

type Session struct {
	client            *Client
	id                SessionID
	cwd               string
	initialization    InitializeResult
	result            SessionResult
	mu                sync.Mutex
	state             PromptState
	cancelRequested   bool
	nextPermission    uint64
	permissionCancels map[uint64]context.CancelFunc
}

type SessionInfo struct {
	ID             SessionID
	CWD            string
	Initialization InitializeResult
	State          PromptState
}

func (s *Session) Info() SessionInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	return SessionInfo{ID: s.id, CWD: s.cwd, Initialization: cloneInitialization(s.initialization), State: s.state}
}

type configOption struct {
	ID           string          `json:"id"`
	Category     string          `json:"category"`
	CurrentValue json.RawMessage `json:"currentValue"`
	Options      []configValue   `json:"options"`
}

// configValue is either a selectable value or a group holding more of them.
type configValue struct {
	Value   string        `json:"value"`
	Options []configValue `json:"options"`
}

func (o configOption) values() []string {
	var values []string
	for _, item := range o.Options {
		if item.Value != "" {
			values = append(values, item.Value)
		}
		for _, nested := range item.Options {
			values = append(values, nested.Value)
		}
	}
	return values
}

func (o configOption) offers(value string) bool { return slices.Contains(o.values(), value) }

func (o configOption) current() string {
	var value string
	_ = json.Unmarshal(o.CurrentValue, &value)
	return value
}

// findOption finds the selector for a category such as "model" or "mode". The
// category is optional in ACP, so an option with that ID is accepted when no
// category identifies one.
func findOption(raw json.RawMessage, category string) (configOption, bool) {
	var items []json.RawMessage
	_ = json.Unmarshal(raw, &items)
	var named *configOption
	for _, item := range items {
		var option configOption
		if json.Unmarshal(item, &option) != nil {
			continue // A future option type must not hide the selector.
		}
		if option.Category == category {
			return option, true
		}
		if option.ID == category && named == nil {
			named = &option
		}
	}
	if named == nil {
		return configOption{}, false
	}
	return *named, true
}

// SetModel selects an advertised model before the first prompt. It fails rather
// than letting the turn run on a different model than the caller asked for.
func (s *Session) SetModel(ctx context.Context, model string) error {
	option, ok := findOption(s.result.ConfigOptions, "model")
	if !ok {
		return fmt.Errorf("%w: agent offers no model selection", ErrModelUnavailable)
	}
	return s.setOption(ctx, option, "model", model, ErrModelUnavailable)
}

// SetMode selects an advertised session mode, which usually decides what the
// agent may do without asking. Like SetModel, it never falls back to another.
func (s *Session) SetMode(ctx context.Context, mode string) error {
	if option, ok := findOption(s.result.ConfigOptions, "mode"); ok {
		return s.setOption(ctx, option, "mode", mode, ErrModeUnavailable)
	}
	modes, current := s.Offers("mode")
	if !slices.Contains(modes, mode) {
		return fmt.Errorf("%w: %q", ErrModeUnavailable, mode)
	}
	if current == mode {
		return nil
	}
	return s.client.transport.Call(ctx, "session/set_mode", map[string]string{"sessionId": string(s.id), "modeId": mode}, nil)
}

// SetThinkingLevel selects an advertised level. Select the model first, because
// it decides which levels exist. Like SetModel, it never falls back to another.
func (s *Session) SetThinkingLevel(ctx context.Context, level string) error {
	option, ok := findOption(s.result.ConfigOptions, "thought_level")
	if !ok {
		return fmt.Errorf("%w: agent offers no thinking levels", ErrThinkingLevelUnavailable)
	}
	return s.setOption(ctx, option, "thought_level", level, ErrThinkingLevelUnavailable)
}

// Offers returns what the agent last advertised for "model", "mode" or
// "thought_level", and the current value. Nothing means it advertised none.
func (s *Session) Offers(category string) (values []string, current string) {
	if option, ok := findOption(s.result.ConfigOptions, category); ok {
		return option.values(), option.current()
	}
	if category != "mode" {
		return nil, ""
	}
	// Agents without configuration options use the older session modes.
	var modes struct {
		Current   string `json:"currentModeId"`
		Available []struct {
			ID string `json:"id"`
		} `json:"availableModes"`
	}
	_ = json.Unmarshal(s.result.Modes, &modes)
	for _, item := range modes.Available {
		values = append(values, item.ID)
	}
	return values, modes.Current
}

func (s *Session) setOption(ctx context.Context, option configOption, category, value string, unavailable error) error {
	if !option.offers(value) {
		return fmt.Errorf("%w: %q", unavailable, value)
	}
	if option.current() == value {
		return nil
	}
	var raw json.RawMessage
	if err := s.client.transport.Call(ctx, "session/set_config_option", map[string]string{"sessionId": string(s.id), "configId": option.ID, "value": value}, &raw); err != nil {
		return err
	}
	var response struct {
		ConfigOptions json.RawMessage `json:"configOptions"`
	}
	if err := json.Unmarshal(raw, &response); err != nil {
		return fmt.Errorf("%w: invalid configuration response", ErrProtocol)
	}
	if updated, ok := findOption(response.ConfigOptions, category); !ok || updated.current() != value {
		return fmt.Errorf("%w: agent did not switch to %q", unavailable, value)
	}
	s.result.ConfigOptions = response.ConfigOptions
	return nil
}

func (s *Session) Cancel(ctx context.Context) error { return s.client.Cancel(ctx, s.id) }

func (s *Session) Prompt(ctx context.Context, prompt []ContentBlock) (PromptResult, error) {
	if ctx == nil {
		return PromptResult{}, errors.New("nil context")
	}
	if err := ctx.Err(); err != nil {
		return PromptResult{}, err
	}
	if len(prompt) == 0 {
		return PromptResult{}, errors.New("ACP prompt content is required")
	}
	for _, block := range prompt {
		var fields map[string]json.RawMessage
		if json.Unmarshal(block, &fields) != nil || fields == nil {
			return PromptResult{}, ErrProtocol
		}
		var kind string
		if json.Unmarshal(fields["type"], &kind) != nil {
			return PromptResult{}, ErrProtocol
		}
		switch kind {
		case "text":
			var text string
			if fields["text"] == nil || string(fields["text"]) == "null" || json.Unmarshal(fields["text"], &text) != nil {
				return PromptResult{}, ErrProtocol
			}
		case "resource_link":
			for _, key := range []string{"uri", "name"} {
				var v string
				if json.Unmarshal(fields[key], &v) != nil || v == "" {
					return PromptResult{}, ErrProtocol
				}
			}
		default:
			return PromptResult{}, fmt.Errorf("%w: outgoing content %q", ErrUnsupported, kind)
		}
	}
	s.mu.Lock()
	if s.state != PromptIdle {
		s.mu.Unlock()
		return PromptResult{}, ErrPromptActive
	}
	s.state = PromptPending
	s.cancelRequested = false
	s.mu.Unlock()
	var raw json.RawMessage
	err := s.client.transport.Call(ctx, "session/prompt", struct {
		SessionID SessionID      `json:"sessionId"`
		Prompt    []ContentBlock `json:"prompt"`
	}{s.id, prompt}, &raw)
	var rpcErr *RPCError
	receivedResponse := err == nil || errors.As(err, &rpcErr)
	result := PromptResult{Raw: raw}
	if err == nil {
		exact, decodeErr := projectObject(raw, []string{"stopReason", "usage", "_meta"}, "stopReason")
		if decodeErr != nil || json.Unmarshal(exact, &result) != nil || result.StopReason == "" {
			err = fmt.Errorf("%w: missing prompt stopReason", ErrProtocol)
		}
		result.Raw = raw
	}
	var deliveryErr error
	if receivedResponse {
		deliveryErr = s.client.transport.flushNotifications(ctx)
		err = errors.Join(err, deliveryErr)
	}
	s.mu.Lock()
	// RPC errors conclude this request; transport/context failures can leave an
	// unknown remote turn. Do not allow a second foreground prompt in that case.
	if deliveryErr == nil && (err == nil || rpcErr != nil) {
		s.state = PromptIdle
	} else {
		s.state = PromptUnresolved
	}
	s.mu.Unlock()
	return result, err
}
