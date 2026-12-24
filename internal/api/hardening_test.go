package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
)

func streamBody(t *testing.T, handler http.Handler, during func()) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	response, done := httptest.NewRecorder(), make(chan struct{})
	go func() {
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/sessions/ses/events", nil).WithContext(ctx))
		close(done)
	}()
	if during != nil {
		during()
	}
	<-done
	if ctx.Err() != nil {
		t.Fatal("the stream did not end on its own")
	}
	return response.Body.String()
}

func TestSSEEndsForEndedSessions(t *testing.T) {
	t.Run("with queued events", func(t *testing.T) {
		handler, _, sessions, publisher := newTestHandler(t)
		sessions.values["ses"] = validSession("ses", domain.SessionCompleted)
		publisher.stream.events <- streamTestEvent("evt-1", "provider.output", []byte(`{}`))
		body := streamBody(t, handler, nil)
		if !strings.Contains(body, "id: evt-1\n") || strings.Count(body, "event: session.ended\n") != 1 || !strings.Contains(body, `"status":"completed"`) || !strings.Contains(body, `"terminal":true`) {
			t.Fatal(body)
		}
	})
	t.Run("with a queued terminal event", func(t *testing.T) {
		handler, _, sessions, publisher := newTestHandler(t)
		sessions.values["ses"] = validSession("ses", domain.SessionCompleted)
		terminal := streamTestEvent("evt-end", "process.completed", []byte(`{}`))
		terminal.Terminal = true
		publisher.stream.events <- terminal
		if body := streamBody(t, handler, nil); strings.Contains(body, "session.ended") || !strings.Contains(body, "evt-end") {
			t.Fatalf("want exactly one terminal event: %s", body)
		}
	})
	t.Run("ending while subscribed without an event", func(t *testing.T) {
		handler, _, sessions, publisher := newTestHandler(t)
		sessions.values["ses"] = validSession("ses", domain.SessionRunning)
		body := streamBody(t, handler, func() {
			<-publisher.requested
			time.Sleep(100 * time.Millisecond)
			_, _ = sessions.Interrupt(context.Background(), "ses")
		})
		if !strings.Contains(body, "event: session.ended\n") || !strings.Contains(body, `"status":"interrupted"`) {
			t.Fatal(body)
		}
	})
}

func TestSSETellsSlowClientsWhyTheyWereDisconnected(t *testing.T) {
	handler, _, sessions, publisher := newTestHandler(t)
	sessions.values["ses"] = validSession("ses", domain.SessionRunning)
	body := streamBody(t, handler, func() {
		<-publisher.requested
		publisher.stream.finish(errors.New("subscriber too slow"))
	})
	if !strings.Contains(body, "event: stream.disconnected\n") || !strings.Contains(body, "subscriber too slow") {
		t.Fatal(body)
	}
}

func TestGuardHosts(t *testing.T) {
	const loopback, network = "127.0.0.1:8080", "0.0.0.0:8080"
	for _, test := range []struct {
		address, host string
		want          bool
	}{
		{loopback, "127.0.0.1:8080", true}, {loopback, "localhost:8080", true}, {loopback, "[::1]:8080", true}, {loopback, "LOCALHOST", true},
		{loopback, "", false}, {loopback, "evil.example", false}, {loopback, "localhost.evil.example", false}, {loopback, "10.0.0.5:8080", false},
		{loopback, "user@127.0.0.1", false}, {loopback, "0.0.0.0:8080", false},
		{network, "10.0.0.5:8080", true}, {network, "evil.example:8080", false},
		{"build.internal:8080", "build.internal:8080", true}, {"build.internal:8080", "evil.example:8080", false},
	} {
		if got := newGuard(nil, test.address, "").allowsHost(test.host); got != test.want {
			t.Errorf("listening on %s, Host %q: allowed = %t", test.address, test.host, got)
		}
	}
}

func TestNetworkAddressNeedsAToken(t *testing.T) {
	coordinator := mustCoordinator(t, &fakeCoordinator{})
	_, _, sessions, events := newTestHandler(t)
	dependencies := Dependencies{Coordinator: coordinator, Sessions: sessions, Events: events, ExecutionContext: context.Background()}
	for _, address := range []string{":8080", "0.0.0.0:8080", "192.168.1.5:8080"} {
		if _, err := NewServer(Config{Address: address}, dependencies); !errors.Is(err, ErrInvalidConfig) {
			t.Errorf("%s without a token: %v", address, err)
		}
	}
}
