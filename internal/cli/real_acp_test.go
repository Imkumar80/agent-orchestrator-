package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Imkumar80/agent-orchestrator-/internal/app"
	"github.com/Imkumar80/agent-orchestrator-/internal/cli/client"
	"github.com/Imkumar80/agent-orchestrator-/internal/config"
	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
)

// TestRealACPAgent runs the whole workflow with an installed ACP agent. It uses
// the agent's account and may cost money, so it only runs when ORCH_REAL_ACP
// holds an ORCHESTRATOR_ACP_CONFIG definition. See docs/provider-expansion/real-acp.md.
func TestRealACPAgent(t *testing.T) {
	raw := os.Getenv("ORCH_REAL_ACP")
	if raw == "" {
		t.Skip("ORCH_REAL_ACP is not set")
	}
	var definition config.ACPProcess
	if err := json.Unmarshal([]byte(raw), &definition); err != nil {
		t.Fatal(err)
	}
	repo := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		command := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
		command.Dir = repo
		output, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, output)
		}
		return strings.TrimSpace(string(output))
	}
	for name, content := range map[string]string{
		"go.mod":      "module demo\n\ngo 1.26\n",
		"max.go":      "package demo\n\n// Max returns the larger of a and b.\nfunc Max(a, b int) int {\n\tif a < b {\n\t\treturn a\n\t}\n\treturn b\n}\n",
		"max_test.go": "package demo\n\nimport \"testing\"\n\nfunc TestMax(t *testing.T) {\n\tif Max(1, 2) != 2 || Max(3, 2) != 3 {\n\t\tt.Fatal(\"Max is wrong\")\n\t}\n}\n",
	} {
		if err := os.WriteFile(filepath.Join(repo, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	git("config", "core.autocrlf", "false")
	git("config", "user.name", "t")
	git("config", "user.email", "t@example.invalid")
	git("add", "-A")
	git("commit", "-qm", "seed")
	base := git("rev-parse", "HEAD")

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	_ = listener.Close()
	values := map[string]string{
		config.EnvHTTPAddress: address, config.EnvDatabasePath: filepath.Join(t.TempDir(), "real.db"), config.EnvWorkspace: repo,
		config.EnvEnabledProviders: string(definition.Name), config.EnvMemoryEnabled: "false", config.EnvACPConfig: raw,
	}
	cfg, err := config.LoadFromLookup(func(key string) (string, bool) { value, ok := values[key]; return value, ok })
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	stopped := make(chan error, 1)
	go func() { stopped <- app.RunWithConfig(ctx, cfg) }()
	t.Cleanup(func() {
		stop()
		if err := <-stopped; err != nil {
			t.Error(err)
		}
	})
	api, _ := client.New("http://" + address)
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if _, err := api.Health(ctx); err == nil {
			break
		} else if time.Now().After(deadline) {
			t.Fatal(err)
		}
	}
	runCLI := func(args ...string) (string, error) {
		var output bytes.Buffer
		limit, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()
		err := Runner{Out: &output, Err: &output, LookupEnv: emptyEnv}.Run(limit, append([]string{"--server", "http://" + address}, args...))
		t.Logf("%s\n%s", strings.Join(args, " "), output.String())
		return output.String(), err
	}
	taskID := regexp.MustCompile(`agent/(task_[a-f0-9]+)`)
	sessionID := regexp.MustCompile(`ses_[a-f0-9]+`)
	discard := func(output string) {
		if id := taskID.FindStringSubmatch(output); id != nil {
			if root, err := config.WorktreeRoot(); err == nil {
				git("worktree", "remove", "--force", filepath.Join(root, id[1]))
				git("branch", "-D", "agent/"+id[1])
			}
		}
	}

	t.Run("failing verification is not a pass", func(t *testing.T) {
		output, err := runCLI("run", "--repo", repo, "--provider", string(definition.Name), "--attempts", "1", "--description", "With your file editing tool, not the shell, append the line // reviewed to the end of max.go. Change nothing else, even if you notice a bug.", "--", "go", "test", "./...")
		defer discard(output)
		if err == nil || !strings.Contains(output, "NOT PASSED") || !strings.Contains(output, "Testing:") {
			t.Errorf("error = %v", err)
		}
		if id := taskID.FindStringSubmatch(output); id != nil {
			if _, err := runCLI("accept", "--repo", repo, id[1]); err == nil {
				t.Error("accepted a run that did not pass")
			}
		}
		if git("rev-parse", "HEAD") != base || git("status", "--porcelain") != "" {
			t.Error("the repository changed")
		}
	})

	t.Run("cancelled task", func(t *testing.T) {
		response, err := api.CreateTask(ctx, domain.Task{ID: "cancel-me", Description: "Write a 3000 word essay about sorting algorithms as your reply. Do not use any tools.", Provider: definition.Name, WorkingDirectory: repo, CreatedAt: time.Now().UTC()})
		if err != nil {
			t.Fatal(err)
		}
		streaming, updates := context.WithTimeout(ctx, time.Minute)
		defer updates()
		var last client.Event
		seen, cancelled := 0, false
		err = api.StreamEvents(streaming, response.Session.ID, func(event client.Event) error {
			seen, last = seen+1, event
			if !cancelled && strings.Contains(string(event.Payload), "agent_message_chunk") {
				cancelled = true
				if _, err := api.CancelSession(ctx, response.Session.ID); err != nil {
					t.Error(err)
				}
			}
			return nil
		})
		stored, getErr := api.GetSession(ctx, response.Session.ID)
		if err != nil || getErr != nil || !cancelled || last.Type != "process.interrupted" || stored.Status != domain.SessionInterrupted {
			t.Errorf("stream error %v, %d events, cancelled %t, last %s, stored %+v (%v)", err, seen, cancelled, last.Type, stored, getErr)
		}
	})

	t.Run("passing task is accepted", func(t *testing.T) {
		output, err := runCLI("run", "--repo", repo, "--provider", string(definition.Name), "--attempts", "1", "--description", "Fix the bug in Max in max.go", "--", "go", "test", "./...")
		if err != nil || !strings.Contains(output, "Result    PASSED") {
			discard(output)
			t.Fatal(err)
		}
		if git("rev-parse", "HEAD") != base {
			t.Error("the change was merged before it was accepted")
		}
		if usage := sessionID.FindString(output); usage != "" {
			stored, err := api.GetSession(ctx, domain.SessionID(usage))
			if err != nil || stored.Status != domain.SessionCompleted || stored.NativeProviderSessionID == "" {
				t.Errorf("stored session %+v, %v", stored, err)
			}
		}
		if _, err := runCLI("accept", "--repo", repo, taskID.FindStringSubmatch(output)[1]); err != nil {
			discard(output)
			t.Fatal(err)
		}
		if git("rev-parse", "HEAD") == base || strings.Contains(git("worktree", "list"), "agent/task_") {
			t.Error("the change was not merged, or its worktree is left")
		}
		check := exec.Command("go", "test", "./...")
		check.Dir = repo
		if output, err := check.CombinedOutput(); err != nil {
			t.Errorf("the accepted code fails its tests: %v\n%s", err, output)
		}
	})
}
