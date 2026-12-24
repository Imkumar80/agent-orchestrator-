package tui

import "github.com/Imkumar80/agent-orchestrator-/internal/domain"

func (m Model) providerAllowsCancellation(name domain.AgentProvider) bool {
	for _, p := range m.providers {
		if p.Name == name && p.Capabilities != nil {
			return p.Capabilities.Interruption
		}
	}
	return true /* Older daemons delegate unknown capabilities to the manager's contract. */
}
