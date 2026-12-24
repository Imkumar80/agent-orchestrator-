package tui

import (
	"context"
	"github.com/Imkumar80/agent-orchestrator-/internal/cli/client"
	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
	"github.com/Imkumar80/agent-orchestrator-/internal/providers/readiness"
	"github.com/Imkumar80/agent-orchestrator-/internal/workspace"
	"github.com/charmbracelet/x/ansi"
	"strings"
	"testing"
)

func TestDashboardCountsVerifiedReadinessRatherThanRegistration(t *testing.T) {
	m := NewModel(nil, "server", "test")
	m.width = 100
	m.loading = false
	m.state = connectionConnected
	m.providers = []client.Provider{{Name: domain.ProviderCodex, Available: true, Readiness: &readiness.Provider{CanSubmit: true, Ready: false}}}
	for _, ready := range []bool{false, true} {
		m.providers[0].Readiness.Ready = ready
		lines := strings.Split(ansi.Strip(m.renderDashboard(96)), "\n")
		found := false
		for i, line := range lines {
			if strings.Contains(line, "PROVIDERS READY") && i+1 < len(lines) {
				values := strings.Split(lines[i+1], "│")
				want := "0"
				if ready {
					want = "1"
				}
				if len(values) < 7 || strings.TrimSpace(values[5]) != want {
					t.Fatalf("wrong readiness counter: %q", lines[i+1])
				}
				found = true
				break
			}
		}
		if !found {
			t.Fatal("ready counter missing")
		}
	}
}

func TestTaskReadinessDoesNotConfuseRegistrationWithAuthentication(t *testing.T) {
	f := newTaskForm()
	f.applyProviders([]client.Provider{{Name: domain.ProviderClaude, Available: true}}, nil)
	if f.availableProvider(0) {
		t.Fatal("registered provider without evidence became selectable")
	}
	f.applyProviders([]client.Provider{{Name: domain.ProviderClaude, Available: true, Readiness: &readiness.Provider{Authentication: readiness.Fact{State: "authentication_required"}}}}, nil)
	if f.availableProvider(0) {
		t.Fatal("unauthenticated provider became selectable")
	}
	f.applyProviders([]client.Provider{{Name: domain.ProviderCodex, Available: true, Readiness: &readiness.Provider{CanSubmit: true, Model: readiness.Fact{State: "unverified"}}}}, nil)
	if !f.availableProvider(0) {
		t.Fatal("authenticated provider cannot accept an explicitly submitted task")
	}
}

func TestOperationalNewTaskShortcutAndKnownCancellationCapability(t *testing.T) {
	m := NewModel(&taskFormAPI{}, "server", "test")
	m.screen = ScreenProviders
	m, _ = m.updateOperationsKey("n")
	if m.screen != ScreenNewTask {
		t.Fatal("global new task shortcut ignored")
	}
	m.providers = []client.Provider{{Name: domain.ProviderCodex, Available: true, Capabilities: &domain.AgentCapabilities{Interruption: false}}}
	m.detail.session = domain.Session{Provider: domain.ProviderCodex, Status: domain.SessionRunning}
	_, cmd := m.beginCancelSession()
	if cmd != nil {
		t.Fatal("non-interruptible provider accepted cancellation")
	}
}

type operationalTestAPI struct {
	taskFormAPI
	probes int
}

func (a *operationalTestAPI) Diagnostics(_ context.Context, probe bool) (readiness.Report, error) {
	if probe {
		a.probes++
	}
	return readiness.Report{WorkspaceRoot: "controlled-workspace", Server: readiness.Fact{State: "healthy"}}, nil
}
func (a *operationalTestAPI) InspectWorkspace(context.Context, string) (workspace.Result, error) {
	return workspace.Result{Text: "EXACT_RESULT"}, nil
}
func TestOperationalScreensUseHTTPBoundaryAndRejectStaleReplies(t *testing.T) {
	a := &operationalTestAPI{}
	m := NewModel(a, "server", "test")
	m.screen = ScreenDoctor
	cmd := m.loadOperations(false)
	m = updateModel(t, m, cmd())
	if m.operations.report.Server.State != "healthy" || a.probes != 0 {
		t.Fatal("automatic probe or missing report")
	}
	m, cmd = m.updateOperationsKey("p")
	m = updateModel(t, m, cmd())
	if a.probes != 1 {
		t.Fatal("explicit probe not dispatched")
	}
	m.screen = ScreenWorkspace
	cmd = m.loadOperations(false)
	current := m.operations.active
	m = updateModel(t, m, operationsLoadedMsg{id: current - 1, result: workspace.Result{Text: "WRONG"}})
	if m.operations.result.Text == "WRONG" {
		t.Fatal("stale result accepted")
	}
	m = updateModel(t, m, cmd())
	if m.operations.result.Text != "EXACT_RESULT" {
		t.Fatal("workspace result missing")
	}
}
