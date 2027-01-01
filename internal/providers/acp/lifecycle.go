package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	protocol "github.com/Imkumar80/agent-orchestrator-/internal/acp"
	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
	diagnosis "github.com/Imkumar80/agent-orchestrator-/internal/failure"
	"github.com/Imkumar80/agent-orchestrator-/internal/ports"
	"github.com/Imkumar80/agent-orchestrator-/internal/process"
	"github.com/Imkumar80/agent-orchestrator-/internal/providers"
	"github.com/Imkumar80/agent-orchestrator-/internal/redact"
)

type turnResult struct {
	result protocol.PromptResult
	err    error
}
type rootResult struct {
	result process.Outcome
	err    error
}
type StopError struct{ Reason protocol.StopReason }

func (e *StopError) Error() string { return "ACP turn did not finish with end_turn" }
func (e *StopError) Unwrap() error { return ErrExecutionFailed }

// context.Canceled is the provider port's confirmed-interruption signal, not a
// generic diagnostic. Preserve Is/As for other causes without letting cancelled
// protocol/event workers misclassify a failed execution in the session manager.
type executionFailure struct {
	cause  error
	reason string
	forced bool
}

func (e *executionFailure) ProviderFailureReason() string { return e.reason }
func (e *executionFailure) ForcedStop() bool              { return e.forced }

func (e *executionFailure) Error() string { return e.cause.Error() }
func (e *executionFailure) Is(target error) bool {
	return target != context.Canceled && errors.Is(e.cause, target)
}
func (e *executionFailure) As(target any) bool { return errors.As(e.cause, target) }

type reasonedError struct {
	error
	reason string
}

func (e *reasonedError) Unwrap() error                 { return e.error }
func (e *reasonedError) ProviderFailureReason() string { return e.reason }

// launchError is the operating system's refusal to start the agent's program.
type launchError struct{ error }

func (e *launchError) Unwrap() error { return e.error }

const forcedStopCode = "forced_stop_without_protocol_confirmation"

// failureReason describes a failure for people. The only agent text it uses is
// the message of an RPC error; the session manager redacts and bounds it.
func failureReason(err error, stop protocol.StopReason) string {
	method := ""
	var call *protocol.CallError
	if errors.As(err, &call) {
		method = " during " + call.Method
	}
	var rpc *protocol.RPCError
	var coded *Failure
	errors.As(err, &coded)
	var launch *launchError
	switch {
	case errors.As(err, &rpc):
		return fmt.Sprintf("the agent returned error %d%s: %s", rpc.Code, method, rpc.Message)
	case errors.Is(err, protocol.ErrModelUnavailable):
		return "the agent does not offer the requested model"
	case errors.Is(err, protocol.ErrModeUnavailable):
		return "the agent does not offer the requested mode"
	case errors.Is(err, protocol.ErrThinkingLevelUnavailable):
		return "the agent does not offer the requested thinking level for this model"
	case errors.Is(err, protocol.ErrUnsupported):
		return "the agent does not support the configured auth_method_id or load_session_id"
	case errors.Is(err, protocol.ErrVersionMismatch):
		return "the agent does not support ACP version 1"
	case errors.Is(err, protocol.ErrFrameTooLarge):
		return "an agent message exceeded the configured size limit"
	case errors.Is(err, protocol.ErrBackpressure):
		return "agent output could not be processed in time"
	case errors.Is(err, protocol.ErrProtocol):
		return "the agent sent an invalid protocol message" + method
	case coded != nil && coded.Code == forcedStopCode:
		return "the agent ignored the cancellation request, so its process was terminated"
	case coded != nil && coded.Code == "root_exited_without_prompt_result", errors.Is(err, io.EOF), errors.Is(err, os.ErrClosed):
		return "the agent process ended before finishing" + method
	case errors.Is(err, context.DeadlineExceeded):
		return "the agent did not respond in time" + method
	case errors.As(err, &launch):
		return "the agent's program could not be started: " + process.SystemReason(launch)
	case stop != "":
		return fmt.Sprintf("the agent stopped its turn early (%s)", stop)
	case coded != nil:
		return strings.ReplaceAll(coded.Code, "_", " ")
	}
	return "the agent failed" + method
}

// diagnosed adds a known cause from the agent's error output, if the reason names
// none or only says that the process ended. The caller holds r.mu.
func (r *execution) diagnosed(reason string) string {
	cause, _ := diagnosis.Explain(reason)
	if cause != "" && !strings.Contains(reason, "process ended") && !strings.Contains(reason, "respond in time") {
		return reason
	}
	tail := string(r.stderrTail)
	if r.stderrCut { // Half a line could hold half a key, which redaction misses.
		_, tail, _ = strings.Cut(tail, "\n")
	}
	if line := diagnosis.Diagnostic(tail); line != "" {
		return reason + ": " + line
	}
	return reason
}

func (r *execution) withDiagnostic(reason string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.diagnosed(reason)
}

// Send is the blocking one-turn execution path, also used by Start for the
// initial task. A concurrent foreground prompt or terminal execution is rejected.
func (p *Provider) Send(ctx context.Context, ref ports.SessionRef, input ports.AgentInput) error {
	if err := checkContext(ctx); err != nil {
		return err
	}
	if strings.TrimSpace(input.Text) == "" {
		return errors.New("ACP input text is required")
	}
	r, err := p.get(ref)
	if err != nil {
		return err
	}
	r.mu.Lock()
	if r.finished || r.finalizing {
		r.mu.Unlock()
		return ErrSessionClosed
	}
	if r.pending {
		r.mu.Unlock()
		return protocol.ErrPromptActive
	}
	if r.session == nil {
		r.mu.Unlock()
		return protocol.ErrNotInitialized
	}
	r.pending = true
	r.stage = "prompt_pending"
	session := r.session
	proc := r.proc
	r.mu.Unlock()
	r.acquiredOnce.Do(func() { close(r.promptAcquired) })
	promptCtx, cancelPrompt := context.WithCancel(ctx)
	defer cancelPrompt()
	watchCtx, stopWatch := context.WithCancel(context.Background())
	defer stopWatch()
	turn := make(chan turnResult, 1)
	root := make(chan rootResult, 1)
	go func() {
		result, err := session.Prompt(promptCtx, []protocol.ContentBlock{protocol.Text(input.Text)})
		turn <- turnResult{result, err}
	}()
	go func() { result, err := proc.Wait(watchCtx); root <- rootResult{result, err} }()
	intent := r.intent
	fault := r.faultSignal
	var timer *time.Timer
	var deadline <-chan time.Time
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	var result turnResult
	forced := false
	for {
		select {
		case result = <-turn:
			p.finalize(r, result.result, result.err, forced)
			return p.Wait(context.Background(), ref)
		case exited := <-root:
			if exited.err == nil {
				r.noteRoot(exited.result)
			}
			// Allow an already-written final response and its notification fence
			// to finish; root success alone is not ACP foreground completion.
			grace := time.NewTimer(p.config.DrainTimeout)
			select {
			case result = <-turn:
			case <-grace.C:
				result.err = failure("root_exited_without_prompt_result", exited.result.Err)
			}
			grace.Stop()
			cancelPrompt()
			p.finalize(r, result.result, result.err, forced)
			return p.Wait(context.Background(), ref)
		case <-intent:
			intent = nil
			p.beginProtocolCancel(r, session)
			timer = time.NewTimer(p.config.ShutdownTimeout)
			deadline = timer.C
		case <-fault:
			fault = nil
			forced = true
			cancelPrompt()
			p.finalize(r, protocol.PromptResult{}, failure("event_or_stream_failure", r.failure()), true)
			return p.Wait(context.Background(), ref)
		case <-deadline:
			forced = true
			cancelPrompt()
			p.finalize(r, protocol.PromptResult{}, failure(forcedStopCode, ErrExecutionFailed), true)
			return p.Wait(context.Background(), ref)
		case <-ctx.Done():
			r.requestStop()
			ctx = context.Background() // one cancellation trigger; shutdown is independently bounded
		}
	}
}

func (r *execution) noteRoot(out process.Outcome) {
	r.mu.Lock()
	r.root = out
	r.rootObserved = true
	r.mu.Unlock()
}
func (r *execution) failure() error { r.mu.Lock(); defer r.mu.Unlock(); return r.fault }

func (p *Provider) beginProtocolCancel(r *execution, s *protocol.Session) {
	r.protocolCancelOnce.Do(func() {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), p.config.ShutdownTimeout)
			defer cancel()
			err := s.Cancel(ctx)
			r.mu.Lock()
			r.cancelErr = err
			r.mu.Unlock()
			close(r.cancelDone)
		}()
	})
}

func (p *Provider) finalize(r *execution, result protocol.PromptResult, promptErr error, forced bool) {
	r.finishOnce.Do(func() {
		r.mu.Lock()
		r.finalizing = true
		r.stopReason = result.StopReason
		r.usage = parseUsage(result.Usage)
		proc := r.proc
		client := r.client
		r.mu.Unlock()
		r.nativeOnce.Do(func() { close(r.nativeReady) })
		r.permissionCancel()
		r.startCancel()
		var cleanupErr error
		var releaseErr error
		if proc != nil {
			cleanupErr = errors.Join(cleanupErr, withoutClosed(proc.CloseStdin()))
			if forced || promptErr != nil {
				r.mu.Lock()
				r.terminationFallback = true
				r.mu.Unlock()
				cleanupErr = errors.Join(cleanupErr, withoutDone(proc.Terminate()))
			}
			rootCtx, cancel := context.WithTimeout(context.Background(), p.config.ShutdownTimeout)
			out, waitErr := proc.Wait(rootCtx)
			cancel()
			if waitErr != nil {
				r.mu.Lock()
				r.terminationFallback = true
				r.mu.Unlock()
				cleanupErr = errors.Join(cleanupErr, withoutDone(proc.Terminate()))
				rootCtx, cancel = context.WithTimeout(context.Background(), p.config.ShutdownTimeout)
				out, waitErr = proc.Wait(rootCtx)
				cancel()
			}
			if waitErr == nil {
				r.noteRoot(out)
			} else {
				cleanupErr = errors.Join(cleanupErr, failure("root_wait_unconfirmed", waitErr))
			}
			cleanupCtx, cancel := context.WithTimeout(context.Background(), p.config.ShutdownTimeout)
			cleanup := proc.WaitCleanup(cleanupCtx)
			cancel()
			r.mu.Lock()
			r.cleanup = cleanup
			r.mu.Unlock()
			cleanupErr = errors.Join(cleanupErr, cleanup.Err)
		}
		if client != nil {
			cleanupErr = errors.Join(cleanupErr, withoutClosed(client.Close()))
			ctx, cancel := context.WithTimeout(context.Background(), p.config.DrainTimeout)
			cleanupErr = errors.Join(cleanupErr, client.WaitClosed(ctx))
			cancel()
		} else if r.transport != nil {
			cleanupErr = errors.Join(cleanupErr, withoutClosed(r.transport.Close()))
		}
		// The client channel closes only after its workers finish. Its accepted
		// updates must be consumed before any terminal publication.
		updatesFinished := client == nil
		updatesTruncated := false
		if client != nil {
			timer := time.NewTimer(p.config.DrainTimeout)
			select {
			case <-r.updatesDone:
				updatesFinished = true
			case <-timer.C:
				updatesTruncated = true
				r.fail(failure("event_drain_truncated", context.DeadlineExceeded))
				r.eventCancel()
			}
			timer.Stop()
			if !updatesFinished {
				timer = time.NewTimer(p.config.DrainTimeout)
				select {
				case <-r.updatesDone:
					updatesFinished = true
				case <-timer.C:
				}
				timer.Stop()
				cleanupErr = errors.Join(cleanupErr, failure("event_drain_deadline", context.DeadlineExceeded))
			}
		}
		if proc != nil {
			r.readerResults <- process.ReaderResult{Stream: "stdout"}
			ctx, cancel := context.WithTimeout(context.Background(), p.config.DrainTimeout)
			drain := process.Drain(ctx, r.readerResults, proc.Close, nil, p.config.DrainTimeout)
			cancel()
			releaseErr = withoutClosed(proc.Close())
			cleanupErr = errors.Join(cleanupErr, withoutClosed(drain.Err), releaseErr)
			r.mu.Lock()
			r.cleanup.OutputTruncated = drain.OutputTruncated || updatesTruncated || !updatesFinished
			r.mu.Unlock()
		}
		r.lifetimeCancel()
		r.mu.Lock()
		r.cleanupErr = cleanupErr
		fault := r.fault
		rootKnown := r.rootObserved
		cleanupConfirmed := r.cleanup.Confirmed
		if fault != nil {
			r.cleanup.OutputTruncated = true
		}
		r.mu.Unlock()
		var outcome error
		status := "failed"
		eventType := domain.AgentEventType("process.failed")
		switch {
		case promptErr == nil && result.StopReason.Completed() && fault == nil && rootKnown:
			status = "completed"
			eventType = "process.completed"
		case promptErr == nil && result.StopReason == protocol.Cancelled && stopped(r.intent) && fault == nil && rootKnown && cleanupConfirmed && cleanupErr == nil:
			status = "interrupted"
			eventType = "process.interrupted"
			outcome = context.Canceled
		default:
			outcome = failure("execution_failed", errors.Join(ErrExecutionFailed, promptErr, fault, &StopError{Reason: result.StopReason}))
		}
		if updatesFinished {
			r.mu.Lock()
			errorCode := ""
			if status == "failed" {
				errorCode = "execution_failed"
				var cause *Failure
				if errors.As(errors.Join(fault, promptErr), &cause) {
					errorCode = cause.Code
				}
			}
			payload, _ := json.Marshal(map[string]any{"status": status, "error_code": errorCode, "stop_reason": redact.Event(string(result.StopReason)), "native_session_id": r.ref.NativeProviderSessionID, "root": map[string]any{"observed": r.rootObserved, "succeeded": r.root.Succeeded, "has_exit_code": r.root.HasExitCode, "exit_code": r.root.ExitCode}, "cleanup": map[string]any{"confirmed": r.cleanup.Confirmed, "authoritative": r.cleanup.Authoritative, "termination_requested": r.cleanup.TerminationRequested, "scope": r.cleanup.Scope, "output_truncated": r.cleanup.OutputTruncated}, "cleanup_error": cleanupErr != nil})
			r.mu.Unlock()
			if err := p.publish(r, eventType, payload, true); err != nil {
				outcome = failure("terminal_publication_failed", errors.Join(outcome, err))
			}
		} else {
			outcome = failure("event_consumer_unresolved", errors.Join(outcome, cleanupErr))
		}
		r.eventCancel()
		if r.stopParent != nil {
			r.stopParent()
		}
		r.mu.Lock()
		if outcome != nil && outcome != context.Canceled {
			var coded *Failure
			reason := failureReason(errors.Join(promptErr, fault), result.StopReason)
			if result.StopReason == "" {
				reason = r.diagnosed(reason)
			}
			if count := r.refused.Load(); count > 0 {
				reason += fmt.Sprintf(" after %d permission request(s) were refused by policy %q", count, p.config.PermissionPolicy)
			}
			if r.root.HasExitCode && !r.cleanup.TerminationRequested && r.root.ExitCode != 0 {
				reason += fmt.Sprintf(" (exit status %d)", r.root.ExitCode)
			}
			outcome = &executionFailure{
				cause: outcome, reason: reason,
				forced: errors.As(promptErr, &coded) && coded.Code == forcedStopCode && fault == nil && rootKnown && cleanupConfirmed,
			}
		}
		r.result = outcome
		r.finished = true
		r.stage = "terminal"
		r.pending = false
		// Keep outcome/identity metadata for concurrent and late Wait calls, but
		// do not retain closed protocol clients, process handles or frame buffers.
		if updatesFinished {
			r.client = nil
			r.transport = nil
			r.session = nil
			if releaseErr == nil {
				r.proc = nil
			}
			r.initialization.Raw = nil
			for i := range r.initialization.AuthMethods {
				r.initialization.AuthMethods[i].Raw = nil
				r.initialization.AuthMethods[i].Description = ""
			}
		}
		r.mu.Unlock()
		p.mu.Lock()
		if p.config.LoadSessionID != "" && p.loads[p.config.LoadSessionID] == r.ref.SessionID {
			delete(p.loads, p.config.LoadSessionID)
		}
		p.mu.Unlock()
		close(r.done)
	})
}

func withoutDone(err error) error {
	if errors.Is(err, os.ErrProcessDone) || err == process.ErrTreeCleanupUnconfirmed {
		return nil
	}
	return err
}

// Protocol Close owns the stdout descriptor; subsequent supervisor release
// legitimately reports os.ErrClosed. Preserve every other joined error.
func withoutClosed(err error) error {
	if err == nil {
		return nil
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		var result error
		for _, e := range joined.Unwrap() {
			result = errors.Join(result, withoutClosed(e))
		}
		return result
	}
	if errors.Is(err, os.ErrClosed) {
		return nil
	}
	return err
}

func (p *Provider) consume(r *execution) {
	defer close(r.updatesDone)
	updates := r.client.Updates()
	diagnostics := r.transport.Errors()
	for {
		select {
		case diagnostic, ok := <-diagnostics:
			if !ok {
				diagnostics = nil
				continue
			}
			var stray *protocol.StrayOutputError
			if errors.As(diagnostic, &stray) {
				payload, _ := json.Marshal(map[string]any{"stream": "stdout", "kind": "non_protocol_output", "bytes": stray.Bytes, "data": stray.Text})
				if err := p.publish(r, "provider.output", payload, false); err != nil {
					r.fail(err)
				}
				continue
			}
			r.fail(failure("protocol_diagnostic", diagnostic))
		case update, ok := <-updates:
			if !ok {
				for {
					select {
					case data := <-r.aux:
						if err := p.publish(r, "provider.output", data, false); err != nil {
							r.fail(err)
						}
					default:
						return
					}
				}
			}
			// A load replays its history before it replies, so its updates cannot
			// wait for the reply; the identity is already known.
			native := string(p.config.LoadSessionID)
			if native == "" {
				select {
				case <-r.nativeReady:
				case <-r.eventCtx.Done():
					return
				}
				r.mu.Lock()
				native = r.ref.NativeProviderSessionID
				r.mu.Unlock()
			}
			if string(update.SessionID) != native {
				r.fail(failure("unexpected_native_session_update", protocol.ErrSessionUnknown))
				continue
			}
			r.mu.Lock()
			if r.pending { // Not the replay of a loaded conversation.
				r.estimate.observe(update.Kind, update.Update)
			}
			r.mu.Unlock()
			var value any
			// Opaque extension numbers must retain their JSON lexemes while we
			// recursively filter sensitive keys, without float64 conversion.
			decoder := json.NewDecoder(bytes.NewReader(redact.JSON(update.Update)))
			decoder.UseNumber()
			if err := decoder.Decode(&value); err != nil {
				r.fail(err)
				continue
			}
			payload, _ := json.Marshal(map[string]any{"stream": "stdout", "kind": redact.Event(update.Kind), "data": sanitizeUpdate(update.Kind, value)})
			payload = providers.BoundOutput("stdout", redact.Event(update.Kind), payload)
			if err := p.publish(r, "provider.output", payload, false); err != nil {
				r.fail(err)
			}
		case data := <-r.aux:
			if err := p.publish(r, "provider.output", data, false); err != nil {
				r.fail(err)
			}
		case <-r.eventCtx.Done():
			return
		}
	}
}

func (p *Provider) publish(r *execution, kind domain.AgentEventType, payload []byte, terminal bool) error {
	// Stay below the existing CLI SSE frame limit after JSON-envelope overhead.
	if len(payload) > 1<<20 {
		return failure("event_payload_too_large", protocol.ErrFrameTooLarge)
	}
	r.mu.Lock()
	r.sequence++
	id := fmt.Sprintf("provider-%s-%d", r.ref.SessionID, r.sequence)
	canonical := r.ref.SessionID
	r.mu.Unlock()
	parent := r.eventCtx
	if terminal {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, p.config.EventTimeout)
	defer cancel()
	err := p.config.Publisher.Publish(ctx, domain.AgentEvent{ID: id, SessionID: canonical, Type: kind, Timestamp: time.Now().UTC(), Payload: payload, Terminal: terminal})
	if err != nil {
		return failure("event_publication_failed", err)
	}
	return nil
}

// maxTerminalBytes bounds the command output in one update. JSON can need six bytes for
// one, so this still leaves room for the other fields in an event.
const maxTerminalBytes = 128 << 10

// sanitizeUpdate removes private fields from an update. codex-acp sends command output
// and exit codes only in the _meta of its tool call updates, so exactly those fields are
// copied back, with long output shortened.
func sanitizeUpdate(kind string, value any) any {
	update, _ := value.(map[string]any)
	meta, _ := update["_meta"].(map[string]any)
	value = sanitize(value)
	if kind != "tool_call_update" {
		return value
	}
	kept := map[string]any{}
	output, _ := meta["terminal_output_delta"].(map[string]any)
	data, isText := output["data"].(string)
	if id, ok := output["terminal_id"].(string); ok && isText {
		delta := map[string]any{"data": data, "terminal_id": id}
		if left := len(data) - maxTerminalBytes; left > 0 {
			// Keep the start and more of the end, where failures usually are.
			head := maxTerminalBytes / 3
			delta["data"] = strings.ToValidUTF8(data[:head], "") + fmt.Sprintf("\n[... %d bytes left out ...]\n", left) + strings.ToValidUTF8(data[head+left:], "")
			delta["truncated"] = true
		}
		kept["terminal_output_delta"] = delta
	}
	exit, _ := meta["terminal_exit"].(map[string]any)
	code, isNumber := exit["exit_code"].(json.Number)
	if id, ok := exit["terminal_id"].(string); ok && isNumber {
		kept["terminal_exit"] = map[string]any{"exit_code": code, "terminal_id": id}
	}
	if len(kept) > 0 {
		update["_meta"] = kept
	}
	return value
}

func sanitize(value any) any {
	switch v := value.(type) {
	case map[string]any:
		for k, x := range v {
			switch strings.ToLower(k) {
			case "_meta", "api_key", "apikey", "authorization", "password", "access_token", "refresh_token", "secret", "credentials":
				delete(v, k)
			default:
				v[k] = sanitize(x)
			}
		}
	case []any:
		for i, x := range v {
			v[i] = sanitize(x)
		}
	}
	return value
}
