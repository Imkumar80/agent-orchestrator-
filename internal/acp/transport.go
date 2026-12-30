// Package acp implements the stable ACP v1 client protocol over injected streams.
// It owns no OS process and makes no process-cleanup claims.
package acp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/Imkumar80/agent-orchestrator-/internal/redact"
)

// Stream.Close must unblock Read and Write. Adapters supply stdio plumbing or
// another cancellable stream; an arbitrary blocking io.Reader is insufficient.
type Stream interface {
	io.Reader
	io.Writer
	io.Closer
}

type TransportConfig struct {
	MaxFrameBytes int
	// StallTimeout bounds how long a full queue may make no progress. Until then
	// the transport stops reading, so the peer is slowed down by its own pipe.
	StallTimeout   time.Duration
	QueueCapacity  int
	MaxPending     int
	RequestWorkers int
}

type RequestHandler func(context.Context, json.RawMessage) (any, *RPCError)
type NotificationHandler func(context.Context, json.RawMessage) error
type reply struct {
	result json.RawMessage
	err    error
}
type outbound struct {
	data    []byte
	ctx     context.Context
	done    chan error
	prepare func() ([]byte, error)
}

// wireResult is private to protocol responses that need a final decision at
// serialized dispatch (permissions). Preparation runs on the single writer;
// no user callback or network operation runs while holding session locks.
type wireResult interface {
	prepareWire() (any, *RPCError)
	finish()
}

// Transport reads independently of callbacks and writes. Queues and concurrent
// callbacks are bounded. Notification handlers run serially, in wire order.
type Transport struct {
	stream         Stream
	config         TransportConfig
	ctx            context.Context
	cancel         context.CancelFunc
	done           chan struct{}
	exited         chan struct{}
	errors         chan error
	writes         chan outbound
	requests       chan envelope
	notifications  chan envelope
	mu             sync.Mutex
	writeMu        sync.Mutex
	pending        map[string]chan reply
	handlers       map[string]RequestHandler
	notifyHandlers map[string]NotificationHandler
	err            error
	closeErr       error
	once           sync.Once
	sequence       atomic.Uint64
	wg             sync.WaitGroup
}

func NewTransport(stream Stream, config TransportConfig) (*Transport, error) {
	if stream == nil {
		return nil, errors.New("ACP stream is required")
	}
	if config.MaxFrameBytes == 0 {
		config.MaxFrameBytes = DefaultMaxFrameBytes
	}
	if config.StallTimeout == 0 {
		config.StallTimeout = 4 * time.Second
	}
	if config.QueueCapacity == 0 {
		config.QueueCapacity = 64
	}
	if config.MaxPending == 0 {
		config.MaxPending = 128
	}
	if config.RequestWorkers == 0 {
		config.RequestWorkers = 4
	}
	if config.StallTimeout < 0 || config.MaxFrameBytes < 128 || config.MaxFrameBytes > 64<<20 || config.QueueCapacity < 1 || config.MaxPending < 1 || config.RequestWorkers < 1 || config.RequestWorkers > 64 {
		return nil, errors.New("invalid ACP transport bounds")
	}
	ctx, cancel := context.WithCancel(context.Background())
	t := &Transport{stream: stream, config: config, ctx: ctx, cancel: cancel, done: make(chan struct{}), exited: make(chan struct{}), errors: make(chan error, config.QueueCapacity), writes: make(chan outbound, config.QueueCapacity), requests: make(chan envelope, config.QueueCapacity), notifications: make(chan envelope, config.QueueCapacity), pending: make(map[string]chan reply), handlers: make(map[string]RequestHandler), notifyHandlers: make(map[string]NotificationHandler)}
	t.wg.Add(3 + config.RequestWorkers)
	go t.readLoop()
	go t.writeLoop()
	go t.notificationLoop()
	for i := 0; i < config.RequestWorkers; i++ {
		go t.requestLoop()
	}
	go func() { t.wg.Wait(); close(t.errors); close(t.exited) }()
	return t, nil
}

func (t *Transport) HandleRequest(method string, h RequestHandler) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.handlers[method] = h
}
func (t *Transport) HandleNotification(method string, h NotificationHandler) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.notifyHandlers[method] = h
}
func (t *Transport) Errors() <-chan error  { return t.errors }
func (t *Transport) Done() <-chan struct{} { return t.done }
func (t *Transport) Err() error            { t.mu.Lock(); defer t.mu.Unlock(); return t.err }

func (t *Transport) fail(err error) {
	t.once.Do(func() {
		t.mu.Lock()
		t.err = errors.Join(ErrClosed, err)
		for key, ch := range t.pending {
			ch <- reply{err: t.err}
			delete(t.pending, key)
		}
		t.mu.Unlock()
		t.cancel()
		close(t.done)
		closeErr := t.stream.Close()
		t.mu.Lock()
		t.closeErr = closeErr
		t.mu.Unlock()
	})
}

// Close releases protocol resources only. Handlers must honor their context;
// WaitClosed allows a caller to bound waiting for callback termination.
func (t *Transport) Close() error {
	t.fail(ErrClosed)
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.closeErr
}
func (t *Transport) WaitClosed(ctx context.Context) error {
	if ctx == nil {
		return errors.New("nil context")
	}
	select {
	case <-t.exited:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (t *Transport) diagnostic(err error) {
	select {
	case t.errors <- err:
	default:
		t.fail(errors.Join(ErrBackpressure, err))
	}
}

// stray reports output that is not JSON-RPC at all, such as a log line. It is
// never fatal: a report that does not fit in the queue is dropped.
func (t *Transport) stray(frame []byte) {
	text := redact.Event(string(frame)) // Before the cut, which could leave part of a key.
	if len(text) > 500 {
		text = text[:500]
	}
	select {
	case t.errors <- &StrayOutputError{Bytes: len(frame), Text: strings.ToValidUTF8(text, "")}:
	default:
	}
}

// enqueue applies backpressure when the queue is full. Only a queue that makes
// no progress for the whole stall timeout ends the connection.
func (t *Transport) enqueue(queue chan<- envelope, e envelope) bool {
	select {
	case queue <- e:
		return true
	case <-t.done:
		return false
	default:
	}
	timer := time.NewTimer(t.config.StallTimeout)
	defer timer.Stop()
	select {
	case queue <- e:
		return true
	case <-t.done:
	case <-timer.C:
		t.fail(ErrBackpressure)
	}
	return false
}

func (t *Transport) send(ctx context.Context, e envelope) error {
	if ctx == nil {
		return errors.New("nil context")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	data, err := json.Marshal(e)
	if err != nil {
		return err
	}
	if len(data) > t.config.MaxFrameBytes {
		return ErrFrameTooLarge
	}
	w := outbound{data: append(data, '\n'), ctx: ctx, done: make(chan error, 1)}
	if e.source != nil {
		w.prepare = func() ([]byte, error) {
			var err error
			value, rpcErr := e.source.prepareWire()
			e.Error = rpcErr
			if rpcErr == nil {
				e.Result, err = json.Marshal(value)
			} else {
				e.Result = nil
			}
			if err != nil {
				return nil, err
			}
			encoded, err := json.Marshal(e)
			if err != nil {
				return nil, err
			}
			if len(encoded) > t.config.MaxFrameBytes {
				return nil, ErrFrameTooLarge
			}
			return append(encoded, '\n'), nil
		}
	}
	select {
	case <-t.done:
		return t.Err()
	default:
	}
	select {
	case t.writes <- w:
	case <-ctx.Done():
		return ctx.Err()
	case <-t.done:
		return t.Err()
	}
	select {
	case err := <-w.done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	case <-t.done:
		return t.Err()
	}
}

func (t *Transport) Call(ctx context.Context, method string, params any, result any) error {
	if ctx == nil {
		return errors.New("nil context")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if method == "" {
		return ErrProtocol
	}
	p, err := marshalParams(params)
	if err != nil {
		return err
	}
	n := t.sequence.Add(1)
	if n == 0 {
		t.fail(errors.New("ACP request ID exhausted"))
		return t.Err()
	}
	id, _ := json.Marshal("acp-" + strconv.FormatUint(n, 10))
	key, _ := idKey(id)
	ch := make(chan reply, 1)
	t.mu.Lock()
	if t.err != nil {
		err = t.err
	} else if len(t.pending) >= t.config.MaxPending {
		err = ErrBackpressure
	} else {
		t.pending[key] = ch
	}
	t.mu.Unlock()
	if err != nil {
		return err
	}
	defer func() { t.mu.Lock(); delete(t.pending, key); t.mu.Unlock() }()
	if err = t.send(ctx, envelope{JSONRPC: "2.0", ID: id, Method: method, Params: p}); err != nil {
		return &CallError{Method: method, Err: err}
	}
	select {
	case r := <-ch:
		if r.err != nil {
			return &CallError{Method: method, Err: r.err}
		}
		if result == nil {
			return nil
		}
		if err := json.Unmarshal(r.result, result); err != nil {
			return fmt.Errorf("decode %s response: %w", method, err)
		}
		return nil
	case <-ctx.Done():
		return &CallError{Method: method, Err: ctx.Err()}
	}
}

func (t *Transport) Notify(ctx context.Context, method string, params any) error {
	if method == "" {
		return ErrProtocol
	}
	p, err := marshalParams(params)
	if err != nil {
		return err
	}
	return t.send(ctx, envelope{JSONRPC: "2.0", Method: method, Params: p})
}

// flushNotifications is used by the typed client after a prompt response. All
// earlier wire notifications were queued before response correlation, so this
// barrier prevents returning a turn result ahead of its accepted updates. It
// must never be called from a notification handler itself.
func (t *Transport) flushNotifications(ctx context.Context) error {
	barrier := make(chan struct{})
	select {
	case t.notifications <- envelope{barrier: barrier}:
	case <-ctx.Done():
		return ctx.Err()
	case <-t.done:
		return t.Err()
	}
	select {
	case <-barrier:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-t.done:
		return t.Err()
	}
}

func marshalParams(params any) (json.RawMessage, error) {
	if params == nil {
		return nil, nil
	}
	p, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	trimmed := bytes.TrimSpace(p)
	if len(trimmed) == 0 || (trimmed[0] != '{' && trimmed[0] != '[') {
		return nil, fmt.Errorf("%w: parameters must be object or array", ErrProtocol)
	}
	return p, nil
}

func (t *Transport) writeLoop() {
	defer t.wg.Done()
	for {
		select {
		case <-t.done:
			return
		case w := <-t.writes:
			if err := w.ctx.Err(); err != nil {
				w.done <- err
				continue
			}
			if w.prepare != nil {
				var err error
				w.data, err = w.prepare()
				if err != nil {
					w.done <- err
					t.fail(err)
					return
				}
			}
			t.writeMu.Lock()
			data := w.data
			var err error
			for len(data) > 0 {
				var n int
				n, err = t.stream.Write(data)
				if err != nil {
					break
				}
				if n <= 0 {
					err = io.ErrShortWrite
					break
				}
				data = data[n:]
			}
			t.writeMu.Unlock()
			w.done <- err
			if err != nil {
				t.fail(fmt.Errorf("write ACP frame: %w", err))
				return
			}
		}
	}
}

func (t *Transport) readLoop() {
	defer t.wg.Done()
	r := bufio.NewReaderSize(t.stream, 4096)
	for {
		var frame []byte
		for {
			part, err := r.ReadSlice('\n')
			if len(frame)+len(part) > t.config.MaxFrameBytes+1 {
				t.fail(ErrFrameTooLarge)
				return
			}
			frame = append(frame, part...)
			if err == bufio.ErrBufferFull {
				continue
			}
			if err != nil {
				if len(frame) > 0 {
					err = errors.Join(ErrProtocol, err)
				}
				t.fail(err)
				return
			}
			break
		}
		frame = bytes.TrimSuffix(frame, []byte{'\n'})
		trimmed := bytes.TrimSpace(frame)
		if len(trimmed) == 0 {
			continue
		}
		if trimmed[0] != '{' && trimmed[0] != '[' {
			t.stray(trimmed)
			continue
		}
		e, err := decodeEnvelope(frame)
		if err != nil {
			t.diagnostic(err)
			code := InvalidRequest
			if !json.Valid(frame) || !utf8.Valid(frame) {
				code = ParseError
			}
			// Error replies are written by the independent bounded writer queue.
			data, _ := json.Marshal(envelope{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &RPCError{Code: code, Message: "Invalid protocol message"}})
			select {
			case t.writes <- outbound{data: append(data, '\n'), ctx: t.ctx, done: make(chan error, 1)}:
			default:
				t.fail(ErrBackpressure)
				return
			}
			continue
		}
		if e.Method == "" {
			key, _ := idKey(e.ID)
			t.mu.Lock()
			ch := t.pending[key]
			if ch != nil {
				delete(t.pending, key)
			}
			t.mu.Unlock()
			if ch == nil {
				t.diagnostic(ErrUnknownResponse)
				continue
			}
			var remoteErr error
			if e.Error != nil {
				remoteErr = e.Error
			}
			ch <- reply{result: e.Result, err: remoteErr}
			continue
		}
		queue := t.notifications
		if e.ID != nil {
			queue = t.requests
		}
		if !t.enqueue(queue, e) {
			return
		}
	}
}

func (t *Transport) requestLoop() {
	defer t.wg.Done()
	for {
		select {
		case <-t.done:
			return
		case e := <-t.requests:
			t.mu.Lock()
			h := t.handlers[e.Method]
			t.mu.Unlock()
			var result any
			rpcErr := &RPCError{Code: MethodNotFound, Message: "Method not found"}
			if h != nil {
				result, rpcErr = h(t.ctx, e.Params)
			}
			if rpcErr != nil && !validErrorCode(rpcErr.Code) {
				rpcErr = &RPCError{Code: InternalError, Message: "Invalid handler error code"}
			}
			response := envelope{JSONRPC: "2.0", ID: e.ID, Error: rpcErr}
			if rpcErr == nil {
				var err error
				if source, ok := result.(wireResult); ok {
					response.source = source
				} else {
					response.Result, err = json.Marshal(result)
				}
				if err != nil {
					response.Error = &RPCError{Code: InternalError, Message: "Cannot encode handler result"}
					response.Result = nil
				}
			}
			err := t.send(t.ctx, response)
			if response.source != nil {
				response.source.finish()
			}
			if err != nil {
				t.fail(err)
				return
			}
		}
	}
}

func (t *Transport) notificationLoop() {
	defer t.wg.Done()
	for {
		select {
		case <-t.done:
			return
		case e := <-t.notifications:
			if e.barrier != nil {
				close(e.barrier)
				continue
			}
			t.mu.Lock()
			h := t.notifyHandlers[e.Method]
			t.mu.Unlock()
			if h == nil {
				continue
			}
			if err := h(t.ctx, e.Params); err != nil {
				t.fail(err)
				return
			}
		}
	}
}
