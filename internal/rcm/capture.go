package rcm

import (
	"context"
	"encoding/json"
	"strconv"
	"sync/atomic"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
	"github.com/Imkumar80/agent-orchestrator-/internal/ports"
)

// codexOutputEvent is the type the Codex adapter gives to each stdout line.
const codexOutputEvent domain.AgentEventType = "provider.output"

// CapturingPublisher passes every event on unchanged and, when RCM is enabled,
// also stores completed `command_execution` items of `codex exec --json` as
// bookmarks. This is capture only: Codex has already put the output in its own
// context, so nothing shrinks. It never fails or delays Publish.
type CapturingPublisher struct {
	ports.EventPublisher
	Manager *Manager
	// Skipped counts completed items that could not be stored.
	Skipped atomic.Int64
}

func (p *CapturingPublisher) Publish(ctx context.Context, event domain.AgentEvent) error {
	err := p.EventPublisher.Publish(ctx, event)
	if p.Manager.Enabled() && event.Type == codexOutputEvent {
		if o, ok := observationFromCodex(event); ok {
			if _, cerr := p.Manager.Capture(ctx, o); cerr != nil {
				p.Skipped.Add(1)
			}
		}
	}
	return err
}

// observationFromCodex reads the documented `item.completed` shape of
// `codex exec --json`. The shape was not confirmed against a live Codex run
// (none was made); unknown shapes are simply ignored.
func observationFromCodex(event domain.AgentEvent) (Observation, bool) {
	var payload struct {
		Stream string `json:"stream"`
		Data   struct {
			Type string `json:"type"`
			Item struct {
				ID       string `json:"id"`
				Type     string `json:"type"`
				Command  string `json:"command"`
				Output   string `json:"aggregated_output"`
				ExitCode *int   `json:"exit_code"`
			} `json:"item"`
		} `json:"data"`
	}
	if json.Unmarshal(event.Payload, &payload) != nil {
		return Observation{}, false
	}
	item := payload.Data.Item
	if payload.Stream != "stdout" || payload.Data.Type != "item.completed" || item.Type != "command_execution" || item.ID == "" || item.Output == "" {
		return Observation{}, false
	}
	prov := map[string]string{"source": "codex exec --json item.completed", "event_id": event.ID, "command": item.Command}
	if item.ExitCode != nil {
		prov["exit_code"] = strconv.Itoa(*item.ExitCode)
	}
	return Observation{SessionID: event.SessionID, ObservationID: item.ID, Tool: "command_execution", Content: item.Output, Provenance: prov}, true
}
