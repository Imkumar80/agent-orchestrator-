package api

import (
	"context"
	"github.com/Imkumar80/agent-orchestrator-/internal/config"
	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
	"github.com/Imkumar80/agent-orchestrator-/internal/providers/readiness"
	"github.com/Imkumar80/agent-orchestrator-/internal/workspace"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOperationalEndpointsKeepModelConsentAndWorkspaceBoundaries(t *testing.T) {
	_, coordinator, sessions, publisher := newTestHandler(t)
	service := &readiness.Service{Config: config.Config{Workspace: t.TempDir()}}
	h := newHandler(1<<20, Dependencies{Coordinator: mustCoordinator(t, coordinator), Sessions: sessions, Events: publisher, ExecutionContext: context.Background(), Diagnostics: service, InspectWorkspace: func(path string) (workspace.Result, error) { return workspace.Inspect(service.Config.Workspace, path) }}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	routes := h.routes()
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/api/v1/diagnostics/model-test", strings.NewReader(`{"provider":"codex","workspace":"/tmp","confirm_cost":false}`))
	request.Header.Set("Content-Type", "application/json")
	routes.ServeHTTP(response, request)
	if response.Code != 400 || !strings.Contains(response.Body.String(), "cost_confirmation_required") {
		t.Fatal(response.Code, response.Body.String())
	}
	coordinator.mu.Lock()
	if coordinator.task.ID != "" {
		t.Fatal("model task submitted without consent")
	}
	coordinator.mu.Unlock()
	sessions.values["unrelated"] = validSession("unrelated", domain.SessionCompleted)
	if h.recordModel(context.Background(), "unrelated") {
		t.Fatal("unrelated completed task accepted as explicit readiness evidence")
	}
	response = httptest.NewRecorder()
	routes.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/workspace?path=../outside", nil))
	if response.Code != 400 {
		t.Fatal("outside inspection", response.Code)
	}
	response = httptest.NewRecorder()
	routes.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/diagnostics", nil))
	if response.Code != 200 || !strings.Contains(response.Body.String(), `"ready":false`) {
		t.Fatal("health implied full readiness", response.Body.String())
	}
}
