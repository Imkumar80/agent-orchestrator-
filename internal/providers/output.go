package providers

import (
	"encoding/json"
	"strings"
)

// MaxOutputEventBytes keeps one event below the CLI's event stream limit.
const MaxOutputEventBytes = 1 << 20

// BoundOutput replaces an oversized output payload with a marker that says how
// much was left out, so one large message does not end an otherwise good run.
func BoundOutput(stream, kind string, payload []byte) []byte {
	if len(payload) <= MaxOutputEventBytes {
		return payload
	}
	marker, _ := json.Marshal(map[string]any{
		"stream": stream, "kind": kind, "truncated": true, "original_bytes": len(payload),
		"preview": strings.ToValidUTF8(string(payload[:4096]), ""),
	})
	return marker
}
