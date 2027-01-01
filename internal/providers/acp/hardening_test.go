package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	protocol "github.com/Imkumar80/agent-orchestrator-/internal/acp"
	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
	"github.com/Imkumar80/agent-orchestrator-/internal/ports"
)

func healthy(c *Config) {
	c.StartupTimeout, c.ShutdownTimeout, c.DrainTimeout, c.EventTimeout = 5*time.Second, 2*time.Second, 2*time.Second, time.Second
}

// numbered returns the "n-<i>" texts in the order they were published.
func numbered(t *testing.T, out *capture) []string {
	t.Helper()
	var texts []string
	for _, event := range out.snapshot() {
		var payload struct {
			Data struct{ Content struct{ Text string } }
		}
		if json.Unmarshal(event.Payload, &payload) == nil && strings.HasPrefix(payload.Data.Content.Text, "n-") {
			texts = append(texts, payload.Data.Content.Text)
		}
	}
	return texts
}

func assertNumbered(t *testing.T, texts []string, want int) {
	t.Helper()
	if len(texts) != want {
		t.Fatalf("%d of %d updates were delivered", len(texts), want)
	}
	for i, text := range texts {
		if text != fmt.Sprintf("n-%d", i) {
			t.Fatalf("update %d is %q; order was lost", i, text)
		}
	}
}

func TestUpdateBurstsAreDeliveredInOrder(t *testing.T) {
	for _, test := range []struct {
		updates, buffer int
		delay           time.Duration
	}{{300, 64, 0}, {1000, 64, 0}, {20000, 64, 0}, {1000, 1, 0}, {600, 8, 2 * time.Millisecond}} {
		t.Run(fmt.Sprintf("%d updates, buffer %d, delay %s", test.updates, test.buffer, test.delay), func(t *testing.T) {
			p, out, request := fixture(t, fmt.Sprintf("flood %d", test.updates), func(c *Config) { healthy(c); c.Buffer = test.buffer })
			if test.delay > 0 { // A consumer that is slower than the agent, but alive.
				out.hook = func(context.Context, domain.AgentEvent) error { time.Sleep(test.delay); return nil }
			}
			// The context given to Start covers the whole run, not only its start.
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			ref, err := p.Start(ctx, request)
			if err != nil {
				t.Fatal(err)
			}
			if err := p.Wait(ctx, ref); err != nil {
				t.Fatalf("a healthy agent was failed: %v (backpressure %t)", err, errors.Is(err, protocol.ErrBackpressure))
			}
			assertNumbered(t, numbered(t, out), test.updates)
		})
	}
}

func TestLoadReplaysLongHistory(t *testing.T) {
	for _, updates := range []int{500, 1000, 10000} {
		t.Run(strconv.Itoa(updates), func(t *testing.T) {
			p, out, request := fixture(t, "", func(c *Config) {
				healthy(c)
				c.LoadSessionID = "existing-conversation"
				c.Environment["ORCH_ACP_HISTORY"] = strconv.Itoa(updates)
			})
			// The context given to Start covers the whole run, not only its start.
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			ref, err := p.Start(ctx, request)
			if err != nil {
				t.Fatal(err)
			}
			if err := p.Wait(ctx, ref); err != nil {
				t.Fatal(err)
			}
			assertNumbered(t, numbered(t, out), updates)
		})
	}
}

func TestStrayOutputIsReportedButMalformedMessagesFail(t *testing.T) {
	p, out, request := fixture(t, "stray-line", healthy)
	ref, err := p.Start(bounded(t), request)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Wait(bounded(t), ref); err != nil {
		t.Fatalf("a log line on stdout failed the turn: %v", err)
	}
	reported := false
	for _, event := range out.snapshot() {
		reported = reported || strings.Contains(string(event.Payload), "non_protocol_output") && strings.Contains(string(event.Payload), "npm notice")
	}
	if !reported {
		t.Error("the stray line was dropped silently")
	}

	p, _, request = fixture(t, "malformed-line", healthy)
	if ref, err = p.Start(bounded(t), request); err != nil {
		t.Fatal(err)
	}
	err = p.Wait(bounded(t), ref)
	if !errors.Is(err, protocol.ErrProtocol) {
		t.Fatalf("a malformed protocol message was accepted: %v", err)
	}
	assertReason(t, err, "invalid protocol message")
}

// Only a line that names a known cause is taken from the agent's error output.
func TestEndedAgentSaysWhy(t *testing.T) {
	for output, want := range map[string]string{
		"notes about the task\nAPI Error: 401 Unauthorized\nmore notes\n":  "API Error: 401 Unauthorized",
		"API Error: 429 Too Many Requests\n":                              "429 Too Many Requests",
		"notes about the task\n":                                          "",
		strings.Repeat("x", 9000) + " 401 Unauthorized half a line\ny\n": "",
	} {
		p, _, request := fixture(t, "process-exit", func(c *Config) { c.Environment["ORCH_ACP_LAST_WORDS"] = output })
		ref, err := p.Start(bounded(t), request)
		if err == nil {
			err = p.Wait(bounded(t), ref)
		}
		assertReason(t, err, "process ended before finishing")
		var reason ports.ProviderFailureReason
		errors.As(err, &reason)
		text := reason.ProviderFailureReason()
		if !strings.Contains(text, want) || strings.Contains(text, "notes") || want == "" && strings.Contains(text, "401") {
			t.Errorf("reason = %q, want %q", text, want)
		}
	}
}

func assertReason(t *testing.T, err error, want string) {
	t.Helper()
	var reason ports.ProviderFailureReason
	if !errors.As(err, &reason) || !strings.Contains(reason.ProviderFailureReason(), want) {
		t.Errorf("failure reason of %v does not contain %q", err, want)
	}
}

func TestMessageSizeLimits(t *testing.T) {
	const limit = 2 << 20
	// The fake's envelope is a little over 150 bytes around the text.
	for _, test := range []struct {
		name string
		size int
		ok   bool
	}{{"above the event limit", 1200000, true}, {"just below the message limit", limit - 400, true}, {"above the message limit", limit + 1, false}} {
		t.Run(test.name, func(t *testing.T) {
			p, out, request := fixture(t, "large-update", func(c *Config) {
				healthy(c)
				c.MaxMessageBytes = limit
				c.Environment["ORCH_ACP_SIZE"] = strconv.Itoa(test.size)
			})
			ref, err := p.Start(bounded(t), request)
			if err != nil {
				t.Fatal(err)
			}
			err = p.Wait(bounded(t), ref)
			if test.ok != (err == nil) {
				t.Fatalf("Wait = %v", err)
			}
			if !test.ok {
				if !errors.Is(err, protocol.ErrFrameTooLarge) {
					t.Fatal(err)
				}
				assertReason(t, err, "size limit")
				return
			}
			marked := false
			for _, event := range out.snapshot() {
				if len(event.Payload) > 1<<20 {
					t.Fatalf("an event of %d bytes was published", len(event.Payload))
				}
				marked = marked || strings.Contains(string(event.Payload), `"truncated":true`)
			}
			if !marked {
				t.Error("nothing says that the output was shortened")
			}
		})
	}
}

func TestFailuresNameTheirCause(t *testing.T) {
	for mode, want := range map[string]string{
		"prompt-rpc-error": "error -32001 during session/prompt: controlled remote error",
		"process-exit":     "process ended before finishing",
		"max-tokens":       "max_tokens",
	} {
		t.Run(mode, func(t *testing.T) {
			p, _, request := fixture(t, mode, healthy)
			ref, err := p.Start(bounded(t), request)
			if err != nil {
				t.Fatal(err)
			}
			assertReason(t, p.Wait(bounded(t), ref), want)
		})
	}
	t.Run("startup", func(t *testing.T) {
		p, _, request := fixture(t, "session-error", healthy)
		_, err := p.Start(bounded(t), request)
		assertReason(t, err, "error -32002 during session/new")
	})
}

func TestIgnoredCancellationIsAForcedStop(t *testing.T) {
	for mode, want := range map[string]bool{"ignore-cancel": true, "prompt-rpc-error": false} {
		p, out, request := fixture(t, mode, nil)
		stream, err := out.Subscribe(bounded(t), request.SessionID)
		if err != nil {
			t.Fatal(err)
		}
		ref, err := p.Start(bounded(t), request)
		if err != nil {
			t.Fatal(err)
		}
		if want {
			waitUpdate(t, stream)
			if err := p.RequestInterrupt(bounded(t), ref); err != nil {
				t.Fatal(err)
			}
		}
		var forced ports.ProviderForcedStop
		if err := p.Wait(bounded(t), ref); !errors.As(err, &forced) || forced.ForcedStop() != want {
			t.Errorf("%s: forced stop of %v, want %t", mode, err, want)
		}
	}
}

func TestEndedExecutionsAreBounded(t *testing.T) {
	p, _, request := fixture(t, "", healthy)
	for i := range keptOutcomes + 8 {
		request.SessionID = domain.SessionID(fmt.Sprintf("ended-%d", i))
		ref, err := p.Start(bounded(t), request)
		if err != nil {
			t.Fatal(err)
		}
		p.Release(ref) // Still running, or at most just ended.
		if err := p.Wait(bounded(t), ref); err != nil {
			t.Fatal(err)
		}
		p.Release(ref)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.runs) > keptOutcomes {
		t.Errorf("%d ended executions are retained", len(p.runs))
	}
}

func TestProcessThatCannotStartIsAnError(t *testing.T) {
	p, _, request := fixture(t, "", healthy)
	p.config.Executable = filepath.Join(t.TempDir(), "uninstalled") // After the setup check.
	_, err := p.Start(bounded(t), request)
	if err == nil {
		t.Fatal("started a program that does not exist")
	}
	var reason ports.ProviderFailureReason
	if !errors.As(err, &reason) || !strings.Contains(reason.ProviderFailureReason(), "could not be started: ") || strings.Contains(reason.ProviderFailureReason(), "uninstalled") {
		t.Fatalf("reason = %v, want the system's error without the path", reason)
	}
}
