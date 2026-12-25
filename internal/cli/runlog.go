package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
)

// runRecord is one line of the local run log, kept so runs with and without
// --context can be compared on real tasks.
type runRecord struct {
	Time          time.Time            `json:"time"`
	TaskID        domain.TaskID        `json:"task_id"`
	Repository    string               `json:"repository"`
	Commit        string               `json:"commit"`
	Description   string               `json:"description"`
	Provider      domain.AgentProvider `json:"provider"`
	Model         string               `json:"model,omitempty"`
	StrongModel   string               `json:"strong_model,omitempty"`
	Context       bool                 `json:"context"`
	ContextFiles  []string             `json:"context_files,omitempty"`
	ContextTokens int                  `json:"context_tokens_estimate"`
	Attempts      int                  `json:"attempts"`
	Seconds       int                  `json:"seconds"`
	TotalTokens   int64                `json:"total_tokens"`
	NewInput      int64                `json:"new_input_tokens"`
	CachedInput   int64                `json:"cached_input_tokens"`
	OutputTokens  int64                `json:"output_tokens"`
	TokensKnown   bool                 `json:"tokens_known"`
	Passed        bool                 `json:"passed"`
	Error         string               `json:"error,omitempty"`
	// AttemptResults is missing from lines written by older versions.
	AttemptResults []attemptRecord `json:"attempt_results,omitempty"`
}

// attemptRecord says separately how the agent ended and what the tests said.
type attemptRecord struct {
	Attempt int `json:"attempt"`
	// TaskID is the run's own ID for the first attempt; each retry has another.
	TaskID    domain.TaskID     `json:"task_id"`
	SessionID *domain.SessionID `json:"session_id"` // null when no session is known.
	// AgentOutcome is the session's final status, "not_started" or "unknown".
	AgentOutcome string             `json:"agent_outcome"`
	Verification string             `json:"verification"` // "passed", "failed" or "not_run".
	Usage        *domain.TokenUsage `json:"usage"`        // null when not reported.
	Reason       string             `json:"reason,omitempty"`
}

func appendRunRecord(path string, record runRecord) error {
	line, err := json.Marshal(record)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = file.Write(append(line, '\n'))
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	return err
}
