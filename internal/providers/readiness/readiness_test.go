package readiness

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"github.com/Imkumar80/agent-orchestrator-/internal/config"
	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

// The auth CLI is a controlled OS subprocess, not a model or credential lookup.
func TestMain(m *testing.M) {
	if os.Getenv("ORCH_READINESS_HELPER") == "1" && len(os.Args) > 1 && (os.Args[1] == "login" || os.Args[1] == "auth") {
		mode := os.Getenv("ORCH_READINESS_AUTH")
		if os.Args[1] == "login" {
			if mode == "unknown" {
				fmt.Fprintln(os.Stderr, "unsupported status command")
				os.Exit(2)
			}
			if mode == "yes" {
				fmt.Fprintln(os.Stderr, "Logged in using controlled credentials")
				os.Exit(0)
			}
			fmt.Fprintln(os.Stderr, "Not logged in")
			os.Exit(1)
		}
		if mode == "invalid" {
			fmt.Println(`{"loggedIn":"true"}`)
			os.Exit(0)
		}
		fmt.Printf("{\"loggedIn\":%t}\n", mode == "yes")
		os.Exit(0)
	}
	os.Exit(m.Run())
}
func TestReadinessACPAgent(t *testing.T) {
	if os.Getenv("ORCH_READINESS_ACP") != "1" {
		return
	}
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var request struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if json.Unmarshal(scanner.Bytes(), &request) != nil {
			os.Exit(3)
		}
		var result any
		switch request.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": 1, "agentCapabilities": map[string]any{}, "authMethods": []any{}}
			if os.Getenv("ORCH_READINESS_RICH") == "1" {
				result = map[string]any{"protocolVersion": 1, "agentInfo": map[string]any{"name": "fake", "version": "3"}, "agentCapabilities": map[string]any{"loadSession": true, "sessionCapabilities": map[string]any{"list": map[string]any{}, "fork": nil, "close": map[string]any{}}}, "authMethods": []any{}}
			}
		case "session/new":
			result = map[string]any{"sessionId": "controlled-native"}
			if os.Getenv("ORCH_READINESS_RICH") == "1" {
				result = map[string]any{"sessionId": "controlled-native", "modes": map[string]any{"currentModeId": "ask", "availableModes": []any{map[string]any{"id": "ask", "name": "Ask"}, map[string]any{"id": "write\x1b[2J", "name": "Write"}}},
					"configOptions": []any{map[string]any{"id": "m", "category": "model", "type": "select", "currentValue": "small", "options": []any{map[string]any{"group": "all", "options": []any{map[string]any{"value": "small"}, map[string]any{"value": "large"}}}}}}}
			}
			if os.Getenv("ORCH_READINESS_THINKING") == "1" {
				result = map[string]any{"sessionId": "controlled-native", "configOptions": thinkingOptions("small")}
			}
		case "session/set_config_option":
			result = map[string]any{"configOptions": thinkingOptions("large")}
		default:
			os.Exit(4)
		}
		if _, err := fmt.Fprintf(os.Stdout, "{\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":%s}\n", request.ID, mustJSON(result)); err != nil {
			os.Exit(5)
		}
	}
	os.Exit(0)
}

// thinkingOptions offers thinking levels for the model "large" only.
func thinkingOptions(model string) []any {
	options := []any{map[string]any{"id": "model", "category": "model", "type": "select", "currentValue": model, "options": []any{map[string]any{"value": "small"}, map[string]any{"value": "large"}}}}
	if model == "large" {
		options = append(options, map[string]any{"id": "effort", "category": "thought_level", "type": "select", "currentValue": "high", "options": []any{map[string]any{"value": "low"}, map[string]any{"value": "high"}}})
	}
	return options
}
func mustJSON(v any) []byte { b, _ := json.Marshal(v); return b }
func TestCodexAuthenticationUsesKnownStatusAndNoModel(t *testing.T) {
	t.Setenv("ORCH_READINESS_HELPER", "1")
	for _, auth := range []string{"yes", "no"} {
		t.Setenv("ORCH_READINESS_AUTH", auth)
		p := CheckProvider(context.Background(), config.Config{CodexExecutable: os.Args[0]}, domain.ProviderCodex, true)
		if (p.Authentication.State == "authenticated") != (auth == "yes") {
			t.Fatalf("state: %+v", p)
		}
		if p.Model.State != "unverified" || p.Ready {
			t.Fatal("non-model check claimed model readiness")
		}
	}
}

func TestUnknownCodexStatusIsNotInventedAsMissingAuthentication(t *testing.T) {
	t.Setenv("ORCH_READINESS_HELPER", "1")
	t.Setenv("ORCH_READINESS_AUTH", "unknown")
	p := CheckProvider(context.Background(), config.Config{CodexExecutable: os.Args[0]}, domain.ProviderCodex, true)
	if p.Authentication.State != "unknown" || p.CanSubmit {
		t.Fatal("unrecognized CLI output was misclassified", p)
	}
}
func TestClaudeAuthAndSessionAreIndependentAndTyped(t *testing.T) {
	t.Setenv("ORCH_READINESS_HELPER", "1")
	for _, auth := range []string{"yes", "no", "invalid"} {
		t.Setenv("ORCH_READINESS_AUTH", auth)
		definition := config.ACPProcess{Name: domain.ProviderClaude, Executable: os.Args[0], Args: []string{"-test.run=^TestReadinessACPAgent$"}, Directory: t.TempDir(), Environment: map[string]string{"ORCH_READINESS_ACP": "1", "GORACE": "atexit_sleep_ms=0"}}
		c := config.Config{ACP: &definition, ProviderProfiles: []config.ProviderProfile{{Name: domain.ProviderClaude, ClaudeCLI: os.Args[0]}}}
		p := CheckProvider(context.Background(), c, domain.ProviderClaude, true)
		if p.Session.State != "initialized" {
			t.Fatalf("session %+v", p)
		}
		if p.CanSubmit != (auth == "yes") {
			t.Fatalf("unsafe submission state: %+v", p)
		}
		if p.Ready || p.Model.State != "unverified" {
			t.Fatal("session initialization claimed model access")
		}
		if strings.Contains(string(mustJSON(p)), "controlled credentials") {
			t.Fatal("raw authentication output leaked")
		}
	}
}
func TestReadinessServiceDoesNotClaimHealthySystemFromHTTPAlone(t *testing.T) {
	s := &Service{Config: config.Config{EnabledProviders: []domain.AgentProvider{domain.ProviderCodex}, CodexExecutable: "missing-provider-executable"}, DatabaseCheck: func(context.Context) error { return io.EOF }}
	r := s.Report(context.Background(), false)
	if r.Ready || r.Database.State != "error" || r.Providers[0].Installed.State != "not_installed" {
		t.Fatal(r)
	}
	if !s.probeMu.TryLock() {
		t.Fatal("lock")
	}
	done := make(chan struct{})
	go func() { s.Report(context.Background(), true); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("cached report blocked behind another probe")
	}
	s.probeMu.Unlock()
}

func TestReadyNeedsNoModelTest(t *testing.T) {
	t.Setenv("ORCH_READINESS_HELPER", "1")
	for _, auth := range []string{"yes", "no"} {
		t.Setenv("ORCH_READINESS_AUTH", auth)
		s := &Service{Config: config.Config{Workspace: t.TempDir(), CodexExecutable: os.Args[0], EnabledProviders: []domain.AgentProvider{domain.ProviderCodex}}, DatabaseCheck: func(context.Context) error { return nil }}
		if r := s.Report(context.Background(), true); r.Ready != (auth == "yes") || r.Providers[0].Model.State != "unverified" {
			t.Errorf("signed in: %s, report = %+v", auth, r)
		}
	}
}

func TestEveryEnabledProviderMustBeReady(t *testing.T) {
	s := &Service{Config: config.Config{Workspace: t.TempDir(), EnabledProviders: []domain.AgentProvider{domain.ProviderCodex, domain.ProviderClaude}}, DatabaseCheck: func(context.Context) error { return nil }, cached: map[domain.AgentProvider]Provider{domain.ProviderCodex: {Name: domain.ProviderCodex, Ready: true}, domain.ProviderClaude: {Name: domain.ProviderClaude, Authentication: Fact{State: "authentication_required"}, Ready: false}}}
	if s.Report(context.Background(), false).Ready {
		t.Fatal("one ready provider hid another provider's authentication failure")
	}
}
