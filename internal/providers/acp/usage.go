package acp

import (
	"encoding/json"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
)

// usageEstimate adds up the tokens of a running turn from usage_update
// notifications. Each one tells the size of the current model request, not of the
// turn, and nothing in it names the request. Claude's adapter sends one when a
// request starts and one when it ends, Codex's only the second, and both can
// repeat one. So the order decides:
//
//   - The same size again is a repetition, unless the agent only reports ends and
//     has produced something since. Then it is a new request of the same size.
//   - Two sizes with output between them are first taken for whatever the agent did
//     before. What follows settles it: another size means that they were the start
//     and end of one request, output means that they were two requests.
//
// It stays an estimate. Subagents, compaction and requests without visible output
// can make it too high or too low, and equal sizes after a first one that came
// before any output are taken for repetitions until another size follows.
type usageEstimate struct {
	total, last int64
	paired      bool  // The agent also reports when a request starts.
	open        bool  // The last size was that of a request that started.
	output      bool  // The agent produced something since the last size.
	start       int64 // The size before the last one, while it is not settled whether they were one request.
	skipped     int64 // Repetitions after output, while the same is not settled.
}

func (u *usageEstimate) observe(kind string, update json.RawMessage) {
	switch kind {
	case "agent_message_chunk", "agent_thought_chunk", "tool_call":
		if u.last > 0 && !u.open {
			if u.paired { // Counted as one request, but they were two.
				u.total += u.start + u.skipped
			}
			u.paired, u.start, u.skipped = false, 0, 0
		}
		u.output = true
		return
	case "usage_update":
	default:
		return
	}
	var value struct{ Used int64 }
	if json.Unmarshal(update, &value) != nil || value.Used <= 0 || value.Used > 1<<40 {
		return
	}
	if value.Used == u.last && (u.paired || !u.output) {
		if u.output {
			u.skipped += value.Used
		}
		return
	}
	switch {
	case !u.output: // Nothing was produced yet, so a request has only started.
		if !u.paired { // Counted as two requests, but they were one.
			u.total -= u.start
		}
		u.paired, u.open, u.start, u.skipped = true, true, 0, 0
		u.total += value.Used
	case u.open && value.Used > u.last:
		u.open, u.start = false, u.last
		u.total += value.Used - u.last
	default:
		u.start, u.skipped = 0, 0
		if !u.open && value.Used > u.last {
			u.start = u.last
		}
		u.total += value.Used
	}
	u.last, u.output = value.Used, false
}

// usage returns the estimate. Only its total means something.
func (u *usageEstimate) usage() (domain.TokenUsage, bool) {
	result := domain.TokenUsage{InputTokens: u.total, Estimated: true}
	if !u.open {
		result.NextRequestTokens = u.last // The conversation is sent again.
	}
	return result, u.last > 0
}
