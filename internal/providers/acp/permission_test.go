package acp

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	protocol "github.com/Imkumar80/agent-orchestrator-/internal/acp"
)

func TestEditsOnlyInside(t *testing.T) {
	parent := t.TempDir()
	root, outside := filepath.Join(parent, "work"), filepath.Join(parent, "work-other")
	for _, dir := range []string{root, outside, filepath.Join(root, "sub")} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name, kind string
		paths      []string
		want       bool
	}{
		{"existing directory", "edit", []string{filepath.Join(root, "sub", "a.go")}, true},
		{"new directories", "edit", []string{filepath.Join(root, "x", "y", "a.go")}, true},
		{"dotted names", "edit", []string{filepath.Join(root, ".github", "a.yml"), filepath.Join(root, "..a")}, true},
		{"no paths", "edit", nil, false},
		{"command", "execute", []string{filepath.Join(root, "a.go")}, false},
		{"unknown kind", "", []string{filepath.Join(root, "a.go")}, false},
		{"delete", "delete", []string{filepath.Join(root, "a.go")}, false},
		{"one outside", "edit", []string{filepath.Join(root, "a.go"), filepath.Join(outside, "a.go")}, false},
		{"traversal", "edit", []string{root + string(filepath.Separator) + filepath.Join("sub", "..", "..", "a.go")}, false},
		{"similar prefix", "edit", []string{filepath.Join(outside, "a.go")}, false},
		{"relative", "edit", []string{"a.go"}, false},
		{"empty path", "edit", []string{""}, false},
		{"the directory's git data", "edit", []string{filepath.Join(root, ".git", "hooks", "pre-commit")}, false},
		{"nested git data, other case", "edit", []string{filepath.Join(root, "sub", ".GIT", "config")}, false},
	}
	if link := filepath.Join(root, "link"); os.Symlink(outside, link) == nil {
		cases = append(cases, struct {
			name, kind string
			paths      []string
			want       bool
		}{"through a link", "edit", []string{filepath.Join(link, "new.go")}, false})
	} else if runtime.GOOS != "windows" {
		t.Error("symlink could not be created")
	}
	for _, test := range cases {
		for _, field := range []string{"locations", "content"} {
			items := []any{}
			for _, path := range test.paths {
				items = append(items, map[string]any{"type": "diff", "path": path})
			}
			raw, _ := json.Marshal(map[string]any{"toolCallId": "t", "kind": test.kind, field: items})
			got := editsOnlyInside(root, permissionToolOf(protocol.PermissionRequest{ToolCall: raw}))
			if got != test.want {
				t.Errorf("%s (%s): allowed = %t", test.name, field, got)
			}
		}
	}
	// A path in one field must not hide a worse one in the other.
	raw, _ := json.Marshal(map[string]any{"toolCallId": "t", "kind": "edit", "locations": []any{map[string]any{"path": filepath.Join(root, "a.go")}}, "content": []any{map[string]any{"type": "diff", "path": filepath.Join(outside, "a.go")}}})
	if editsOnlyInside(root, permissionToolOf(protocol.PermissionRequest{ToolCall: raw})) {
		t.Error("a diff outside the directory was hidden by its location")
	}
}

// The tool calls have the shape that codex-acp 2.18.0 sends.
func TestPermissionPolicyOverTheWire(t *testing.T) {
	for _, test := range []struct {
		name, kind, file string
		policy           PermissionPolicy
		reply, decision  string
	}{
		{"edit, denied by default", "edit", "a.go", "", "selected:reject", "reject_once"},
		{"edit inside", "edit", "a.go", AllowEdits, "selected:allow", "allow_once"},
		{"edit outside", "edit", "../a.go", AllowEdits, "selected:reject", "reject_once"},
		{"command", "execute", "a.go", AllowEdits, "selected:reject", "reject_once"},
	} {
		t.Run(test.name, func(t *testing.T) {
			p, out, request := fixture(t, "permission", func(c *Config) { healthy(c); c.PermissionPolicy = test.policy })
			path := filepath.Join(request.Task.WorkingDirectory, filepath.FromSlash(test.file))
			raw, _ := json.Marshal(map[string]any{"toolCallId": "exec-1", "title": "Editing files", "kind": test.kind, "status": "pending", "locations": []any{map[string]any{"path": path}}, "rawInput": map[string]any{"command": "private-command"}})
			p.config.Environment["ORCH_ACP_TOOL"] = string(raw)
			ref, err := p.Start(bounded(t), request)
			if err != nil {
				t.Fatal(err)
			}
			if err := p.Wait(bounded(t), ref); err != nil {
				t.Fatal(err)
			}
			events, _ := json.Marshal(out.snapshot())
			if !strings.Contains(string(events), "permission:"+test.reply) {
				t.Errorf("the agent did not receive %q", test.reply)
			}
			if !strings.Contains(string(events), `"decision":"`+test.decision+`"`) || strings.Contains(string(events), "private-command") {
				t.Errorf("wrong decision event: %s", events)
			}
		})
	}
}

func TestTurnEndedByARefusalIsAnExplainedFailure(t *testing.T) {
	p, _, request := fixture(t, "permission-stop", healthy)
	ref, err := p.Start(bounded(t), request)
	if err != nil {
		t.Fatal(err)
	}
	err = p.Wait(bounded(t), ref)
	if !errors.Is(err, ErrExecutionFailed) {
		t.Fatalf("a turn the agent gave up was not a failure: %v", err)
	}
	assertReason(t, err, `1 permission request(s) were refused by policy "deny"`)
}

func TestModeSelection(t *testing.T) {
	for _, test := range []struct{ fake, mode, reason string }{
		{"session-modes", "write", ""},
		{"session-modes", "read-only", ""},
		{"session-modes", "full-access", "does not offer the requested mode"},
		{"", "write", "does not offer the requested mode"},
	} {
		p, out, request := fixture(t, test.fake, func(c *Config) { healthy(c); c.Mode = test.mode })
		ref, err := p.Start(bounded(t), request)
		if test.reason != "" {
			if err == nil {
				t.Errorf("mode %q was accepted", test.mode)
			}
			assertReason(t, err, test.reason)
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := p.Wait(bounded(t), ref); err != nil {
			t.Fatal(err)
		}
		events, _ := json.Marshal(out.snapshot())
		if switched := strings.Contains(string(events), "current_mode_update"); switched != (test.mode == "write") {
			t.Errorf("mode %q: switched = %t", test.mode, switched)
		}
	}
}
