// Package failure turns what an agent said about its own failure into a cause
// and a next step for people. It knows no provider.
package failure

import (
	"regexp"
	"strings"
)

type kind struct {
	pattern *regexp.Regexp
	cause   string
	action  string
}

const doctor = "run 'agent-orchestrator doctor'"

// status matches an HTTP status only where the text says that it is one, because
// other numbers, such as line numbers, look the same.
func status(code, others string) *regexp.Regexp {
	return regexp.MustCompile(`(?i)(status|https?(/[0-9.]+)?|code)[^0-9a-z]{0,3}(code)?[^0-9a-z]{0,3}(` + code + `)\b|(^|error[^0-9a-z]{0,3})(` + code + `)\s*([^\s\w]|$)|` + others)
}

// exitCode is the number of an ended program, which is no HTTP status.
var exitCode = regexp.MustCompile(`(?i)(exit (code|status)|exited with status)[^0-9a-z]{0,3}[0-9]+`)

// kinds are tried in order; the first match wins.
var kinds = []kind{
	{status("429", `\b429 too many|too many requests|rate.?limit|usage limit|quota exceeded|exceeded your.{0,20}quota|insufficient_quota`),
		"Rate or usage limit reached (429)", "wait until the provider's limit resets, or use another agent or model"},
	{status("401", `\b401 unauthorized|\bunauthorized\s*([:.,(]|$)|not logged in|authentication.{0,12}(required|failed|error)|invalid.{0,10}(api.?key|x-api-key|bearer)|(token|login|session).{0,12}expired|please (log|sign) ?in|run /login`),
		"Authentication failed (401 Unauthorized)", "sign in again with the agent's own program, then " + doctor},
	{status("403", `\b403 forbidden|\bforbidden\s*([:.,(]|$)`),
		"Access refused (403 Forbidden)", "check that your account may use this agent and model, then " + doctor},
	{regexp.MustCompile(`(?i)does not offer the requested|\bmodel\b[^.;]{0,60}(not supported|not available|does not exist|unavailable)|\bmodel[ _]not[ _]found|\bmodel [^\w\s][^\s]+ (was |is )?not found|unknown model|does not support the configured`),
		"Invalid agent configuration", "correct the model, mode or login method in the agent's configuration; 'agent-orchestrator doctor' lists what an ACP agent offers"},
	{status("50[0234]|529", `\b50[0234] (internal|bad|service|gateway)|overloaded|service unavailable|econnrefused|enotfound|connection (refused|reset)|could not resolve|dns error|no such host|network (error\b|is unreachable)|stream disconnected`),
		"The agent's provider is unavailable", "check your network and the provider's status page, then try again"},
	{regexp.MustCompile(`(?i)did not respond in time|\b(codex|agent|request|response|connection|stream|read|operation)\b[^.;]{0,30}timed out|request timeout|deadline exceeded`),
		"The agent timed out", "try again; if it repeats, " + doctor},
	{regexp.MustCompile(`(?i)invalid protocol message|message exceeded the configured size|wrote a line longer than|unreadable output`),
		"The agent sent a response that could not be read", "check that the installed agent version is supported, then " + doctor},
	{regexp.MustCompile(`(?i)process ended before finishing|ended with exit code|without completing its turn`),
		"The agent's program stopped unexpectedly", "start the agent's own program once to see whether it works, then " + doctor},
}

// Explain returns the cause and a next step for the reason of a failure. Both
// are empty if the reason has to speak for itself.
func Explain(reason string) (cause, action string) {
	reason = exitCode.ReplaceAllString(reason, "$1")
	for _, k := range kinds {
		if k.pattern.MatchString(reason) {
			return k.cause, k.action
		}
	}
	return "", ""
}

// Diagnostic picks the last line of an agent's error output that names a known
// cause. Other lines are ignored, because they may quote the task or its files.
func Diagnostic(output string) string {
	lines := strings.Split(output, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if line := strings.TrimSpace(lines[i]); line != "" {
			if cause, _ := Explain(line); cause != "" {
				return line
			}
		}
	}
	return ""
}
