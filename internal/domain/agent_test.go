package domain

import (
	"errors"
	"testing"
)

func TestAgentProviderValidate(t *testing.T) {
	for _, provider := range KnownProviders() {
		if err := provider.Validate(); err != nil {
			t.Errorf("Validate(%q) error = %v", provider, err)
		}
	}
	if err := AgentProvider("Not valid").Validate(); !errors.Is(err, ErrUnsupportedProvider) {
		t.Fatalf("Validate() error = %v, want ErrUnsupportedProvider", err)
	}
}

func TestKnownProvidersReturnsIndependentSlice(t *testing.T) {
	providers := KnownProviders()
	providers[0] = "changed"
	if err := KnownProviders()[0].Validate(); err != nil {
		t.Fatalf("mutating returned slice changed provider definitions: %v", err)
	}
}

func TestProviderNamesHaveOneSpelling(t *testing.T) {
	long := AgentProvider("a123456789012345678901234567890123456789")
	for _, name := range []AgentProvider{"a", "my-agent", "agent2", "a-1-b", long} {
		if err := name.Validate(); err != nil {
			t.Errorf("%q: %v", name, err)
		}
	}
	for _, name := range []AgentProvider{"", " ", "Codex", "2agent", "-a", "a-", "a--b", "a_b", "a.b", "a b", "a/b", "../a", "a\n", "a\x00", "сodex", "café", long + "0"} {
		if err := name.Validate(); !errors.Is(err, ErrUnsupportedProvider) {
			t.Errorf("%q: error = %v", name, err)
		}
	}
	if name, err := ParseAgentProvider(" My-Agent\t"); err != nil || name != "my-agent" {
		t.Errorf("normalized to %q, %v", name, err)
	}
	if _, err := ParseAgentProvider("my agent"); err == nil {
		t.Error("an inner space was accepted")
	}
}
