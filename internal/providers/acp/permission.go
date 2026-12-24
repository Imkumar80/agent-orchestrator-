package acp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	protocol "github.com/Imkumar80/agent-orchestrator-/internal/acp"
)

// refuse declines one request. ACP reserves the outcome "cancelled" for a
// cancelled turn, and agents abandon the turn when they receive it, so it is
// only used when the agent offers no way to decline.
func refuse(request protocol.PermissionRequest) protocol.PermissionOutcome {
	return choose(request, "reject_once")
}

func choose(request protocol.PermissionRequest, kind string) protocol.PermissionOutcome {
	for _, option := range request.Options {
		if option.Kind == kind {
			return protocol.PermissionOutcome{Outcome: "selected", OptionID: option.OptionID}
		}
	}
	return protocol.PermissionOutcome{Outcome: "cancelled"}
}

type permissionTool struct {
	ID        string `json:"toolCallId"`
	Kind      string `json:"kind"`
	Locations []struct {
		Path string `json:"path"`
	} `json:"locations"`
	Content []struct {
		Type string `json:"type"`
		Path string `json:"path"`
	} `json:"content"`
}

// editsOnlyInside reports whether a request is a file edit that names all its
// files and keeps them inside the directory. It relies on the agent's own
// description, so it decides consent; it does not sandbox the agent.
func editsOnlyInside(directory string, tool permissionTool) bool {
	if tool.Kind != "edit" {
		return false
	}
	var paths []string
	for _, item := range tool.Locations {
		paths = append(paths, item.Path)
	}
	for _, item := range tool.Content {
		if item.Type == "diff" {
			paths = append(paths, item.Path)
		}
	}
	root, err := filepath.EvalSymlinks(directory)
	if err != nil || len(paths) == 0 {
		return false
	}
	for _, path := range paths {
		if !editable(root, path) {
			return false
		}
	}
	return true
}

func editable(root, path string) bool {
	if !filepath.IsAbs(path) {
		return false
	}
	// A new file does not exist yet, so resolve the links of its closest parent.
	existing, missing := filepath.Clean(path), ""
	for {
		if _, err := os.Lstat(existing); err == nil {
			break
		}
		parent := filepath.Dir(existing)
		if parent == existing {
			return false
		}
		missing = filepath.Join(filepath.Base(existing), missing)
		existing = parent
	}
	real, err := filepath.EvalSymlinks(existing)
	if err != nil {
		return false
	}
	relative, err := filepath.Rel(root, filepath.Join(real, missing))
	if err != nil || !filepath.IsLocal(relative) {
		return false
	}
	for _, part := range strings.Split(relative, string(filepath.Separator)) {
		// Git runs hooks and configured commands from here, outside any review.
		if strings.EqualFold(strings.TrimRight(part, ". "), ".git") {
			return false
		}
	}
	return true
}

func permissionToolOf(request protocol.PermissionRequest) permissionTool {
	var tool permissionTool
	if json.Unmarshal(request.ToolCall, &tool) != nil {
		return permissionTool{}
	}
	return tool
}
