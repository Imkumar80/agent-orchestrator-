package tui

import (
	"strings"
	"testing"

	"github.com/Imkumar80/agent-orchestrator-/internal/cli/client"
	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
	"github.com/Imkumar80/agent-orchestrator-/internal/providers/readiness"
)

func TestDashboardOffersCustomAgents(t *testing.T) {
	form := newTaskForm()
	form.applyProviders([]client.Provider{
		{Name: domain.ProviderCodex},
		{Name: "my-agent", Available: true, Readiness: &readiness.Provider{DisplayName: "Mine", CanSubmit: true}},
	}, nil)
	if form.provider != 1 {
		t.Errorf("selected provider %d", form.provider)
	}
	if view := form.providerView(newTheme()); !strings.Contains(view, "my-agent (Mine)") {
		t.Errorf("view:\n%s", view)
	}
}
