package config

import (
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
)

const EnvACPConfig = "ORCHESTRATOR_ACP_CONFIG"

var runtimeName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

func parseACPDefinitions(raw string, enabled []domain.AgentProvider) ([]ACPProcess, error) {
	var objects []json.RawMessage
	if strings.HasPrefix(strings.TrimSpace(raw), "[") {
		if err := json.Unmarshal([]byte(raw), &objects); err != nil {
			return nil, errors.New("invalid ACP configuration array")
		}
	} else {
		objects = []json.RawMessage{json.RawMessage(raw)}
	}
	result := []ACPProcess{}
	seen := map[domain.AgentProvider]bool{}
	for _, object := range objects {
		c, err := parseACP(string(object), enabled)
		if err != nil {
			return nil, err
		}
		if seen[c.Name] {
			return nil, errors.New("duplicate ACP definition")
		}
		seen[c.Name] = true
		result = append(result, *c)
	}
	return result, nil
}

// ACPProcess is opt-in deployment data, not a concrete provider dependency.
// Existing domain/SQLite identifiers are retained; no new provider ID is added.
type ACPProcess struct {
	Name domain.AgentProvider `json:"name"`
	// Runtime says which program this is when Name alone does not, for example
	// another agent configured under a provider name that is otherwise unused.
	Runtime string `json:"runtime,omitempty"`
	// DisplayName is shown next to Name. It never identifies the agent.
	DisplayName string `json:"display_name,omitempty"`
	// Login says whose login the agent uses: "codex", "claude" or "none". Empty
	// means none, except for the names in loginRuntimes.
	Login string `json:"login,omitempty"`
	// Transport is how the agent is reached. Only "stdio" (default) is implemented.
	Transport       string            `json:"transport,omitempty"`
	Executable      string            `json:"executable"`
	Args            []string          `json:"args"`
	Directory       string            `json:"directory,omitempty"`
	Environment     map[string]string `json:"environment,omitempty"`
	StartupTimeout  string            `json:"startup_timeout,omitempty"`
	ShutdownTimeout string            `json:"shutdown_timeout,omitempty"`
	DrainTimeout    string            `json:"drain_timeout,omitempty"`
	EventTimeout    string            `json:"event_timeout,omitempty"`
	Buffer          int               `json:"buffer,omitempty"`
	AuthMethodID    string            `json:"auth_method_id,omitempty"`
	LoadSessionID   string            `json:"load_session_id,omitempty"`
	Model           string            `json:"model,omitempty"`
	Mode            string            `json:"mode,omitempty"`
	// ThinkingLevel must be one the agent offers for the model. Empty keeps the default.
	ThinkingLevel string `json:"thinking_level,omitempty"`
	// PermissionPolicy answers the agent's permission requests: "deny" (default)
	// or "allow_edits".
	PermissionPolicy string `json:"permission_policy,omitempty"`
	// Instructions go in front of every task, for example what the policy refuses.
	Instructions string `json:"instructions,omitempty"`
}

func validDisplayName(text string) bool {
	return utf8.ValidString(text) && utf8.RuneCountInString(text) <= 60 && text == strings.TrimSpace(text) &&
		!strings.ContainsFunc(text, func(r rune) bool { return !unicode.IsPrint(r) })
}

// loginRuntimes lists the only names that imply a login, and the bridge each
// means. They predate the login setting; no other name implies one.
var loginRuntimes = map[domain.AgentProvider]string{domain.ProviderCodex: "codex-acp", domain.ProviderClaude: "claude-agent-acp"}

// LoginProvider returns the provider whose login the agent uses, or "" for none.
// Only that login's variables are passed on.
func (c ACPProcess) LoginProvider() domain.AgentProvider {
	if c.Login == "none" {
		return ""
	}
	if c.Login != "" {
		return domain.AgentProvider(c.Login)
	}
	if bridge := loginRuntimes[c.Name]; bridge != "" && (c.Runtime == "" || c.Runtime == bridge) {
		return c.Name
	}
	return ""
}

// LoginProvider returns the provider whose login variables the agent may see.
func (c Config) LoginProvider(name domain.AgentProvider) domain.AgentProvider {
	if definition := c.ACPDefinition(name); definition != nil {
		return definition.LoginProvider()
	}
	return name
}

// ACPDefinition returns the explicit ACP process for a provider, or nil. Codex
// uses its built-in adapter when it has no definition.
func (c Config) ACPDefinition(name domain.AgentProvider) *ACPProcess {
	for i := range c.ACPProviders {
		if c.ACPProviders[i].Name == name {
			return &c.ACPProviders[i]
		}
	}
	if c.ACP != nil && c.ACP.Name == name {
		return c.ACP
	}
	return nil
}

func parseACP(raw string, enabled []domain.AgentProvider) (*ACPProcess, error) {
	var c ACPProcess
	d := json.NewDecoder(strings.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&c); err != nil {
		return nil, errors.New("invalid ORCHESTRATOR_ACP_CONFIG JSON")
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return nil, errors.New("ACP configuration must contain one JSON object")
	}
	name, err := domain.ParseAgentProvider(string(c.Name))
	if err != nil {
		return nil, err
	}
	c.Name = name
	if c.DisplayName != "" && !validDisplayName(c.DisplayName) {
		return nil, errors.New("ACP display_name must be at most 60 printable characters without surrounding spaces")
	}
	if c.Login != "" && c.Login != "none" && c.Login != "codex" && c.Login != "claude" {
		return nil, errors.New(`ACP login must be "codex", "claude" or "none"`)
	}
	found := false
	for _, name := range enabled {
		found = found || name == c.Name
	}
	if !found {
		return nil, errors.New("ACP provider name must be explicitly enabled")
	}
	if strings.TrimSpace(c.Executable) == "" {
		return nil, errors.New("ACP executable is required")
	}
	if c.Runtime != "" && !runtimeName.MatchString(c.Runtime) {
		return nil, errors.New("ACP runtime must be a short name of letters, digits, dots, dashes or underscores")
	}
	// Agents name their own levels, so only the agent can say which ones exist.
	if c.ThinkingLevel != "" && !runtimeName.MatchString(c.ThinkingLevel) {
		return nil, errors.New("ACP thinking_level must be a short name such as low, medium or high")
	}
	if c.Transport != "" && c.Transport != "stdio" {
		return nil, errors.New(`ACP transport must be "stdio"; no other transport is implemented`)
	}
	for _, value := range []string{c.StartupTimeout, c.ShutdownTimeout, c.DrainTimeout, c.EventTimeout} {
		if value != "" {
			duration, err := time.ParseDuration(value)
			if err != nil || duration <= 0 {
				return nil, errors.New("ACP timeouts must be positive durations")
			}
		}
	}
	if c.PermissionPolicy != "" && c.PermissionPolicy != "deny" && c.PermissionPolicy != "allow_edits" {
		return nil, errors.New(`ACP permission_policy must be "deny" or "allow_edits"`)
	}
	if len(c.Instructions) > 4000 || strings.ContainsRune(c.Instructions, 0) {
		return nil, errors.New("ACP instructions must be at most 4000 bytes without NUL")
	}
	if c.Buffer < 0 || c.Buffer > 4096 {
		return nil, errors.New("invalid ACP buffer capacity")
	}
	return &c, nil
}
