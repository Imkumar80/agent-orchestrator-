package codex

import (
	"bufio"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sync"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
)

var threadIDPattern = regexp.MustCompile(`^[A-Za-z0-9-]+$`)

// liveUsage follows the session file Codex writes while it runs. `codex exec
// --json` reports usage only when a turn ends, but this file records it after
// every model call. The format is internal to Codex, so anything unexpected
// means "not known yet", never an error.
type liveUsage struct {
	mu     sync.Mutex
	path   string
	offset int64
	total  *domain.TokenUsage
}

// read returns the thread's running total, including sessions it continues.
func (l *liveUsage) read(threadID string) *domain.TokenUsage {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.path == "" {
		if l.path = sessionFile(threadID); l.path == "" {
			return nil
		}
	}
	file, err := os.Open(l.path)
	if err != nil {
		return l.total
	}
	defer file.Close()
	if _, err := file.Seek(l.offset, io.SeekStart); err != nil {
		return l.total
	}
	reader := bufio.NewReader(file)
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			return l.total // An unfinished last line is read again next time.
		}
		l.offset += int64(len(line))
		var event struct {
			Payload struct {
				Type string `json:"type"`
				Info *struct {
					Total *domain.TokenUsage `json:"total_token_usage"`
				} `json:"info"`
			} `json:"payload"`
		}
		if json.Unmarshal(line, &event) == nil && event.Payload.Type == "token_count" && event.Payload.Info != nil && event.Payload.Info.Total != nil {
			l.total = event.Payload.Info.Total
		}
	}
}

func sessionFile(threadID string) string {
	if !threadIDPattern.MatchString(threadID) {
		return ""
	}
	home := os.Getenv("CODEX_HOME")
	if home == "" {
		user, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		home = filepath.Join(user, ".codex")
	}
	sessions := filepath.Join(home, "sessions")
	// Searching inside an fs.FS keeps special characters in the home path literal.
	matches, err := fs.Glob(os.DirFS(sessions), "*/*/*/rollout-*-"+threadID+".jsonl")
	if err != nil || len(matches) != 1 {
		return ""
	}
	return filepath.Join(sessions, filepath.FromSlash(matches[0]))
}
