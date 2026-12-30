package acp

import (
	"context"
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

// runTerminalOutput returns the published data of every tool call update, and all
// events as one text. The output of the file read contains text count times.
func runTerminalOutput(t *testing.T, text string, count int) ([]map[string]any, string) {
	t.Helper()
	p, out, request := fixture(t, "terminal-output", func(c *Config) {
		healthy(c)
		// Megabytes are slow with the race detector, and speed is not tested here.
		c.EventTimeout, c.DrainTimeout, c.ShutdownTimeout = 10*time.Second, 10*time.Second, 10*time.Second
		c.Environment["ORCH_ACP_SIZE"] = strconv.Itoa(count)
		c.Environment["ORCH_ACP_TEXT"] = text
	})
	ref, err := p.Start(bounded(t), request)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := p.Wait(ctx, ref); err != nil {
		t.Fatal(err)
	}
	var updates []map[string]any
	all := ""
	for _, event := range out.snapshot() {
		if len(event.Payload) > 1<<20 {
			t.Fatalf("an event of %d bytes was published", len(event.Payload))
		}
		all += string(event.Payload) + "\n"
		var payload struct {
			Kind string
			Data map[string]any
		}
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatal(err)
		}
		if payload.Kind == "tool_call_update" {
			updates = append(updates, payload.Data)
		}
	}
	return updates, all
}

func TestCodexTerminalOutputIsPublished(t *testing.T) {
	updates, all := runTerminalOutput(t, "", 0)
	if strings.Contains(all, "SECRET") {
		t.Errorf("private metadata was published:\n%s", all)
	}
	want := []any{
		map[string]any{"terminal_output_delta": map[string]any{"data": "ok line 1\n", "terminal_id": "cmd"}},
		map[string]any{"terminal_exit": map[string]any{"exit_code": 3.0, "terminal_id": "cmd"}},
		map[string]any{"terminal_output_delta": map[string]any{"data": "STARTEND", "terminal_id": "read"}},
		nil, nil, nil, // The malformed and misplaced ones.
	}
	if len(updates) < len(want) {
		t.Fatalf("%d tool call updates, want at least %d", len(updates), len(want))
	}
	for i := range want {
		if got := updates[i]["_meta"]; !reflect.DeepEqual(got, want[i]) {
			t.Errorf("update %d: _meta = %v, want %v", i, got, want[i])
		}
	}
}

func TestLargeCodexTerminalOutputIsShortened(t *testing.T) {
	for name, test := range map[string]struct {
		text  string
		count int
	}{
		"plain":              {"a", 1200000},
		"control characters": {"\x01", 1200000},  // Each takes six bytes in JSON.
		"multi-byte":         {"\u20ac", 400000}, // Both cuts fall inside a character.
	} {
		t.Run(name, func(t *testing.T) {
			updates, all := runTerminalOutput(t, test.text, test.count)
			if strings.Contains(all, "SECRET") {
				t.Error("private metadata was published")
			}
			if len(updates) < 3 || updates[2]["toolCallId"] != "read" || updates[2]["status"] != "completed" {
				t.Fatal("the update lost its tool ID or status")
			}
			meta, _ := updates[2]["_meta"].(map[string]any)
			delta, _ := meta["terminal_output_delta"].(map[string]any)
			data, _ := delta["data"].(string)
			if delta["truncated"] != true || len(data) > maxTerminalBytes+100 {
				t.Errorf("truncated = %v with %d bytes", delta["truncated"], len(data))
			}
			if !strings.HasPrefix(data, "START"+test.text) || !strings.HasSuffix(data, test.text+"END") || !strings.Contains(data, "bytes left out") {
				t.Error("the start, the end or the marker between them is missing")
			}
			if strings.ContainsRune(data, '\uFFFD') {
				t.Error("a character was cut in half")
			}
		})
	}
}

func TestKeysInTerminalOutputAreHiddenBeforeItIsShortened(t *testing.T) {
	// So many keys that both cuts would fall inside one.
	updates, all := runTerminalOutput(t, "\x1b[31msk-SHORTa\x1b[0mBCDEFGHIJKLMNOP\n", 40000)
	if len(updates) < 3 || updates[2]["toolCallId"] != "read" || !strings.Contains(all, "bytes left out") {
		t.Fatal("the output was not shortened")
	}
	for _, leak := range []string{"SHORT", "BCDEF", "MNOP"} {
		if strings.Contains(all, leak) {
			t.Errorf("the events contain %q", leak)
		}
	}
}
