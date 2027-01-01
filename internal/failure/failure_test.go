package failure

import (
	"strings"
	"testing"
)

func TestExplainKnownCauses(t *testing.T) {
	for reason, want := range map[string]string{
		"unexpected status 401 Unauthorized: missing bearer":                          "Authentication failed",
		"the agent returned error -32000 during session/new: Authentication required": "Authentication failed",
		"API Error: 403 Forbidden":                                                    "Access refused",
		"exceeded retry limit, last status: 429 Too Many Requests":                    "Rate or usage limit",
		"You've hit your usage limit. Try again later.":                               "Rate or usage limit",
		"HTTP 503 Service Unavailable":                                                "unavailable",
		"API Error: 529 overloaded_error":                                             "unavailable",
		"connect ECONNREFUSED 127.0.0.1:443":                                          "unavailable",
		"the agent did not respond in time during session/prompt":                     "timed out",
		"the agent sent an invalid protocol message during initialize":                "could not be read",
		"the agent process ended before finishing (exit status 3)":                    "stopped unexpectedly",
		"The model 'x' does not exist":                                                "Invalid agent configuration",
		"HTTP/1.1 401":                                                                "Authentication failed",
		`{"status":429}`:                                                              "Rate or usage limit",
		`API Error: 403 {"type":"error"}`:                                             "Access refused",
		"request timed out":                                                           "timed out",
		"model 'x' not found":                                                         "Invalid agent configuration",
		"Codex ended with exit code 401":                                              "stopped unexpectedly",
		"Codex ended with exit code 403":                                              "stopped unexpectedly",
		"Codex timed out: it did not start":                                           "timed out",
	} {
		if cause, action := Explain(reason); !strings.Contains(cause, want) || action == "" {
			t.Errorf("%q: cause %q, action %q", reason, cause, action)
		}
	}
	for _, reason := range []string{
		"", "assertion failed at line 401", "wrote 429 files", "the agent stopped its turn early (refusal)",
		"the agent stopped its turn early (max_tokens) (exit status 1)", "error: 401 tests were skipped", "error 4011", "code 5031",
		"The model said the config file was not found", "the command timed out in the test suite", "network errors.go changed",
		"an unauthorized change was reverted", "error 404 page not found", "the agent returned error -32603 during session/prompt: Internal error",
	} {
		if cause, _ := Explain(reason); cause != "" {
			t.Errorf("%q was explained as %q", reason, cause)
		}
	}
}

func TestDiagnosticIgnoresUnrelatedOutput(t *testing.T) {
	if got := Diagnostic("reading private notes\nERROR: status 401 Unauthorized\r\ncustomer list: alice\n"); got != "ERROR: status 401 Unauthorized" {
		t.Fatalf("got %q", got)
	}
	if got := Diagnostic("customer list: alice\n"); got != "" {
		t.Fatalf("unrelated output was shown: %q", got)
	}
}
