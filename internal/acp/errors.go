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
)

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
