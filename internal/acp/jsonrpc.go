package acp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"unicode/utf8"
)

type envelope struct {
	barrier chan struct{}
	source  wireResult
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

func idKey(id json.RawMessage) (string, error) {
	id = bytes.TrimSpace(id)
	if bytes.Equal(id, []byte("null")) {
		return "null", nil
	}
	var s string
	if len(id) > 0 && id[0] == '"' {
		if err := json.Unmarshal(id, &s); err != nil {
			return "", err
		}
		return "s:" + s, nil
	}
	n, err := strconv.ParseInt(string(id), 10, 64)
	if err != nil {
		return "", fmt.Errorf("%w: request ID must be string, int64 or null", ErrProtocol)
	}
	return "n:" + strconv.FormatInt(n, 10), nil
}

func decodeEnvelope(data []byte) (envelope, error) {
	if !utf8.Valid(data) {
		return envelope{}, ErrProtocol
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil || fields == nil {
		return envelope{}, ErrProtocol
	}
	canonical, err := projectObject(data, []string{"jsonrpc", "id", "method", "params", "result", "error"}, "jsonrpc")
	var e envelope
	if err != nil {
		return envelope{}, err
	}
	if err := json.Unmarshal(canonical, &e); err != nil || e.JSONRPC != "2.0" {
		return envelope{}, ErrProtocol
	}
	_, hasID := fields["id"]
	_, hasMethod := fields["method"]
	_, hasResult := fields["result"]
	_, hasError := fields["error"]
	if hasID {
		if _, err := idKey(e.ID); err != nil {
			return envelope{}, err
		}
	}
	if hasMethod {
		if e.Method == "" || hasResult || hasError {
			return envelope{}, ErrProtocol
		}
		if e.Params != nil {
			p := bytes.TrimSpace(e.Params)
			if len(p) == 0 || (p[0] != '{' && p[0] != '[') {
				return envelope{}, ErrProtocol
			}
		}
	} else {
		if !hasID || hasResult == hasError || fields["params"] != nil {
			return envelope{}, ErrProtocol
		}
		if hasError {
			var er map[string]json.RawMessage
			if json.Unmarshal(fields["error"], &er) != nil || er["code"] == nil || bytes.Equal(bytes.TrimSpace(er["code"]), []byte("null")) || er["message"] == nil || bytes.Equal(bytes.TrimSpace(er["message"]), []byte("null")) || e.Error == nil {
				return envelope{}, ErrProtocol
			}
			exact, err := projectObject(fields["error"], []string{"code", "message", "data"}, "code", "message")
			if err != nil {
				return envelope{}, err
			}
			if err := json.Unmarshal(exact, e.Error); err != nil {
				return envelope{}, ErrProtocol
			}
			if !validErrorCode(e.Error.Code) {
				return envelope{}, ErrProtocol
			}
		}
	}
	return e, nil
}

func validErrorCode(code int) bool { return code >= -2147483648 && code <= 2147483647 }

// Go's struct decoder is case-insensitive, whereas ACP member names are not.
// Project known members by exact spelling before typed decoding. The original
// raw message is retained separately, so extensions are not destroyed.
func projectObject(raw []byte, keys []string, required ...string) ([]byte, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return nil, ErrProtocol
	}
	for _, key := range required {
		value, ok := fields[key]
		if !ok || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return nil, fmt.Errorf("%w: missing %s", ErrProtocol, key)
		}
	}
	filtered := make(map[string]json.RawMessage, len(keys))
	for _, key := range keys {
		if value, ok := fields[key]; ok {
			filtered[key] = value
		}
	}
	return json.Marshal(filtered)
}
