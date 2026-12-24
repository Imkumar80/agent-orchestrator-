package domain

// AgentProvider identifies an agent execution provider without exposing its SDK.
type AgentProvider string

const (
	ProviderCodex    AgentProvider = "codex"
	ProviderClaude   AgentProvider = "claude"
	ProviderOpenCode AgentProvider = "opencode"
	ProviderHermes   AgentProvider = "hermes"
	ProviderOpenClaw AgentProvider = "openclaw"
)

// KnownProviders returns the names that listings show even when they are not
// configured. Any other valid name can be configured too.
func KnownProviders() []AgentProvider {
	return []AgentProvider{
		ProviderCodex,
		ProviderClaude,
		ProviderOpenCode,
		ProviderHermes,
		ProviderOpenClaw,
	}
}

// AgentCapabilities describes provider-neutral execution features.
type AgentCapabilities struct {
	Streaming            bool `json:"streaming"`
	Resume               bool `json:"resume"`
	InteractiveExecution bool `json:"interactive_execution"`
	ToolEvents           bool `json:"tool_events"`
	Interruption         bool `json:"interruption"`
	MemoryContext        bool `json:"memory_context"`
	// Continuation means a new session can continue an ended conversation.
	Continuation bool `json:"continuation"`
}
