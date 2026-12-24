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
