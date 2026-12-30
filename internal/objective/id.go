package objective

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
)

// NewID returns an ID for a new objective.
func NewID() (string, error) { return randomID("obj_", 6) }

func newTaskID() (domain.TaskID, error) {
	id, err := randomID("task_", 12)
	return domain.TaskID(id), err
}

func randomID(prefix string, size int) (string, error) {
	value := make([]byte, size)
	if _, err := rand.Read(value); err != nil {
		return "", fmt.Errorf("generate an ID: %w", err)
	}
	return prefix + hex.EncodeToString(value), nil
}
