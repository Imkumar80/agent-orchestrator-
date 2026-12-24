package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
	"net/http"
	"time"
)

func (h *Handler) diagnostics(w http.ResponseWriter, r *http.Request) {
	h.writeDiagnostics(w, r, false)
}
func (h *Handler) diagnosticsProbe(w http.ResponseWriter, r *http.Request) {
	h.writeDiagnostics(w, r, true)
}
func (h *Handler) writeDiagnostics(w http.ResponseWriter, r *http.Request, probe bool) {
	if h.operations.Diagnostics == nil {
		writeError(w, 503, "diagnostics_unavailable", "Upgrade or configure the daemon diagnostics service.")
		return
	}
	writeJSON(w, 200, h.operations.Diagnostics.Report(r.Context(), probe))
}
func (h *Handler) workspaceResult(w http.ResponseWriter, r *http.Request) {
	if h.operations.InspectWorkspace == nil {
		writeError(w, 503, "workspace_unavailable", "Configure a workspace with setup.")
		return
	}
	result, err := h.operations.InspectWorkspace(r.URL.Query().Get("path"))
	if err != nil {
		writeError(w, 400, "workspace_inspection_failed", err.Error())
		return
	}
	writeJSON(w, 200, result)
}

// A separate POST with explicit cost confirmation is the only model-readiness probe.
// Ordinary doctor/readiness requests never submit prompts.
func (h *Handler) modelTest(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Provider    domain.AgentProvider `json:"provider"`
		Workspace   string               `json:"workspace"`
		ConfirmCost bool                 `json:"confirm_cost"`
	}
	if err := h.decodeJSON(w, r, &input); err != nil {
		writeMappedError(w, err)
		return
	}
	if !input.ConfirmCost {
		writeError(w, 400, "cost_confirmation_required", "This real provider request may incur charges. Explicit confirmation is required.")
		return
	}
	if input.Provider.Validate() != nil || h.providerCatalog == nil || !h.providerCatalog.Has(input.Provider) || h.operations.Diagnostics == nil {
		writeError(w, 400, "provider_unavailable", "Select a configured provider.")
		return
	}
	// Serialize this optional, expensive operation and bound retained evidence.
	if !h.modelTestMu.TryLock() {
		writeError(w, 409, "model_test_busy", "Another model readiness test is starting; inspect its session before retrying.")
		return
	}
	defer h.modelTestMu.Unlock()
	if r.Context().Err() != nil {
		return
	}
	count := 0
	h.modelTests.Range(func(key, value any) bool {
		if at, ok := value.(time.Time); !ok || time.Since(at) > 20*time.Minute {
			h.modelTests.Delete(key)
		} else {
			count++
		}
		return true
	})
	if count >= 32 {
		writeError(w, 429, "readiness_limit", "Too many recent model probes; inspect existing readiness sessions or wait for evidence expiry.")
		return
	}
	var nonce [12]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		writeMappedError(w, err)
		return
	}
	task := domain.Task{ID: domain.TaskID("readiness_" + hex.EncodeToString(nonce[:])), Provider: input.Provider, Description: "Reply with exactly ORCHESTRATOR_READY. Do not use tools or inspect, create, edit or delete files.", WorkingDirectory: input.Workspace, CreatedAt: time.Now().UTC()}
	if err := h.confine(&task); err != nil {
		writeMappedError(w, err)
		return
	}
	session, err := h.coordinator.Execute(h.execContext, task)
	if err != nil {
		writeMappedError(w, err)
		return
	}
	h.modelTests.Store(session.ID, time.Now())
	// Return acceptance promptly. Client observes the canonical session via normal APIs.
	writeJSON(w, 202, taskResponse{Accepted: true, Session: session})
}

// A completed explicit readiness task can be marked after client observation;
// the daemon validates persisted facts rather than trusting a claimed outcome.
func (h *Handler) recordModel(ctx context.Context, id domain.SessionID) bool {
	if value, ok := h.modelTests.Load(id); !ok {
		return false
	} else if at, valid := value.(time.Time); !valid || time.Since(at) > 20*time.Minute {
		h.modelTests.Delete(id)
		return false
	}
	session, err := h.sessions.Get(ctx, id)
	if err != nil || !session.Status.Terminal() {
		return false
	}
	h.modelTests.Delete(id)
	if session.Status != domain.SessionCompleted {
		return false
	}
	h.operations.Diagnostics.ModelVerified(session.Provider)
	return true
}
func (h *Handler) modelTestResult(w http.ResponseWriter, r *http.Request) {
	id := domain.SessionID(r.PathValue("session_id"))
	verified := h.recordModel(r.Context(), id)
	writeJSON(w, 200, map[string]bool{"verified": verified})
}
