package acp

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
)

func TestUsageEstimate(t *testing.T) {
	const text, call, result = "agent_message_chunk", "tool_call", "tool_call_update"
	for name, c := range map[string]struct {
		updates     []any // A number is a usage_update.
		total, next int64
	}{
		"nothing":               {updates: []any{text, call}},
		"a request has started": {updates: []any{55668}, total: 55668},
		// The order and sizes were rebuilt from the saved transcript of a real review
		// with claude-agent-acp 0.119.2, which reported 167600. They were not recorded.
		"start and end": {updates: []any{55668, text, call, result, call, result, 63353, result, 87658, text, call, 104247, 104247}, total: 167600, next: 104247},
		// Recorded from claude-agent-acp 0.119.2 and codex-acp 2.18.0. They reported
		// 114988 and 69660.
		"recorded from Claude": {updates: []any{30815, call, result, call, result, call, result, 31166, result, 41101, text, text, call, call, result, 41661, result, 41957, text, 42161, 42161}, total: 114988, next: 42161},
		"recorded from Codex":  {updates: []any{text, text, 16516, call, result, 17378, call, result, 17829, text, 17937}, total: 69660, next: 17937},
		"only the end":         {updates: []any{text, call, 100, result, text, 150, result, text, 200}, total: 450, next: 200},
		// Claude: 100 to 120, 150 to 170 and 200 to 220. It repeats a size for example with a limit notice.
		"repeated within a request": {updates: []any{100, text, 100, text, 120, result, 150, call, 170, result, 200, text, 220, 220}, total: 510, next: 220},
		"repeated in every request": {updates: []any{100, 100, text, 100, 120, 120, result, 150, call, 150, 170, 170, 200, text, 200, text, 220}, total: 510, next: 220},
		"repeated between requests": {updates: []any{100, text, 120, 120, result, 120, 150, call, 170, result, 200, text, 220}, total: 510, next: 220},
		"output of a subagent":      {updates: []any{100, call, 120, call, result, 150, text, 170, result, 200, text, 220}, total: 610, next: 220},
		// Codex: 120, 170 and 220, the first of them before anything visible.
		"size before the output":            {updates: []any{120, call, result, 170, call, result, 220, text}, total: 510, next: 220},
		"size before the output, repeated":  {updates: []any{120, 120, call, result, 170, 170, call, result, 220, text}, total: 510, next: 220},
		"other requests of the same size":   {updates: []any{text, 120, result, text, 120, result, text, 120}, total: 360, next: 120},
		"size before the output, one twice": {updates: []any{120, call, result, 120, call, result, 170, call, result, 220, text}, total: 630, next: 220},
		// It cannot be told from a repetition, so this is too low.
		"size before the output, all equal": {updates: []any{120, call, result, 120, call}, total: 120},
		// Not known to be a repetition, so it counts.
		"only the end, repeated later":  {updates: []any{call, 120, result, call, 120, 170}, total: 410},
		"size first, then only the end": {updates: []any{10, text, 100, result, text, 150, result, text, 200}, total: 460, next: 200},
		"nothing visible in between":    {updates: []any{100, 120, 200}, total: 420},
		"compacted":                     {updates: []any{900, text, 950, 100, text, 130}, total: 1080, next: 130},
		"unusable":                      {updates: []any{0, -5, int64(1) << 50}},
	} {
		t.Run(name, func(t *testing.T) {
			var u usageEstimate
			for _, update := range c.updates {
				if kind, ok := update.(string); ok {
					u.observe(kind, nil)
					continue
				}
				u.observe("usage_update", json.RawMessage(fmt.Sprintf(`{"used":%d,"size":200000}`, update)))
			}
			got, seen := u.usage()
			if got.Total() != c.total || got.NextRequestTokens != c.next || !got.Estimated || seen != (c.total > 0) {
				t.Errorf("estimate = %+v, %t; want %d and next %d", got, seen, c.total, c.next)
			}
		})
	}
}

func TestEstimateIsReplacedByReportedUsage(t *testing.T) {
	for _, reported := range []bool{false, true} {
		p, _, request := fixture(t, "usage-updates", func(c *Config) {
			healthy(c)
			if reported {
				c.Environment["ORCH_ACP_USAGE"] = `{"totalTokens":900,"outputTokens":100}`
			}
		})
		ref, err := p.Start(bounded(t), request)
		if err != nil {
			t.Fatal(err)
		}
		for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			usage, _ := p.Usage(ref)
			if usage.Total() == 700 {
				if !usage.Estimated || usage.NextRequestTokens != 400 {
					t.Errorf("while running: %+v", usage)
				}
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("no estimate: %+v", usage)
			}
		}
		if err := p.Interrupt(bounded(t), ref); err != nil {
			t.Fatal(err)
		}
		want := domain.TokenUsage{InputTokens: 700, Estimated: true}
		if reported {
			want = domain.TokenUsage{InputTokens: 800, OutputTokens: 100}
		}
		if usage, ok := p.Usage(ref); !ok || usage != want {
			t.Errorf("at the end: %+v, want %+v", usage, want)
		}
	}
}
