package session

import (
	"strings"
	"testing"
)

func TestFailureReasonsAreRedactedAndBounded(t *testing.T) {
	for _, secret := range []string{
		"Authorization: Bearer abc.def-ghi", `"api_key": "zzz-secret"`, "token=zzz-secret", "used sk-proj-abcdefghijklmnop", "ghp_abcdefghijklmnopqrst",
	} {
		got := boundedFailureReason("login failed: " + secret)
		for _, leak := range []string{"abc.def", "zzz-secret", "abcdefghijkl"} {
			if strings.Contains(got, leak) {
				t.Errorf("%q still contains %q", got, leak)
			}
		}
		if !strings.Contains(got, "login failed") || !strings.Contains(got, "[redacted]") {
			t.Errorf("%q lost its meaning", got)
		}
	}
	if got := boundedFailureReason("the model gpt-x is not supported: 429 too many tokens"); !strings.Contains(got, "429 too many tokens") {
		t.Errorf("ordinary text was changed: %q", got)
	}
	if got := boundedFailureReason(strings.Repeat("x", 5000)); len(got) > 1000 {
		t.Errorf("reason has %d bytes", len(got))
	}
}

func TestFailureReasonsCannotControlTheTerminal(t *testing.T) {
	got := boundedFailureReason("\x1b[2Jline 1\r\nline 2\tnaïve \u009b31m\u202e to\x1bken=zzz-secret pass\u200bword: yyy-secret")
	if want := "[2Jline 1\nline 2\tnaïve 31m token=[redacted] password: [redacted]"; got != want {
		t.Errorf("reason = %+q, want %+q", got, want)
	}
	// Dropping the character must not join a key to the word before it.
	for _, separator := range []string{"\r", "\a", "\u200b", "\u0085"} {
		if got := boundedFailureReason("checking key" + separator + "sk-abcdefghijklmnop1234"); got != "checking key[redacted]" {
			t.Errorf("%+q: reason = %+q", separator, got)
		}
	}
	for _, reason := range []string{"token=[redacted]", "Authorization: Bearer [redacted]", "used [redacted] twice"} {
		if got := boundedFailureReason(reason); got != reason {
			t.Errorf("%q became %q", reason, got)
		}
	}
}
