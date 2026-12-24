package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
)

func TestSlowStartupIsNotARequestTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(400 * time.Millisecond)
		w.WriteHeader(http.StatusAccepted)
		fmt.Fprint(w, `{"accepted":true}`)
	}))
	defer server.Close()
	c, err := New(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	c.http.Transport.(*http.Transport).ResponseHeaderTimeout = 50 * time.Millisecond
	if response, err := c.CreateTask(context.Background(), domain.Task{ID: "slow"}); err != nil || !response.Accepted {
		t.Errorf("slow startup: %v", err)
	}
	if _, err := c.CancelSession(context.Background(), "s"); err != nil {
		t.Errorf("slow cancellation: %v", err)
	}
	if _, err := c.GetSession(context.Background(), "s"); err == nil {
		t.Error("an ordinary request no longer times out")
	}
}

func TestLostConnectionRepeatsTheSameTask(t *testing.T) {
	var calls atomic.Int32
	ids := make(chan string, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Task struct{ ID string } }
		_ = json.NewDecoder(r.Body).Decode(&body)
		ids <- body.Task.ID
		if calls.Add(1) == 1 {
			panic(http.ErrAbortHandler) // Received, but never answered.
		}
		w.WriteHeader(http.StatusAccepted)
		fmt.Fprint(w, `{"accepted":true}`)
	}))
	defer server.Close()
	c, _ := New(server.URL)
	if _, err := c.CreateTask(context.Background(), domain.Task{ID: "once"}); err != nil {
		t.Fatal(err)
	}
	if first, second := <-ids, <-ids; first != "once" || second != "once" {
		t.Errorf("task IDs %q and %q", first, second)
	}
}

func TestStopTaskWaitsForTheSession(t *testing.T) {
	var lookups, cancels atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/sessions/ses-1/cancel":
			cancels.Add(1)
			fmt.Fprint(w, `{"accepted":true}`)
		case r.URL.Query().Get("task_id") == "t 1" && lookups.Add(1) > 2:
			fmt.Fprint(w, `{"sessions":[{"id":"ses-1"}]}`)
		default:
			fmt.Fprint(w, `{"sessions":[]}`)
		}
	}))
	defer server.Close()
	c, _ := New(server.URL)
	if err := c.StopTask(context.Background(), "t 1"); err != nil || cancels.Load() != 1 {
		t.Errorf("error = %v, cancellations = %d", err, cancels.Load())
	}
}
