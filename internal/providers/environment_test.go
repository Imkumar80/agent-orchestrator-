package providers

import (
	"slices"
	"strings"
	"testing"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
)

func TestAgentEnvironmentWithholdsSecrets(t *testing.T) {
	const value = "do-not-leak"
	for _, name := range []string{"ORCHESTRATOR_API_TOKEN", "ORCHESTRATOR_HTTP_ADDR", "GITHUB_TOKEN", "AWS_SECRET_ACCESS_KEY", "DB_PASSWORD", "OPENAI_API_KEY", "ANTHROPIC_API_KEY", "NPM_TOKEN", "MONKEY", "GOCACHE_TEST"} {
		t.Setenv(name, value)
	}
	for _, test := range []struct {
		provider domain.AgentProvider
		allowed  []string
		want     []string
	}{
		{domain.ProviderCodex, nil, []string{"OPENAI_API_KEY"}},
		{domain.ProviderClaude, []string{"npm_token"}, []string{"ANTHROPIC_API_KEY", "NPM_TOKEN"}},
		{domain.ProviderOpenCode, []string{"ORCHESTRATOR_API_TOKEN"}, nil},
	} {
		environment, withheld := AgentEnvironment(test.provider, test.allowed)
		var got []string
		for _, entry := range environment {
			if name, found := strings.CutSuffix(entry, "="+value); found {
				got = append(got, name)
			}
		}
		slices.Sort(got)
		want := append([]string{"GOCACHE_TEST", "MONKEY"}, test.want...)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s sees %v, want %v", test.provider, got, want)
		}
		if strings.Contains(strings.Join(withheld, " "), value) || !slices.Contains(withheld, "GITHUB_TOKEN") {
			t.Errorf("%s: withheld = %v", test.provider, withheld)
		}
	}
}

func TestAgentWithoutALoginGetsNoProviderKeys(t *testing.T) {
	names := []string{"GEMINI_API_KEY", "GOOGLE_API_KEY", "GOOGLE_APPLICATION_CREDENTIALS", "OPENAI_API_KEY", "ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN"}
	for _, name := range names {
		t.Setenv(name, "secret-value")
	}
	environment, withheld := AgentEnvironment("", nil)
	if strings.Contains(strings.Join(environment, "\n"), "secret-value") {
		t.Error("a key was passed on")
	}
	for _, name := range names {
		if !slices.Contains(withheld, name) {
			t.Errorf("%s was not reported as withheld", name)
		}
	}
}
