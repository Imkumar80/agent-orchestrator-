package readiness

import (
	"context"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/Imkumar80/agent-orchestrator-/internal/config"
	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
)

func probeFake(t *testing.T, rich string, change func(*config.ACPProcess)) Provider {
	t.Helper()
	definition := config.ACPProcess{Name: domain.ProviderCodex, Runtime: "fake-agent", Executable: os.Args[0], Args: []string{"-test.run=^TestReadinessACPAgent$"}, Directory: t.TempDir(), Environment: map[string]string{"ORCH_READINESS_ACP": "1", "ORCH_READINESS_RICH": rich, "GORACE": "atexit_sleep_ms=0"}}
	if change != nil {
		change(&definition)
	}
	return CheckProvider(context.Background(), config.Config{ACP: &definition}, definition.Name, true)
}

func TestProbeReportsWhatTheAgentAdvertises(t *testing.T) {
	p := probeFake(t, "1", nil)
	want := &ACPAgent{Runtime: "fake-agent", Name: "fake", Version: "3", Modes: []string{"ask", "write[2J"}, Mode: "ask", Models: []string{"small", "large"}, Model: "small", ThinkingLevels: []string{}, LoadSession: true, SessionCapabilities: []string{"close", "list"}, Streaming: baseline, Cancellation: baseline, Permissions: baseline, TokenUsage: notAdvertised}
	if !reflect.DeepEqual(p.ACP, want) {
		t.Errorf("got %+v", p.ACP)
	}
	p = probeFake(t, "", nil)
	if p.ACP == nil || p.ACP.LoadSession || len(p.ACP.Modes)+len(p.ACP.Models)+len(p.ACP.SessionCapabilities) != 0 || p.ACP.Name != "" {
		t.Errorf("features were invented: %+v", p.ACP)
	}
}

func TestProbeRejectsChoicesTheAgentDoesNotOffer(t *testing.T) {
	for _, test := range []struct{ mode, model, missing string }{
		{"ask", "large", ""}, {"full-access", "", "mode"}, {"", "huge", "model"}, {"full-access", "huge", "mode or model"},
	} {
		p := probeFake(t, "1", func(d *config.ACPProcess) { d.Mode, d.Model = test.mode, test.model })
		if p.Session.State != "initialized" {
			t.Fatalf("session: %+v", p.Session)
		}
		if test.missing == "" {
			if p.Configuration.State != "configured" {
				t.Errorf("valid choices were rejected: %+v", p.Configuration)
			}
		} else if p.Configuration.State != "error" || !strings.Contains(p.Configuration.Remediation, "configured "+test.missing+",") {
			t.Errorf("%+v: %+v", test, p.Configuration)
		}
	}
}

// The helper answers "logged in" to the Codex status command.
func TestCodexLoginSaysNothingAboutAnotherRuntime(t *testing.T) {
	t.Setenv("ORCH_READINESS_HELPER", "1")
	t.Setenv("ORCH_READINESS_AUTH", "yes")
	for runtime, state := range map[string]string{"": "authenticated", "codex-acp": "authenticated", "fake-agent": "unknown"} {
		p := probeFake(t, "1", func(d *config.ACPProcess) { d.Runtime, d.Environment["CODEX_PATH"] = runtime, os.Args[0] })
		if p.Authentication.State != state || p.CanSubmit != (state == "authenticated") {
			t.Errorf("runtime %q: %+v", runtime, p)
		}
	}
}

// The fake exits on a prompt, so a passing probe also shows that none was sent.
func TestProbeChecksThinkingLevelForTheConfiguredModel(t *testing.T) {
	for _, test := range []struct {
		model, level, missing string
		levels                []string
	}{
		{"large", "low", "", []string{"low", "high"}},
		{"large", "ultra", "thinking level", []string{"low", "high"}},
		{"", "low", "thinking level", []string{}},
		{"huge", "low", "model", []string{}},
		{"large", "", "", []string{}},
	} {
		p := probeFake(t, "", func(d *config.ACPProcess) {
			d.Model, d.ThinkingLevel, d.Environment["ORCH_READINESS_THINKING"] = test.model, test.level, "1"
		})
		if p.Session.State != "initialized" || !reflect.DeepEqual(p.ACP.ThinkingLevels, test.levels) || p.ACP.Model != "small" {
			t.Errorf("%+v: session %+v, agent %+v", test, p.Session, p.ACP)
		}
		if test.missing == "" && p.Configuration.State != "configured" || test.missing != "" && !strings.Contains(p.Configuration.Remediation, "configured "+test.missing+",") {
			t.Errorf("%+v: %+v", test, p.Configuration)
		}
	}
}

// Creating a session is not evidence of a login, and nothing else checks this one.
func TestAntigravityLoginIsReportedAsUnknown(t *testing.T) {
	t.Setenv("ORCH_READINESS_HELPER", "1")
	t.Setenv("ORCH_READINESS_AUTH", "yes")
	p := probeFake(t, "1", func(d *config.ACPProcess) { d.Name, d.Runtime, d.Login = "antigravity", "antigravity", "none" })
	if p.Session.State != "initialized" || p.Authentication.State != "unknown" || p.CanSubmit || p.Ready || !strings.Contains(p.Authentication.Remediation, "cannot be checked here") {
		t.Errorf("%+v", p)
	}
}
