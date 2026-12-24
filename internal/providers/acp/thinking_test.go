package acp

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
)

func TestThinkingLevelSelection(t *testing.T) {
	for _, test := range []struct{ name, fake, model, level, ran, reason string }{
		{"omitted keeps the agent's default", "thinking", "", "", "gemini-helium, high, default", ""},
		{"low", "thinking", "gemini-4-hydrogen", "low", "gemini-4-hydrogen, low, default", ""},
		{"medium", "thinking", "", "medium", "gemini-helium, medium, default", ""},
		{"already selected", "thinking", "", "high", "gemini-helium, high, default", ""},
		{"a level only this agent has", "thinking", "", "xhigh", "gemini-helium, xhigh, default", ""},
		{"levels that depend on the model", "thinking-late", "gemini-4-hydrogen", "low", "gemini-4-hydrogen, low, default", ""},
		{"model without levels", "thinking-late", "", "low", "", "does not offer the requested thinking level"},
		{"not offered", "thinking", "", "ultra", "", "does not offer the requested thinking level"},
		{"agent ignores the change", "thinking-ignored", "", "low", "", "does not offer the requested thinking level"},
		{"agent has no selector", "models", "", "low", "", "does not offer the requested thinking level"},
		{"agent has no options", "", "", "low", "", "does not offer the requested thinking level"},
	} {
		t.Run(test.name, func(t *testing.T) {
			p, out, request := fixture(t, test.fake, func(c *Config) { healthy(c); c.Model, c.ThinkingLevel = test.model, test.level })
			ref, err := p.Start(bounded(t), request)
			if test.reason != "" {
				if err == nil {
					t.Fatal("started")
				}
				assertReason(t, err, test.reason)
				if info, err := p.Inspect(ref); err != nil || !info.Cleanup.Confirmed {
					t.Errorf("process not cleaned up: %+v, %v", info, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := p.Wait(bounded(t), ref); err != nil {
				t.Fatal(err)
			}
			if events, _ := json.Marshal(out.snapshot()); !strings.Contains(string(events), "ran on "+test.ran+`"`) {
				t.Errorf("turn did not run on %q", test.ran)
			}
		})
	}
}

// Antigravity reported usage in this form for a turn cancelled during its reply.
func TestCancelledTurnKeepsReportedUsage(t *testing.T) {
	p, out, request := fixture(t, "wait", func(c *Config) {
		healthy(c)
		c.Environment["ORCH_ACP_USAGE"] = `{"inputTokens":12673,"outputTokens":879,"cachedReadTokens":0,"cachedWriteTokens":0,"thoughtTokens":804,"totalTokens":13552}`
	})
	stream, err := out.Subscribe(bounded(t), request.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	ref, err := p.Start(bounded(t), request)
	if err != nil {
		t.Fatal(err)
	}
	waitUpdate(t, stream)
	if err := p.Interrupt(bounded(t), ref); err != nil {
		t.Fatal(err)
	}
	if usage, ok := p.Usage(ref); !ok || usage != (domain.TokenUsage{InputTokens: 12673, OutputTokens: 879, ReasoningOutputTokens: 804}) {
		t.Errorf("usage: %+v, %t", usage, ok)
	}
	if info, err := p.Inspect(ref); err != nil || !info.Cleanup.Confirmed {
		t.Errorf("process not cleaned up: %+v, %v", info, err)
	}
	if err := p.Wait(bounded(t), ref); err == nil || errors.Is(err, ErrExecutionFailed) {
		t.Errorf("not an interruption: %v", err)
	}
}
