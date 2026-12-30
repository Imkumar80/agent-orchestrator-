package cli

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Imkumar80/agent-orchestrator-/internal/cli/client"
	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
)

func watch(t *testing.T, handler http.HandlerFunc) error {
	t.Helper()
	interval, patience := runPollInterval, runPollPatience
	runPollInterval, runPollPatience = 5*time.Millisecond, 100*time.Millisecond
	t.Cleanup(func() { runPollInterval, runPollPatience = interval, patience })
	server := httptest.NewServer(handler)
	defer server.Close()
	c, _ := client.New(server.URL)
	_, _, _, err := waitForSession(context.Background(), c, "ses", func(domain.TokenUsage) bool { return false })
	return err
}

func TestWatchingSurvivesAShortServerFailure(t *testing.T) {
	var calls atomic.Int32
	err := watch(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) < 5 {
			http.Error(w, "busy", http.StatusServiceUnavailable)
			return
		}
		writeRunSession(w, domain.SessionCompleted)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestWatchingStopsTheAgentWhenTheServerKeepsFailing(t *testing.T) {
	var cancels atomic.Int32
	err := watch(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/cancel") {
			cancels.Add(1)
		}
		http.Error(w, "broken", http.StatusInternalServerError)
	})
	if err == nil || cancels.Load() != 1 || !strings.Contains(err.Error(), "may still be running") {
		t.Fatalf("error = %v, cancellations = %d", err, cancels.Load())
	}
}
