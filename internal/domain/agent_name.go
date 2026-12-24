package domain

import (
	"fmt"
	"regexp"
	"strings"
)

const maxProviderName = 40

// Only one spelling of a name is valid, so two names never differ merely in case,
// separators or look-alike letters. Migration 0009 enforces the same characters.
var providerName = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)

// ParseAgentProvider normalizes a name typed by a person and validates it.
func ParseAgentProvider(text string) (AgentProvider, error) {
	name := AgentProvider(strings.ToLower(strings.TrimSpace(text)))
	return name, name.Validate()
}

// Validate reports whether p is a well-formed identifier. Whether an agent of
// that name is configured is decided by the provider registry.
func (p AgentProvider) Validate() error {
	if len(p) > maxProviderName || !providerName.MatchString(string(p)) {
		return fmt.Errorf("%w: %.60q; use at most %d lowercase letters, digits and single dashes, starting with a letter", ErrUnsupportedProvider, string(p), maxProviderName)
	}
	return nil
}
