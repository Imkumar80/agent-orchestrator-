package app

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/Imkumar80/agent-orchestrator-/internal/config"
	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
)

func TestCustomAgentSurvivesRestartAndRemoval(t *testing.T) {
	ctx := context.Background()
	definition, _ := json.Marshal([]config.ACPProcess{
		{Name: "my-agent", DisplayName: "My Agent", Executable: os.Args[0], Args: []string{"-test.run=^TestHardeningAgent$"}, Environment: map[string]string{"ORCH_HARDENING_AGENT": "1", "ORCH_SERVER_PROCESS": "", "ORCH_AGENT_DIR": t.TempDir(), "GORACE": "atexit_sleep_ms=0"}},
		{Name: domain.ProviderOpenCode, Executable: os.Args[0]},
	})
	s := newTestServer(t, map[string]string{config.EnvEnabledProviders: "my-agent,opencode", config.EnvACPConfig: string(definition)}, 0)
	task := s.task("custom", "finish")
	task.Provider = "my-agent"
	response, err := s.CreateTask(ctx, task)
	if err != nil {
		t.Fatal(err)
	}
	if ended := s.ended(t, response.Session.ID); ended.Status != domain.SessionCompleted {
		t.Fatalf("session = %+v", ended)
	}
	listed := func() (found, available bool) {
		providers, err := s.ListProviders(ctx)
		if err != nil {
			t.Fatal(err)
		}
		seen := map[domain.AgentProvider]int{}
		for _, p := range providers {
			seen[p.Name]++
			if p.Name == "my-agent" {
				found, available = true, p.Available
				if p.Readiness == nil || p.Readiness.DisplayName != "My Agent" {
					t.Errorf("readiness = %+v", p.Readiness)
				}
			}
		}
		for _, name := range domain.KnownProviders() {
			if seen[name] != 1 {
				t.Errorf("%s is listed %d times", name, seen[name])
			}
		}
		return found, available
	}
	if found, available := listed(); !found || !available {
		t.Error("the agent is not listed")
	}
	task.ID, task.Provider = "typo", "my-agnt"
	if _, err := s.CreateTask(ctx, task); err == nil || !strings.Contains(err.Error(), "not enabled") {
		t.Errorf("unknown agent: %v", err)
	}

	s.kill()
	s.start(t)
	if got, err := s.GetSession(ctx, response.Session.ID); err != nil || got.Provider != "my-agent" || got.Status != domain.SessionCompleted {
		t.Errorf("after restart: %+v, %v", got, err)
	}

	// The record outlives the configuration.
	s.kill()
	s.env = append(s.env, config.EnvEnabledProviders+"=opencode", config.EnvACPConfig+`={"name":"opencode","executable":`+string(quoted(os.Args[0]))+`}`)
	s.start(t)
	if got, err := s.GetSession(ctx, response.Session.ID); err != nil || got.Provider != "my-agent" {
		t.Errorf("after removal: %+v, %v", got, err)
	}
	if found, _ := listed(); found {
		t.Error("a removed agent is still listed")
	}
}

func quoted(text string) []byte { raw, _ := json.Marshal(text); return raw }
