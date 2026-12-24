package providers

import (
	"os"
	"regexp"
	"strings"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
)

// SessionMarker is set for every agent process. Children inherit it, so agents
// left over from a crashed server can be recognized without trusting PIDs.
const SessionMarker = "AGENT_ORCHESTRATOR_SESSION"

var secretName = regexp.MustCompile(`(^|_)(TOKEN|SECRET|PASSWORD|PASSWD|PASSPHRASE|CREDENTIALS?|API_?KEY|KEY|PAT)(_|$)`)

// Variables an agent needs for its own login.
var ownPrefixes = map[domain.AgentProvider][]string{
	domain.ProviderCodex:  {"CODEX_", "OPENAI_"},
	domain.ProviderClaude: {"ANTHROPIC_", "CLAUDE_"},
}

// AgentEnvironment returns the server's environment without the orchestrator's
// own settings and without variables whose names look like secrets, unless they
// belong to the agent or are listed in allowed. The second result names the
// withheld secrets, never their values. This limits accidental exposure; an
// agent can still read files its user can read.
func AgentEnvironment(name domain.AgentProvider, allowed []string) (environment, withheld []string) {
	for _, entry := range os.Environ() {
		original, _, _ := strings.Cut(entry, "=")
		key := strings.ToUpper(original)
		if strings.HasPrefix(key, "ORCHESTRATOR_") {
			continue
		}
		if secretName.MatchString(key) && !agentMaySee(name, key, allowed) {
			withheld = append(withheld, original)
			continue
		}
		environment = append(environment, entry)
	}
	return environment, withheld
}

func agentMaySee(name domain.AgentProvider, key string, allowed []string) bool {
	for _, prefix := range ownPrefixes[name] {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	for _, item := range allowed {
		if strings.EqualFold(item, key) {
			return true
		}
	}
	return false
}
