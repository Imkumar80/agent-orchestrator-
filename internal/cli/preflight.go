package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// checkTestCommand finds test commands that cannot start, before an agent uses
// tokens. It runs nothing. A command that it knows nothing about is accepted.
//
// Tests run in a new worktree of repo at commit base, so a path in the command is
// looked up there. With an empty base, paths are not checked.
func checkTestCommand(ctx context.Context, repo, base string, command []string) error {
	if len(command) == 0 || strings.TrimSpace(command[0]) == "" {
		return errors.New("verification command error: the command is empty")
	}
	fail := func(problem string, better []string) error {
		text := fmt.Sprintf("verification command error:\n\n  %s\n\n%s", strings.Join(command, " "), problem)
		if better != nil {
			text += fmt.Sprintf("\n\nDid you mean:\n\n  %s ?", strings.Join(better, " "))
		}
		return errors.New(text)
	}
	name := command[0]
	if words := strings.Fields(name); len(words) > 1 {
		_, whole := exec.LookPath(name)
		if _, first := exec.LookPath(words[0]); whole != nil && first == nil {
			return fail("The command is quoted as one word. Give the program and each argument separately.", append(words, command[1:]...))
		}
	}
	if !filepath.IsAbs(name) && strings.ContainsAny(name, pathSeparators) {
		if base == "" {
			return nil
		}
		found, err := exec.LookPath(filepath.Join(repo, name))
		if err != nil {
			return fail(fmt.Sprintf("%q is not a program in the repository. If the agent has to create it, name the program that runs it first, such as: sh %s", name, filepath.ToSlash(name)), nil)
		}
		path, err := filepath.Rel(repo, found)
		if err != nil {
			return err
		}
		if _, err := git(ctx, repo, "cat-file", "-e", base+":"+filepath.ToSlash(path)); err != nil {
			return fail(fmt.Sprintf("%q is not in the last commit, so it will be missing where the tests run. Commit it, or use its full path.", name), nil)
		}
		return nil
	}
	if _, err := exec.LookPath(name); err != nil {
		if errors.Is(err, os.ErrPermission) {
			return fail(fmt.Sprintf("%q may not be run; check its file permissions.", name), nil)
		}
		if strings.Contains(name, "=") {
			return fail("Variables cannot be set in front of the command. Set them in your terminal first.", nil)
		}
		return fail(fmt.Sprintf("The program %q was not found on PATH.", name), corrected(command))
	}
	// The go command has no plugins, so a word close to one of its own is a typo.
	if strings.TrimSuffix(strings.ToLower(filepath.Base(name)), ".exe") == "go" {
		if len(command) == 1 {
			return fail("\"go\" needs a command.", []string{name, "test", "./..."})
		}
		known := []string{"test", "vet", "build", "run", "generate", "tool", "version", "work", "list", "fmt", "fix", "get", "env", "mod", "install", "clean", "doc", "help", "bug"}
		if !slices.Contains(known, command[1]) {
			for _, word := range known {
				if near(command[1], word) {
					return fail(fmt.Sprintf("\"go\" has no command %q.", command[1]), append([]string{name, word}, command[2:]...))
				}
			}
		}
	}
	return nil
}

// corrected guesses what was meant by a program that does not exist.
func corrected(command []string) []string {
	exists := func(name string) bool { _, err := exec.LookPath(name); return err == nil }
	name, rest := command[0], command[1:]
	if name == "pytest" {
		for _, python := range []string{"python", "python3"} {
			if exists(python) {
				return append([]string{python, "-m", "pytest"}, rest...)
			}
		}
		return nil
	}
	tools := []string{"go", "npm", "node", "npx", "yarn", "pnpm", "cargo", "dotnet", "make", "python", "python3", "pytest", "mvn", "gradle", "ruby", "rake", "php", "composer"}
	if tool, ok := strings.CutSuffix(name, "test"); ok {
		if tool = strings.TrimRight(tool, "-_"); slices.Contains(tools, tool) && exists(tool) {
			return append([]string{tool, "test"}, rest...)
		}
	}
	for _, tool := range tools {
		if near(name, tool) && exists(tool) {
			return append([]string{tool}, rest...)
		}
	}
	return nil
}

// near reports whether one letter is missing, added, wrong or swapped.
func near(a, b string) bool {
	if a == b || min(len(a), len(b)) < 2 {
		return false
	}
	if len(a) > len(b) {
		a, b = b, a
	}
	i := 0
	for i < len(a) && a[i] == b[i] {
		i++
	}
	switch len(b) - len(a) {
	case 0:
		return a[i+1:] == b[i+1:] || i+1 < len(a) && a[i] == b[i+1] && a[i+1] == b[i] && a[i+2:] == b[i+2:]
	case 1:
		return a[i:] == b[i+1:]
	}
	return false
}

// notStarted says what a failed check means for the user.
func notStarted(what string, err error) error {
	return fmt.Errorf("%w\n\n%s was not started. No model tokens were used", err, what)
}

// projectTest returns the test command that setup saved, if root is the
// repository that it was saved for.
func (r Runner) projectTest(root string) []string {
	if r.project == nil || len(r.project.TestCommand) == 0 {
		return nil
	}
	workspace, err := os.Stat(r.project.Workspace)
	if err != nil {
		return nil
	}
	if folder, err := os.Stat(root); err != nil || !os.SameFile(workspace, folder) {
		return nil
	}
	return r.project.TestCommand
}

// detectTest suggests a test command for a project folder, or nothing.
func detectTest(folder string) string {
	for _, known := range [][2]string{{"go.mod", "go test ./..."}, {"Cargo.toml", "cargo test"}, {"pytest.ini", "python -m pytest"}} {
		if _, err := os.Stat(filepath.Join(folder, known[0])); err == nil {
			return known[1]
		}
	}
	return ""
}
