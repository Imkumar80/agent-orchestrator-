package tui

import (
	tea "charm.land/bubbletea/v2"
	"context"
	"fmt"
	"github.com/Imkumar80/agent-orchestrator-/internal/providers/readiness"
	"github.com/Imkumar80/agent-orchestrator-/internal/workspace"
	"path/filepath"
	"strings"
	"time"
	"unicode"
)

type operationalAPI interface {
	Diagnostics(context.Context, bool) (readiness.Report, error)
	InspectWorkspace(context.Context, string) (workspace.Result, error)
}
type operationsState struct {
	report   readiness.Report
	result   workspace.Result
	err      error
	loading  bool
	active   uint64
	cancel   context.CancelFunc
	path     string
	selected int
	scroll   int
}
type operationsLoadedMsg struct {
	id     uint64
	report readiness.Report
	result workspace.Result
	err    error
}

func (m *Model) loadOperations(probe bool) tea.Cmd {
	if m.operations.cancel != nil {
		m.operations.cancel()
	}
	m.operations.active++
	id := m.operations.active
	m.operations.loading = true
	m.operations.err = nil
	m.operations.scroll = 0
	ctx, cancel := context.WithTimeout(m.ctx, 2*time.Minute)
	m.operations.cancel = cancel
	api := m.api
	screen := m.screen
	path := m.operations.path
	return func() tea.Msg {
		defer cancel()
		a, ok := api.(operationalAPI)
		if !ok {
			return operationsLoadedMsg{id: id, err: fmt.Errorf("server diagnostics client unavailable")}
		}
		report, err := a.Diagnostics(ctx, probe)
		if err != nil {
			return operationsLoadedMsg{id: id, err: err}
		}
		var result workspace.Result
		if screen == ScreenWorkspace {
			result, err = a.InspectWorkspace(ctx, path)
		}
		return operationsLoadedMsg{id: id, report: report, result: result, err: err}
	}
}
func (m Model) updateOperationsKey(key string) (Model, tea.Cmd) {
	switch key {
	case "n":
		return m.openNewTask()
	case "pgdown":
		m.operations.scroll += 10
	case "pgup":
		m.operations.scroll -= 10
		if m.operations.scroll < 0 {
			m.operations.scroll = 0
		}
	case "q", "ctrl+c":
		m.shutdownRequests()
		return m, tea.Quit
	case "esc":
		if m.operations.cancel != nil {
			m.operations.cancel()
		}
		m.screen = ScreenDashboard
		m.cursor = 0
	case "r":
		return m, m.loadOperations(false)
	case "p":
		if m.screen == ScreenDoctor || m.screen == ScreenProviders {
			return m, m.loadOperations(true)
		}
	case "backspace":
		if m.screen == ScreenWorkspace {
			m.operations.path = filepath.Dir(m.operations.path)
			if m.operations.path == "." {
				m.operations.path = ""
			}
			m.operations.selected = 0
			return m, m.loadOperations(false)
		}
	case "up", "k":
		if m.screen == ScreenWorkspace && m.operations.selected > 0 {
			m.operations.selected--
		} else if m.screen != ScreenWorkspace {
			m.cursor = (m.cursor + len(navigation) - 1) % len(navigation)
		}
	case "down", "j":
		if m.screen == ScreenWorkspace && m.operations.selected+1 < len(m.operations.result.Entries) {
			m.operations.selected++
		} else if m.screen != ScreenWorkspace {
			m.cursor = (m.cursor + 1) % len(navigation)
		}
	case "enter":
		if m.screen == ScreenWorkspace && len(m.operations.result.Entries) > 0 {
			item := m.operations.result.Entries[m.operations.selected%len(m.operations.result.Entries)]
			m.operations.path = filepath.Join(m.operations.path, item.Name)
			m.operations.selected = 0
			return m, m.loadOperations(false)
		}
		if m.screen != ScreenWorkspace {
			switch navigation[m.cursor].Screen {
			case ScreenNewTask:
				return m.openNewTask()
			case ScreenSessions:
				return m.openSessions()
			default:
				m.screen = navigation[m.cursor].Screen
				return m, m.loadOperations(false)
			}
		}
	case "?":
		m.showHelp = true
	}
	return m, nil
}
func (m Model) renderOperations(width int) string {
	s := m.operations
	rows := []string{m.screen.String(), ""}
	if s.loading {
		rows = append(rows, "Checking... (no automatic model request)")
	}
	if s.err != nil {
		rows = append(rows, "Error: "+s.err.Error(), "r: retry; run setup to repair deployment")
	}
	switch m.screen {
	case ScreenProviders, ScreenDoctor:
		rows = append(rows, fmt.Sprintf("Server %s | DB %s | Workspace %s | Daemon %s", s.report.Server.State, s.report.Database.State, s.report.Workspace.State, s.report.Daemon.State))
		for _, p := range s.report.Providers {
			rows = append(rows, "", string(p.Name)+fmt.Sprintf("  ready=%t", p.Ready), "Executable: "+p.Installed.State+"  Configuration: "+p.Configuration.State, "Authentication: "+p.Authentication.State, "Session: "+p.Session.State+"  Model: "+p.Model.State)
			for _, fact := range []readiness.Fact{p.Installed, p.Authentication, p.Session, p.Model} {
				if fact.Remediation != "" {
					rows = append(rows, "  "+fact.Remediation)
				}
			}
		}
		rows = append(rows, "", "p: non-model authentication/ACP probes; r: cached report", "Model tests require CLI doctor --test-model NAME --confirm-cost.", "Manage provider configuration with setup; restart the server to apply changes.")
	case ScreenSettings:
		rows = append(rows, "Server: "+m.server, "Workspace: "+s.report.WorkspaceRoot, "Daemon address: "+s.report.Address, "Settings are persisted by the setup wizard. Quit this owned server/TUI and run setup to change providers, workspace or port. Environment overrides take precedence. Credentials stay in provider-managed storage.")
	case ScreenHelp:
		rows = append(rows, "New Task: describe work, choose an authenticated/initialized provider and workspace.", "Sessions: Enter opens status, safe errors and live-only events; e connects the live monitor.", "Cancellation: c requests cancellation for an eligible session; acceptance is not termination proof.", "Workspace Results: browse the configured workspace read-only; Enter opens, Backspace goes up. File previews are bounded.", "Provider/Doctor: p checks authentication and ACP; model use is never automatic.", "Exit: q. An owned start server shuts down through the normal application lifecycle; an independently running daemon remains running.", "No event replay is available after a stream disconnect or restart.")
	case ScreenWorkspace:
		rows = append(rows, "Configured root: "+s.report.WorkspaceRoot, "Path: "+s.path, "This is the configured workspace, not an inferred task result. Verify the task's actual workdir.")
		for i, item := range s.result.Entries {
			prefix := "  "
			if i == s.selected {
				prefix = "> "
			}
			suffix := ""
			if item.Directory {
				suffix = "/"
			}
			rows = append(rows, prefix+item.Name+suffix)
		}
		if s.result.Text != "" {
			rows = append(rows, "", s.result.Text)
		}
		if s.result.Truncated {
			rows = append(rows, "Preview truncated (100 entries or 64 KiB).")
		}
		rows = append(rows, "Enter: open  Backspace: parent")
	}
	rows = append(rows, "", "Esc: dashboard  q: quit")
	text := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return '\uFFFD'
		}
		return r
	}, strings.Join(rows, "\n"))
	lines := strings.Split(text, "\n")
	height := m.height - 13
	if height < 8 {
		height = 18
	}
	start := s.scroll
	if start > len(lines)-1 {
		start = len(lines) - 1
	}
	end := start + height
	if end > len(lines) {
		end = len(lines)
	}
	text = strings.Join(lines[start:end], "\n")
	if start > 0 || end < len(lines) {
		text += "\nPgUp/PgDown: scroll"
	}
	return m.theme.panel.Width(width - 4).Render(text)
}
