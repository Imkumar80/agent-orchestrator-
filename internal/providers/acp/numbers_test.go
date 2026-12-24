package acp

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
)

func TestOpaqueNumbersSurviveProviderEventRoundTrip(t *testing.T) {
	for _, test := range []struct {
		name, raw string
	}{
		{"large-integers", `{"first":9007199254740993,"second":9007199254740995,"negative":-9007199254740993,"int64Max":9223372036854775807,"uint64Max":18446744073709551615,"beyondUint64":1234567890123456789012345678901234567890}`},
		{"decimal-and-exponent", `{"normal":12.5,"precise":0.123456789012345678901234567890,"positiveExponent":1.2300e+42,"negativeExponent":-9.876543210987654321E-123,"negativeZero":-0}`},
		{"beyond-float-range", `{"largeExponent":1e10000,"smallExponent":-1e-10000}`},
		{"nested-and-primitives", `{"object":{"values":[9007199254740993,{"inner":[-9007199254740995,1.2300e+42,0.123456789012345678901234567890]},null,true,false,"9007199254740993"]},"null":null,"boolean":true,"string":"unchanged"}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			p, output, request := fixture(t, "opaque-numbers", func(c *Config) {
				c.Environment["ORCH_ACP_OPAQUE_JSON"] = test.raw
			})
			ref, err := p.Start(bounded(t), request)
			if err != nil {
				t.Fatal(err)
			}
			if err := p.Wait(bounded(t), ref); err != nil {
				t.Fatalf("valid opaque numbers rejected: %v", err)
			}
			info, err := p.Inspect(ref)
			if err != nil || info.ProtocolVersion != 1 || !info.AgentCapabilities.LoadSession {
				t.Fatalf("typed initialization fields changed: %+v err=%v", info, err)
			}
			updates, terminals := 0, 0
			for _, event := range output.snapshot() {
				if event.SessionID != ref.SessionID {
					t.Fatal("canonical session identity changed")
				}
				if event.Terminal {
					terminals++
					if event.Type != "process.completed" || updates != 2 {
						t.Fatal("terminal outcome overtook numeric updates")
					}
					continue
				}
				// Exercise serialization of the whole provider-neutral event, not
				// just a local decoder. RawMessage keeps numeric JSON as numbers.
				wire, err := json.Marshal(event)
				if err != nil {
					t.Fatal(err)
				}
				var roundTrip domain.AgentEvent
				if err := json.Unmarshal(wire, &roundTrip); err != nil {
					t.Fatal(err)
				}
				for _, payload := range []json.RawMessage{event.Payload, roundTrip.Payload} {
					var envelope struct {
						Stream, Kind string
						Data         struct {
							SessionUpdate string `json:"sessionUpdate"`
							ToolCallID    string `json:"toolCallId"`
							Status        string
							Opaque        json.RawMessage
						}
					}
					if err := json.Unmarshal(payload, &envelope); err != nil {
						t.Fatal(err)
					}
					if envelope.Stream != "stdout" || envelope.Kind != envelope.Data.SessionUpdate {
						t.Fatalf("typed update metadata changed: %s", payload)
					}
					if envelope.Kind == "tool_call" && (envelope.Data.ToolCallID != "numeric-tool" || envelope.Data.Status != "in_progress") {
						t.Fatalf("known tool fields changed: %s", payload)
					}
					if !reflect.DeepEqual(exactJSON(t, test.raw), exactJSON(t, string(envelope.Data.Opaque))) {
						t.Errorf("opaque JSON changed\nwant: %s\ngot:  %s", test.raw, envelope.Data.Opaque)
					}
				}
				updates++
			}
			if updates != 2 || terminals != 1 {
				t.Fatalf("updates=%d terminal=%d; want 2 and 1", updates, terminals)
			}
		})
	}
}

// json.Number comparisons check exact numeric lexemes, not float equality.
// DeepEqual also distinguishes numbers from quoted strings and preserves all
// nested arrays, objects, nulls and booleans in the independent expectation.
func exactJSON(t *testing.T, raw string) any {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewBufferString(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		t.Fatal(err)
	}
	return value
}
