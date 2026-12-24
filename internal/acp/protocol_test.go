package acp

import (
	"encoding/json"
	"testing"
)

func TestProtocolSchemaFieldsAndReasons(t *testing.T) {
	if ProtocolVersion != 1 || SchemaCommit != "ecd176573e2fe06ec67c4a7b223f71e11825df52" {
		t.Fatal("unexpected protocol pin")
	}
	for _, reason := range []StopReason{EndTurn, MaxTokens, MaxTurnRequests, Refusal, Cancelled} {
		if !reason.Known() {
			t.Fatal(reason)
		}
		if reason.Completed() != (reason == EndTurn) {
			t.Fatal(reason)
		}
	}
	var fields map[string]any
	if err := json.Unmarshal(Text("literal ; $(text)"), &fields); err != nil || fields["type"] != "text" || fields["text"] != "literal ; $(text)" {
		t.Fatal(fields, err)
	}
	for _, id := range []string{`null`, `"agent-id"`, `0`, `-2`, `9223372036854775807`} {
		if _, err := idKey(json.RawMessage(id)); err != nil {
			t.Fatal(id, err)
		}
	}
	for _, id := range []string{`true`, `1.5`, `9223372036854775808`, `{}`} {
		if _, err := idKey(json.RawMessage(id)); err == nil {
			t.Fatal("accepted invalid ID", id)
		}
	}
}
