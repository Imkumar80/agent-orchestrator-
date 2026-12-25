package acp

import (
	"encoding/json"
	"errors"
	"fmt"
)

var (
	ErrClosed          = errors.New("ACP connection closed")
	ErrProtocol        = errors.New("invalid ACP JSON-RPC message")
	ErrFrameTooLarge   = errors.New("ACP frame exceeds configured limit")
	ErrBackpressure    = errors.New("ACP bounded queue exhausted")
	ErrUnknownResponse = errors.New("ACP response has no pending request")
	ErrUnsupported     = errors.New("ACP operation unsupported")
	ErrNotInitialized  = errors.New("ACP client is not initialized")
	ErrVersionMismatch = errors.New("agent did not negotiate ACP version 1")
	ErrSessionUnknown  = errors.New("unknown ACP session")
	ErrPromptActive    = errors.New("ACP session has an active or unresolved prompt")

	// ErrModelUnavailable means the agent did not offer or apply a requested model.
	ErrModelUnavailable = errors.New("ACP model is unavailable")
	// ErrModeUnavailable means the agent did not offer or apply a requested mode.
	ErrModeUnavailable = errors.New("ACP mode is unavailable")
	// ErrThinkingLevelUnavailable means the agent did not offer or apply a requested thinking level.
	ErrThinkingLevelUnavailable = errors.New("ACP thinking level is unavailable")
)

// DefaultMaxFrameBytes is the largest message accepted when none is configured.
const DefaultMaxFrameBytes = 8 << 20

// CallError names the protocol method whose request failed.
type CallError struct {
	Method string
	Err    error
}

func (e *CallError) Error() string { return "ACP " + e.Method + ": " + e.Err.Error() }
func (e *CallError) Unwrap() error { return e.Err }

// StrayOutputError reports a line on the protocol stream that is not JSON-RPC.
// Unlike a malformed message, it does not affect the connection.
type StrayOutputError struct {
	Bytes int
	Text  string // The start of the line; it may contain sensitive output.
}

func (e *StrayOutputError) Error() string {
	return fmt.Sprintf("agent wrote %d bytes that are not a protocol message", e.Bytes)
}

const (
	ParseError       = -32700
	InvalidRequest   = -32600
	MethodNotFound   = -32601
	InvalidParams    = -32602
	InternalError    = -32603
	RequestCancelled = -32800
)

// RPCError retains the peer's structured error, including opaque extension data.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *RPCError) Error() string { return fmt.Sprintf("ACP RPC error %d: %s", e.Code, e.Message) }
