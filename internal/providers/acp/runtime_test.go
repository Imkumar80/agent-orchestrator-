package acp

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
)

func TestRuntimeArgumentsAndEnvironment(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "server-key")
	arguments := []string{"--flag=a b", "", `quote"and\slash`, "$HOME;%PATH%", "ünï"}
	for _, login := range []domain.AgentProvider{"", domain.ProviderCodex} {
		p, out, request := fixture(t, "launch", func(c *Config) {
			healthy(c)
			c.Name, c.LoginProvider = domain.ProviderCodex, login
			c.Args = append(c.Args, append([]string{"--"}, arguments...)...)
			c.Environment["ORCH_CUSTOM"] = "from configuration"
			c.Environment["AGENT_ORCHESTRATOR_SESSION"] = "forged"
		})
		ref, err := p.Start(bounded(t), request)
		if err != nil {
			t.Fatal(err)
		}
		if err := p.Wait(bounded(t), ref); err != nil {
			t.Fatal(err)
		}
		var seen struct {
			Args                   []string
			Custom, OpenAI, Marker string
		}
		for _, event := range out.snapshot() {
			var payload struct {
				Data struct{ Content struct{ Text string } }
			}
			if json.Unmarshal(event.Payload, &payload) == nil && strings.HasPrefix(payload.Data.Content.Text, "{") {
				_ = json.Unmarshal([]byte(payload.Data.Content.Text), &seen)
			}
		}
		if !reflect.DeepEqual(seen.Args, append([]string{"--"}, arguments...)) {
			t.Errorf("arguments changed: %q", seen.Args)
		}
		if seen.Custom != "from configuration" || seen.Marker != string(request.SessionID) {
			t.Errorf("environment: %+v", seen)
		}
		if visible := seen.OpenAI != ""; visible != (login == domain.ProviderCodex) {
			t.Errorf("login %q: OpenAI key visible = %t", login, visible)
		}
	}
}

func TestStartupFailuresAreExplainedAndCleanedUp(t *testing.T) {
	for _, test := range []struct {
		fake, reason string
		change       func(*Config)
	}{
		{"init-exit", "ended before finishing", nil},
		{"wrong-version", "does not support ACP version 1", nil},
		{"no-load", "does not support the configured", func(c *Config) { c.LoadSessionID = "earlier" }},
		{"", "does not support the configured", func(c *Config) { c.AuthMethodID = "not-offered" }},
		{"models", "does not offer the requested model", func(c *Config) { c.Model = "imaginary" }},
	} {
		t.Run(test.fake+" "+test.reason, func(t *testing.T) {
			p, _, request := fixture(t, test.fake, func(c *Config) {
				healthy(c)
				if test.change != nil {
					test.change(c)
				}
			})
			ref, err := p.Start(bounded(t), request)
			if err == nil {
				t.Fatal("started")
			}
			assertReason(t, err, test.reason)
			if info, inspectErr := p.Inspect(ref); inspectErr != nil || !info.RootObserved || !info.Cleanup.Confirmed {
				t.Errorf("process not cleaned up: %+v, %v", info, inspectErr)
			}
		})
	}
	if _, err := NewProvider(Config{Name: domain.ProviderHermes, Executable: "no-such-acp-runtime", Publisher: &capture{}}); err == nil || !strings.Contains(err.Error(), "executable_lookup_failed") {
		t.Errorf("missing executable: %v", err)
	}
	if _, err := NewProvider(Config{Name: domain.ProviderHermes, Executable: os.Args[0], Directory: "relative", Publisher: &capture{}}); err == nil {
		t.Error("accepted a relative launch directory")
	}
}
