package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Imkumar80/agent-orchestrator-/internal/cli/client"
	"github.com/Imkumar80/agent-orchestrator-/internal/config"
	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
)

// hiddenKey is a made-up key behind and between terminal codes.
const hiddenKey = "\x1b[31msk-SHORTa\u200bBCDEF\x1b[0mGHIJKLMNOP\x1b[0m"

// SessionLogs runs the "session logs" command. The app_test package sets it,
// because the command line imports this package.
var SessionLogs func(ctx context.Context, server, session string, out io.Writer) error

func jsonText(text string) string {
	data, _ := json.Marshal(text)
	return string(data)
}

// leakKeys writes the key in a message, a line that is not JSON and an error
// line, until the test creates the file "finish" in the task's directory.
func leakKeys(say func(string)) {
	for ; ; time.Sleep(10 * time.Millisecond) {
		say("नमस्ते token := next() " + hiddenKey)
		fmt.Println(strings.Repeat("x", 485) + " " + hiddenKey) // Shortened inside the key.
		fmt.Fprintln(os.Stderr, "stderr "+hiddenKey)
		if _, err := os.Stat("finish"); err == nil {
			return
		}
	}
}

func TestKeysInAgentTextStayHidden(t *testing.T) {
	cache := t.TempDir() // The server makes a build cache for Codex.
	for _, key := range []string{"LocalAppData", "XDG_CACHE_HOME", "HOME"} {
		t.Setenv(key, cache)
	}
	s := newTestServer(t, map[string]string{config.EnvEnabledProviders: "codex,opencode", config.EnvCodexExecutable: os.Args[0], "CODEX_HOME": t.TempDir()}, 0)
	for _, provider := range []domain.AgentProvider{domain.ProviderCodex, domain.ProviderOpenCode} {
		t.Run(string(provider), func(t *testing.T) {
			dir := filepath.Join(s.workspace, string(provider))
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			task := s.task("leak-"+string(provider), "leaks keys")
			task.Provider, task.WorkingDirectory = provider, dir
			response, err := s.CreateTask(context.Background(), task)
			if err != nil {
				t.Fatal(err)
			}
			id := response.Session.ID
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			var logs bytes.Buffer
			ended := make(chan error, 1)
			go func() {
				ended <- SessionLogs(ctx, s.base, string(id), &logs)
			}()
			var events strings.Builder
			count := 0
			err = s.StreamEvents(ctx, id, func(event client.Event) error {
				if !json.Valid(event.Payload) {
					t.Errorf("invalid payload: %s", event.Payload)
				}
				events.Write(event.Payload)
				if count++; count == 12 {
					return os.WriteFile(filepath.Join(dir, "finish"), nil, 0o600)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := <-ended; err != nil {
				t.Fatal(err)
			}
			session := s.ended(t, id)
			if session.Status != domain.SessionFailed || session.Error == nil || session.NativeProviderSessionID == "" {
				t.Fatalf("session = %+v", session)
			}
			for name, text := range map[string]string{"events": events.String(), "session logs": logs.String(), "saved error": session.Error.Message} {
				if !strings.Contains(text, "[redacted]") {
					t.Errorf("%s have no hidden key: %.600s", name, text)
				}
				for _, leak := range []string{"SHORT", "BCDEF", "GHIJ", "MNOP"} {
					if strings.Contains(text, leak) {
						t.Errorf("%s contain %q", name, leak)
					}
				}
			}
			if !strings.Contains(events.String(), "नमस्ते token := next() ") {
				t.Error("ordinary text was changed")
			}
			if provider == domain.ProviderCodex && !strings.Contains(events.String(), "stderr ") {
				t.Error("no error line was seen")
			}
		})
	}
}
