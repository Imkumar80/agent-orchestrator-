package acp

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// A controlled ACP agent hosted by the test binary. No installed agent, account,
// network, shell or model is involved. All protocol state is on this one loop.
func TestACPAgent(t *testing.T) {
	if os.Getenv("ORCH_ACP_AGENT") != "1" {
		return
	}
	mode := os.Getenv("ORCH_ACP_MODE")
	native := "native-independent"
	encoder := json.NewEncoder(os.Stdout)
	send := func(value any) {
		if err := encoder.Encode(value); err != nil {
			os.Exit(0)
		}
	}
	reply := func(id json.RawMessage, result any) {
		send(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	}
	rpcError := func(id json.RawMessage, code int, message string) {
		send(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": message}})
	}
	update := func(kind string, fields map[string]any) {
		fields["sessionUpdate"] = kind
		send(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": native, "update": fields}})
	}
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 4096), 8<<20)
	var pending json.RawMessage
	authenticated := false
	selected := "strong"
	chosen := map[string]string{"model": "gemini-helium", "thought_level": "high", "mode": "default"}
	permissionAnswered, cancelRequested := false, false
	for scanner.Scan() {
		var message struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
			Result json.RawMessage `json:"result"`
			Error  json.RawMessage `json:"error"`
		}
		if json.Unmarshal(scanner.Bytes(), &message) != nil {
			os.Exit(3)
		}
		switch message.Method {
		case "initialize":
			var init struct {
				ProtocolVersion int            `json:"protocolVersion"`
				Capabilities    map[string]any `json:"clientCapabilities"`
			}
			_ = json.Unmarshal(message.Params, &init)
			if init.ProtocolVersion != 1 || len(init.Capabilities) != 0 {
				rpcError(message.ID, -32602, "unexpected client capabilities")
				continue
			}
			switch mode {
			case "init-timeout":
				if marker := os.Getenv("ORCH_ACP_INIT_MARKER"); marker != "" {
					if err := os.WriteFile(marker, []byte("ready"), 0600); err != nil {
						os.Exit(13)
					}
				}
				continue
			case "init-exit":
				os.Exit(7)
			case "bad-initialize":
				reply(message.ID, map[string]any{})
				continue
			case "bad-json":
				fmt.Fprintln(os.Stdout, "not-json")
				continue
			}
			version := 1
			if mode == "wrong-version" {
				version = 2
			}
			reply(message.ID, map[string]any{"protocolVersion": version, "agentInfo": map[string]any{"name": "controlled-agent", "version": "1"}, "agentCapabilities": map[string]any{"loadSession": mode != "no-load"}, "authMethods": []any{map[string]any{"id": "explicit", "name": "Explicit fake authentication", "type": "agent"}}})
		case "authenticate":
			var params struct {
				Method string `json:"methodId"`
			}
			_ = json.Unmarshal(message.Params, &params)
			authenticated = params.Method == "explicit"
			reply(message.ID, map[string]any{})
		case "session/new", "session/load":
			if expected := os.Getenv("ORCH_ACP_EXPECT_CWD"); expected != "" {
				var params struct {
					CWD string `json:"cwd"`
				}
				_ = json.Unmarshal(message.Params, &params)
				if params.CWD != expected {
					rpcError(message.ID, -32602, "incorrect session cwd")
					continue
				}
			}
			if mode == "auth-required" && !authenticated {
				rpcError(message.ID, -32000, "authentication required")
				continue
			}
			if mode == "session-error" || mode == "expired-load" {
				rpcError(message.ID, -32002, "native conversation unavailable")
				continue
			}
			if mode == "empty-native" {
				reply(message.ID, map[string]any{"sessionId": " "})
				continue
			}
			if message.Method == "session/load" {
				var params struct {
					Session string `json:"sessionId"`
				}
				_ = json.Unmarshal(message.Params, &params)
				native = params.Session
				history, _ := strconv.Atoi(os.Getenv("ORCH_ACP_HISTORY"))
				for i := range history {
					update("agent_message_chunk", map[string]any{"content": map[string]any{"type": "text", "text": fmt.Sprintf("n-%d", i)}})
				}
				update("agent_message_chunk", map[string]any{"content": map[string]any{"type": "text", "text": "loaded history"}})
				reply(message.ID, map[string]any{})
			} else if mode == "session-modes" {
				reply(message.ID, map[string]any{"sessionId": native, "modes": map[string]any{"currentModeId": "read-only", "availableModes": []any{map[string]any{"id": "read-only", "name": "Read-only"}, map[string]any{"id": "write", "name": "Write"}}}})
			} else if strings.HasPrefix(mode, "models") {
				reply(message.ID, map[string]any{"sessionId": native, "configOptions": modelOptions("strong")})
			} else if strings.HasPrefix(mode, "thinking") {
				reply(message.ID, map[string]any{"sessionId": native, "configOptions": antigravityOptions(mode, chosen)})
			} else {
				reply(message.ID, map[string]any{"sessionId": native})
			}
		case "session/set_mode":
			var params struct {
				Session string `json:"sessionId"`
				Mode    string `json:"modeId"`
			}
			_ = json.Unmarshal(message.Params, &params)
			if params.Session != native || params.Mode != "write" {
				rpcError(message.ID, -32602, "wrong mode")
				continue
			}
			update("current_mode_update", map[string]any{"currentModeId": params.Mode})
			reply(message.ID, map[string]any{})
		case "session/set_config_option":
			var params struct {
				Session string `json:"sessionId"`
				Config  string `json:"configId"`
				Value   string `json:"value"`
			}
			_ = json.Unmarshal(message.Params, &params)
			if strings.HasPrefix(mode, "thinking") && params.Session == native && chosen[params.Config] != "" {
				if mode != "thinking-ignored" {
					chosen[params.Config] = params.Value
				}
				reply(message.ID, map[string]any{"configOptions": antigravityOptions(mode, chosen)})
				continue
			}
			if params.Session != native || params.Config != "model-id" {
				rpcError(message.ID, -32602, "wrong configuration target")
				continue
			}
			if mode != "models-ignored" {
				selected = params.Value
			}
			reply(message.ID, map[string]any{"configOptions": modelOptions(selected)})
		case "session/prompt":
			pending = message.ID
			if mode == "opaque-numbers" {
				opaque := json.RawMessage(os.Getenv("ORCH_ACP_OPAQUE_JSON"))
				if !json.Valid(opaque) {
					os.Exit(14)
				}
				update("future_variant", map[string]any{"opaque": opaque})
				update("tool_call", map[string]any{"toolCallId": "numeric-tool", "status": "in_progress", "opaque": opaque})
				reply(pending, map[string]any{"stopReason": "end_turn"})
				pending = nil
				continue
			}
			if mode == "launch" {
				text, _ := json.Marshal(map[string]any{"args": os.Args[2:], "custom": os.Getenv("ORCH_CUSTOM"), "openai": os.Getenv("OPENAI_API_KEY"), "marker": os.Getenv("AGENT_ORCHESTRATOR_SESSION")})
				update("agent_message_chunk", map[string]any{"content": map[string]any{"type": "text", "text": string(text)}})
				reply(pending, map[string]any{"stopReason": "end_turn"})
				pending = nil
				continue
			}
			if mode == "usage-updates" { // Two requests of 300 and 400 tokens, then it waits.
				text := map[string]any{"content": map[string]any{"type": "text", "text": "x"}}
				for _, used := range []int{250, 300, 350, 400} {
					update("usage_update", map[string]any{"used": used, "size": 1000})
					if used%100 == 50 {
						update("agent_message_chunk", text)
					}
				}
				continue
			}
			if mode == "process-exit" {
				_, _ = os.Stderr.WriteString(os.Getenv("ORCH_ACP_LAST_WORDS"))
				os.Exit(9)
			}
			if mode == "stdout-eof" {
				_ = os.Stdout.Close()
				continue
			}
			if mode == "prompt-rpc-error" {
				update("agent_message_chunk", map[string]any{"content": map[string]any{"type": "text", "text": "before error"}})
				rpcError(pending, -32001, "controlled remote error")
				pending = nil
				continue
			}
			if fields := strings.Fields(mode); len(fields) == 2 && fields[0] == "flood" {
				n, _ := strconv.Atoi(fields[1])
				for i := range n {
					update("agent_message_chunk", map[string]any{"content": map[string]any{"type": "text", "text": fmt.Sprintf("n-%d", i)}})
				}
				reply(pending, map[string]any{"stopReason": "end_turn"})
				pending = nil
				continue
			}
			switch mode {
			case "stray-line":
				fmt.Fprintln(os.Stdout, "npm notice a new version is available")
			case "malformed-line":
				fmt.Fprintln(os.Stdout, `{"jsonrpc":"2.0",`)
				continue
			case "large-update":
				size, _ := strconv.Atoi(os.Getenv("ORCH_ACP_SIZE"))
				update("agent_message_chunk", map[string]any{"content": map[string]any{"type": "text", "text": strings.Repeat("a", size)}})
			case "terminal-output":
				for _, fields := range codexTerminalUpdates() {
					update(fields["sessionUpdate"].(string), fields)
				}
			}
			if mode == "wrong-native" {
				native = "foreign-session"
			}
			if mode == "permission" || mode == "permission-stop" || mode == "permission-cancel" || mode == "permission-unknown" {
				if mode == "permission-unknown" {
					send(map[string]any{"jsonrpc": "2.0", "id": "permission-1", "method": "session/request_permission", "params": map[string]any{"sessionId": native, "toolCall": map[string]any{"toolCallId": "tool-1"}, "options": []any{map[string]any{"optionId": "allow", "name": "unknown option", "kind": "future_kind"}}}})
					continue
				}
				tool := json.RawMessage(`{"toolCallId":"tool-1"}`)
				if custom := os.Getenv("ORCH_ACP_TOOL"); custom != "" {
					tool = json.RawMessage(custom)
				}
				send(map[string]any{"jsonrpc": "2.0", "id": "permission-1", "method": "session/request_permission", "params": map[string]any{"sessionId": native, "toolCall": tool, "options": []any{map[string]any{"optionId": "always", "name": "Always", "kind": "allow_always"}, map[string]any{"optionId": "allow", "name": "Allow once", "kind": "allow_once"}, map[string]any{"optionId": "reject", "name": "Reject once", "kind": "reject_once"}}}})
				continue
			}
			count := 3
			if mode == "burst" {
				count = 10000
			}
			for i := 0; i < count; i++ {
				update("agent_message_chunk", map[string]any{"content": map[string]any{"type": "text", "text": fmt.Sprintf("chunk-%d", i)}})
			}
			if mode == "wait" || mode == "ignore-cancel" || mode == "cancel-race" {
				continue
			}
			if mode == "stderr-flood" {
				_, _ = os.Stderr.WriteString(strings.Repeat("diagnostic SECRET-STDERR\n", 10000))
			}
			if mode == "descendant" {
				marker := filepath.Join(os.Getenv("ORCH_ACP_MARKERS"), "child")
				child := exec.Command(os.Args[0], "-test.run=^TestACPDescendant$")
				child.Env = append(os.Environ(), "ORCH_ACP_CHILD_MARKER="+marker)
				child.Stdout, child.Stderr = os.Stdout, os.Stderr
				if err := child.Start(); err != nil {
					os.Exit(11)
				}
				tick := time.NewTicker(time.Millisecond)
				deadline := time.NewTimer(2 * time.Second)
				waiting := true
				for waiting {
					select {
					case <-tick.C:
						if _, err := os.Stat(marker); err == nil {
							waiting = false
						}
					case <-deadline.C:
						os.Exit(12)
					}
				}
				tick.Stop()
				deadline.Stop()
			}
			update("tool_call", map[string]any{"toolCallId": "tool-1", "status": "in_progress", "authorization": "SECRET-AUTH"})
			update("tool_call_update", map[string]any{"toolCallId": "tool-1", "status": "completed"})
			update("future_variant", map[string]any{"opaque": map[string]any{"x": 1}, "_meta": map[string]any{"password": "SECRET-META"}})
			if mode == "echo" {
				var params struct {
					Prompt []struct {
						Text string `json:"text"`
					} `json:"prompt"`
				}
				_ = json.Unmarshal(message.Params, &params)
				update("agent_message_chunk", map[string]any{"content": map[string]any{"type": "text", "text": params.Prompt[0].Text}})
			}
			if mode == "missing-stop" {
				reply(pending, map[string]any{})
			} else {
				reason := "end_turn"
				switch mode {
				case "unknown-stop":
					reason = "future_reason"
				case "refusal":
					reason = "refusal"
				case "max-tokens":
					reason = "max_tokens"
				case "max-requests":
					reason = "max_turn_requests"
				}
				result := map[string]any{"stopReason": reason}
				if usage := os.Getenv("ORCH_ACP_USAGE"); usage != "" {
					result["usage"] = json.RawMessage(usage)
				}
				if strings.HasPrefix(mode, "models") {
					update("agent_message_chunk", map[string]any{"content": map[string]any{"type": "text", "text": "ran on " + selected}})
				}
				if strings.HasPrefix(mode, "thinking") {
					update("agent_message_chunk", map[string]any{"content": map[string]any{"type": "text", "text": fmt.Sprintf("ran on %s, %s, %s", chosen["model"], chosen["thought_level"], chosen["mode"])}})
				}
				reply(pending, result)
			}
			pending = nil
		case "session/cancel":
			if mode == "permission-cancel" {
				cancelRequested = true
				if !permissionAnswered {
					continue
				}
			}
			if mode == "ignore-cancel" || pending == nil {
				continue
			}
			reason := "cancelled"
			if mode == "cancel-race" {
				reason = "end_turn"
			}
			result := map[string]any{"stopReason": reason}
			if usage := os.Getenv("ORCH_ACP_USAGE"); usage != "" {
				result["usage"] = json.RawMessage(usage)
			}
			reply(pending, result)
			pending = nil
		case "":
			if (mode == "permission" || mode == "permission-stop" || mode == "permission-cancel" || mode == "permission-unknown") && pending != nil {
				var result struct {
					Outcome struct{ Outcome, OptionID string }
				}
				_ = json.Unmarshal(message.Result, &result)
				text := "permission:" + result.Outcome.Outcome + ":" + result.Outcome.OptionID
				if len(message.Error) > 0 {
					text = "permission:error"
				}
				update("agent_message_chunk", map[string]any{"content": map[string]any{"type": "text", "text": text}})
				permissionAnswered = true
				if mode == "permission-stop" { // As Codex does when a command is declined.
					reply(pending, map[string]any{"stopReason": "cancelled"})
					pending = nil
					continue
				}
				if mode == "permission-cancel" && cancelRequested {
					reply(pending, map[string]any{"stopReason": "cancelled"})
					pending = nil
				}
				if mode != "permission-cancel" {
					reply(pending, map[string]any{"stopReason": "end_turn"})
					pending = nil
				}
			}
		default:
			rpcError(message.ID, -32601, "unsupported fake method")
		}
	}
	os.Exit(0)
}

// codexTerminalUpdates has the shapes that codex-acp 2.18.0 sends to a client without
// terminal capabilities: a command with a terminal, then a file read without one.
// Everything that contains SECRET is added here and must not be published.
func codexTerminalUpdates() []map[string]any {
	size, _ := strconv.Atoi(os.Getenv("ORCH_ACP_SIZE"))
	output := func(id, data string) map[string]any {
		return map[string]any{"data": data, "terminal_id": id, "password": "SECRET-1", "unknown": map[string]any{"x": "SECRET-2"}}
	}
	return []map[string]any{
		{"sessionUpdate": "tool_call", "toolCallId": "cmd", "kind": "execute", "title": "go test", "status": "in_progress",
			"rawInput": map[string]any{"command": "go test", "cwd": "/work"},
			"content":  []any{map[string]any{"type": "terminal", "terminalId": "cmd", "_meta": map[string]any{"terminal_output_delta": output("cmd", "SECRET-3")}}},
			"_meta":    map[string]any{"terminal_info": map[string]any{"cwd": "SECRET-4", "terminal_id": "cmd"}, "terminal_output_delta": output("cmd", "SECRET-5")}},
		{"sessionUpdate": "tool_call_update", "toolCallId": "cmd",
			"_meta": map[string]any{"terminal_output_delta": output("cmd", "ok line 1\n"), "api_key": "SECRET-6", "jetbrains": map[string]any{"air": "SECRET-7"}}},
		{"sessionUpdate": "tool_call_update", "toolCallId": "cmd", "status": "failed",
			"_meta": map[string]any{"terminal_exit": map[string]any{"exit_code": 3, "signal": nil, "terminal_id": "cmd", "secret": "SECRET-8"}}},
		{"sessionUpdate": "tool_call_update", "toolCallId": "read", "status": "completed", "rawOutput": map[string]any{"exit_code": 0},
			"_meta": map[string]any{"terminal_output_delta": output("read", "START"+strings.Repeat(os.Getenv("ORCH_ACP_TEXT"), size)+"END")}},
		// Wrong types, the wrong level and the wrong kind of update.
		{"sessionUpdate": "tool_call_update", "toolCallId": "bad",
			"_meta": map[string]any{"terminal_output_delta": map[string]any{"data": map[string]any{"x": "SECRET-9"}, "terminal_id": "bad"},
				"terminal_exit": map[string]any{"exit_code": "SECRET-10", "terminal_id": "bad"}}},
		{"sessionUpdate": "tool_call_update", "toolCallId": "bad",
			"_meta": map[string]any{"terminal_output_delta": "SECRET-11", "terminal_exit": map[string]any{"exit_code": 1, "terminal_id": []any{"SECRET-12"}}}},
		{"sessionUpdate": "tool_call_update", "toolCallId": "bad",
			"rawOutput": map[string]any{"_meta": map[string]any{"terminal_output_delta": output("bad", "SECRET-13")}}},
		{"sessionUpdate": "future_variant", "_meta": map[string]any{"terminal_output_delta": output("bad", "SECRET-14")}},
	}
}

// modelOptions mixes a non-select option with grouped values, as ACP permits.
func modelOptions(current string) []any {
	return []any{
		map[string]any{"id": "fast", "name": "Fast", "type": "boolean", "currentValue": true},
		map[string]any{"id": "model-id", "name": "Model", "category": "model", "type": "select", "currentValue": current, "options": []any{
			map[string]any{"group": "g", "name": "Models", "options": []any{map[string]any{"value": "strong", "name": "Strong"}, map[string]any{"value": "cheap", "name": "Cheap"}}},
		}},
	}
}

// antigravityOptions has the shape that Antigravity CLI 1.6.2 sends. In the mode
// "thinking-late" only the model gemini-4-hydrogen has thinking levels.
func antigravityOptions(mode string, chosen map[string]string) []any {
	option := func(id string, values ...string) any {
		options := []any{}
		for _, value := range values {
			options = append(options, map[string]any{"value": value, "name": value})
		}
		return map[string]any{"id": id, "name": id, "category": id, "type": "select", "currentValue": chosen[id], "options": options}
	}
	options := []any{option("model", "gemini-helium", "gemini-4-hydrogen"), option("mode", "default", "accept-edits", "auto", "plan")}
	if mode != "thinking-late" || chosen["model"] == "gemini-4-hydrogen" {
		options = append(options, option("thought_level", "low", "medium", "high", "xhigh"))
	}
	return options
}

func TestACPDescendant(t *testing.T) {
	if marker := os.Getenv("ORCH_ACP_CHILD_MARKER"); marker != "" {
		if err := os.WriteFile(marker, []byte("ready"), 0600); err != nil {
			os.Exit(2)
		}
		for {
			time.Sleep(time.Hour)
		}
	}
}
