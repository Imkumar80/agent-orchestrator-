package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

type testPeer struct {
	conn   net.Conn
	reader *json.Decoder
	writer *json.Encoder
}

func fixture(t *testing.T, config TransportConfig) (*Transport, *testPeer) {
	t.Helper()
	a, b := net.Pipe()
	transport, err := NewTransport(a, config)
	if err != nil {
		t.Fatal(err)
	}
	_ = b.SetDeadline(time.Now().Add(8 * time.Second))
	t.Cleanup(func() {
		_ = transport.Close()
		_ = b.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := transport.WaitClosed(ctx); err != nil {
			t.Error(err)
		}
	})
	return transport, &testPeer{b, json.NewDecoder(b), json.NewEncoder(b)}
}
func (p *testPeer) receive(t *testing.T) envelope {
	t.Helper()
	var e envelope
	if err := p.reader.Decode(&e); err != nil {
		t.Fatal(err)
	}
	return e
}
func (p *testPeer) send(t *testing.T, value any) {
	t.Helper()
	if err := p.writer.Encode(value); err != nil {
		t.Fatal(err)
	}
}
func answer(t *testing.T, p *testPeer, e envelope, result any) {
	t.Helper()
	data, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	p.send(t, envelope{JSONRPC: "2.0", ID: e.ID, Result: data})
}
func deadline(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestTransportConcurrentCorrelationAndSerializedWrites(t *testing.T) {
	transport, peer := fixture(t, TransportConfig{})
	ctx := deadline(t)
	const count = 32
	results := make(chan error, count)
	for i := 0; i < count; i++ {
		go func(i int) {
			var result int
			err := transport.Call(ctx, "echo", map[string]int{"value": i}, &result)
			if err == nil && result != i {
				err = fmt.Errorf("got %d want %d", result, i)
			}
			results <- err
		}(i)
	}
	requests := make([]envelope, count)
	ids := make(map[string]bool)
	for i := range requests {
		requests[i] = peer.receive(t)
		key, _ := idKey(requests[i].ID)
		if ids[key] {
			t.Fatal("duplicate request ID")
		}
		ids[key] = true
	}
	for i := count - 1; i >= 0; i-- {
		var params struct{ Value int }
		_ = json.Unmarshal(requests[i].Params, &params)
		answer(t, peer, requests[i], params.Value)
	}
	for i := 0; i < count; i++ {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
}

func TestTransportBidirectionalRequestsNotificationsAndErrors(t *testing.T) {
	transport, peer := fixture(t, TransportConfig{})
	ctx := deadline(t)
	notified := make(chan string, 1)
	transport.HandleNotification("notice", func(_ context.Context, raw json.RawMessage) error { notified <- string(raw); return nil })
	transport.HandleRequest("client/reverse", func(ctx context.Context, _ json.RawMessage) (any, *RPCError) {
		var r string
		if err := transport.Call(ctx, "nested", nil, &r); err != nil {
			return nil, &RPCError{Code: InternalError, Message: err.Error()}
		}
		return r, nil
	})
	peer.send(t, envelope{JSONRPC: "2.0", Method: "notice", Params: json.RawMessage(`{"extension":true}`)})
	select {
	case raw := <-notified:
		if !strings.Contains(raw, "extension") {
			t.Fatal(raw)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	peer.send(t, envelope{JSONRPC: "2.0", ID: json.RawMessage(`"agent-1"`), Method: "client/reverse"})
	nested := peer.receive(t)
	if nested.Method != "nested" {
		t.Fatal(nested)
	}
	answer(t, peer, nested, "ok")
	result := peer.receive(t)
	if string(result.ID) != `"agent-1"` || string(result.Result) != `"ok"` {
		t.Fatal(result)
	}
	peer.send(t, envelope{JSONRPC: "2.0", ID: json.RawMessage(`7`), Method: "unsupported"})
	result = peer.receive(t)
	if result.Error == nil || result.Error.Code != MethodNotFound {
		t.Fatal(result)
	}
	errResult := make(chan error, 1)
	go func() { errResult <- transport.Call(ctx, "failure", nil, nil) }()
	request := peer.receive(t)
	peer.send(t, envelope{JSONRPC: "2.0", ID: request.ID, Error: &RPCError{Code: -32000, Message: "safe error", Data: json.RawMessage(`{"detail":1}`)}})
	var rpcErr *RPCError
	if !errors.As(<-errResult, &rpcErr) || rpcErr.Code != -32000 || string(rpcErr.Data) != `{"detail":1}` {
		t.Fatal(rpcErr)
	}
}

func TestTransportMalformedAndInvalidMessages(t *testing.T) {
	for _, test := range []struct {
		name, data string
		code       int
	}{
		{"json", "{nope}\n", ParseError}, {"version", "{\"jsonrpc\":\"1.0\",\"method\":\"bad\",\"id\":1}\n", InvalidRequest},
		{"batch", "[]\n", InvalidRequest}, {"both", "{\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{},\"error\":{\"code\":1,\"message\":\"bad\"}}\n", InvalidRequest},
		{"bad ID", "{\"jsonrpc\":\"2.0\",\"method\":\"bad\",\"id\":true}\n", InvalidRequest},
		{"null error code", "{\"jsonrpc\":\"2.0\",\"id\":1,\"error\":{\"code\":null,\"message\":\"bad\"}}\n", InvalidRequest},
		{"invalid UTF8", "{\"jsonrpc\":\"2.0\",\"method\":\"\xff\"}\n", ParseError},
	} {
		t.Run(test.name, func(t *testing.T) {
			transport, peer := fixture(t, TransportConfig{})
			if _, err := io.WriteString(peer.conn, test.data); err != nil {
				t.Fatal(err)
			}
			r := peer.receive(t)
			if r.Error == nil || r.Error.Code != test.code || string(r.ID) != "null" {
				t.Fatal(r)
			}
			select {
			case err := <-transport.Errors():
				if !errors.Is(err, ErrProtocol) {
					t.Fatal(err)
				}
			case <-deadline(t).Done():
				t.Fatal("missing diagnostic")
			}
		})
	}
}

func TestTransportLargeValidFrameAndNotificationOverflow(t *testing.T) {
	transport, peer := fixture(t, TransportConfig{})
	text := strings.Repeat("large", 20000)
	done := make(chan error, 1)
	go func() {
		var got string
		err := transport.Call(deadline(t), "large", map[string]string{"text": text}, &got)
		if err == nil && got != text {
			err = errors.New("large result corrupted")
		}
		done <- err
	}()
	r := peer.receive(t)
	answer(t, peer, r, text)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	limited, p := fixture(t, TransportConfig{QueueCapacity: 1})
	entered := make(chan struct{})
	limited.HandleNotification("blocked", func(ctx context.Context, _ json.RawMessage) error { close(entered); <-ctx.Done(); return ctx.Err() })
	p.send(t, envelope{JSONRPC: "2.0", Method: "blocked"})
	<-entered
	p.send(t, envelope{JSONRPC: "2.0", Method: "queued"})
	p.send(t, envelope{JSONRPC: "2.0", Method: "excess"})
	select {
	case <-limited.Done():
	case <-deadline(t).Done():
		t.Fatal("notification overflow did not terminate")
	}
	if !errors.Is(limited.Err(), ErrBackpressure) {
		t.Fatal(limited.Err())
	}
}

func TestTransportUnknownAndLateResponses(t *testing.T) {
	transport, peer := fixture(t, TransportConfig{})
	ctx := deadline(t)
	peer.send(t, envelope{JSONRPC: "2.0", ID: json.RawMessage(`"unknown"`), Result: json.RawMessage(`null`)})
	select {
	case err := <-transport.Errors():
		if !errors.Is(err, ErrUnknownResponse) {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	done := make(chan error, 1)
	callCtx, cancel := context.WithCancel(ctx)
	go func() { done <- transport.Call(callCtx, "cancelled", nil, nil) }()
	request := peer.receive(t)
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	transport.mu.Lock()
	pending := len(transport.pending)
	transport.mu.Unlock()
	if pending != 0 {
		t.Fatal("cancelled call leaked pending entry")
	}
	answer(t, peer, request, nil)
	select {
	case err := <-transport.Errors():
		if !errors.Is(err, ErrUnknownResponse) {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func TestTransportEOFAndCloseFailPendingCalls(t *testing.T) {
	for _, eof := range []bool{false, true} {
		t.Run(fmt.Sprint(eof), func(t *testing.T) {
			transport, peer := fixture(t, TransportConfig{})
			done := make(chan error, 1)
			go func() { done <- transport.Call(deadline(t), "pending", nil, nil) }()
			peer.receive(t)
			if eof {
				_ = peer.conn.Close()
			} else {
				_ = transport.Close()
			}
			if err := <-done; !errors.Is(err, ErrClosed) {
				t.Fatal(err)
			}
			if err := transport.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestTransportCancellationWhileWriteBlockedAndPendingLimit(t *testing.T) {
	a, b := net.Pipe()
	stream := &observedWrite{Conn: a, entered: make(chan struct{})}
	transport, err := NewTransport(stream, TransportConfig{MaxPending: 1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = transport.Close()
		_ = b.Close()
		if err := transport.WaitClosed(deadline(t)); err != nil {
			t.Error(err)
		}
	})
	ctx, cancel := context.WithCancel(deadline(t))
	done := make(chan error, 1)
	go func() { done <- transport.Call(ctx, "blocked", map[string]string{"data": "value"}, nil) }()
	select {
	case <-stream.entered:
	case <-deadline(t).Done():
		t.Fatal("writer did not enter blocked call")
	}
	if err := transport.Call(deadline(t), "excess", nil, nil); !errors.Is(err, ErrBackpressure) {
		t.Fatal(err)
	}
	// A cancelled caller must return even if the underlying write cannot yet finish.
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	transport.mu.Lock()
	pending := len(transport.pending)
	transport.mu.Unlock()
	if pending != 0 {
		t.Fatal(pending)
	}
}

type observedWrite struct {
	net.Conn
	entered chan struct{}
	once    sync.Once
}

func (s *observedWrite) Write(p []byte) (int, error) {
	s.once.Do(func() { close(s.entered) })
	return s.Conn.Write(p)
}

func TestTransportFrameBoundsAndTruncatedEOF(t *testing.T) {
	for _, test := range []struct {
		name, data string
		want       error
	}{
		{"oversize", strings.Repeat("x", 260) + "\n", ErrFrameTooLarge},
		{"truncated", `{"jsonrpc":"2.0","method":"x"}`, ErrProtocol},
	} {
		t.Run(test.name, func(t *testing.T) {
			transport, peer := fixture(t, TransportConfig{MaxFrameBytes: 128})
			_, _ = io.WriteString(peer.conn, test.data)
			_ = peer.conn.Close()
			select {
			case <-transport.Done():
			case <-deadline(t).Done():
				t.Fatal("connection did not terminate")
			}
			if !errors.Is(transport.Err(), test.want) {
				t.Fatal(transport.Err())
			}
		})
	}
	transport, _ := fixture(t, TransportConfig{MaxFrameBytes: 128})
	if err := transport.Notify(deadline(t), "large", map[string]string{"text": strings.Repeat("x", 200)}); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatal(err)
	}
}

func TestTransportRepeatedCyclesReleaseOwnedGoroutines(t *testing.T) {
	for i := 0; i < 30; i++ {
		a, b := net.Pipe()
		transport, err := NewTransport(a, TransportConfig{})
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		for j := 0; j < 4; j++ {
			wg.Add(1)
			go func() { defer wg.Done(); _ = transport.Close() }()
		}
		wg.Wait()
		_ = b.Close()
		if err := transport.WaitClosed(deadline(t)); err != nil {
			t.Fatal(err)
		}
		if _, open := <-transport.Errors(); open {
			t.Fatal("diagnostic channel not released")
		}
	}
}

type brokenStream struct {
	read  *io.PipeReader
	write *io.PipeWriter
}

func (s brokenStream) Read(p []byte) (int, error) { return s.read.Read(p) }
func (s brokenStream) Write([]byte) (int, error)  { return 0, io.ErrClosedPipe }
func (s brokenStream) Close() error               { return errors.Join(s.read.Close(), s.write.Close()) }
func TestTransportBrokenPipe(t *testing.T) {
	r, w := io.Pipe()
	transport, err := NewTransport(brokenStream{r, w}, TransportConfig{})
	if err != nil {
		t.Fatal(err)
	}
	defer transport.Close()
	if err := transport.Call(deadline(t), "broken", nil, nil); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal(err)
	}
	if err := transport.WaitClosed(deadline(t)); err != nil {
		t.Fatal(err)
	}
}
