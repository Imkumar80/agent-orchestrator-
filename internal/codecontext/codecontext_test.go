package codecontext

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func repository(t *testing.T, files map[string]string) string {
	t.Helper()
	repo := t.TempDir()
	for name, content := range files {
		full := filepath.Join(repo, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}, {"-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "seed"}} {
		command := exec.Command("git", args...)
		command.Dir = repo
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, output)
		}
	}
	return repo
}

func TestFindSelectsNamedFilesAndSymbols(t *testing.T) {
	long := strings.Repeat("filler line\n", 40)
	repo := repository(t, map[string]string{
		"store/user.go":      "package store\n\ntype UserStore struct{}\n",
		"app/main.go":        long + "use(UserStore{})\n" + long,
		"app/main_test.go":   "testing UserStore\n",
		"docs/notes.md":      "UserStore is documented here\n",
		"other/unrelated.go": "package other\n",
		"big.go":             strings.Repeat("x", maxBytes) + "\n",
	})
	// Uncommitted work is not what the agent sees.
	if err := os.WriteFile(filepath.Join(repo, "store", "user.go"), []byte("uncommitted"), 0o600); err != nil {
		t.Fatal(err)
	}
	const task = "Fix UserStore in store/user.go, not big.go."
	got, err := Find(context.Background(), repo, "HEAD", task)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"store/user.go", "app/main.go", "app/main_test.go"}; !reflect.DeepEqual(got.Files, want) {
		t.Fatalf("files = %v, want %v", got.Files, want)
	}
	for _, want := range []string{"--- store/user.go lines 1-3\npackage store", "--- app/main.go lines 33-49\n"} {
		if !strings.Contains(got.Text, want) {
			t.Errorf("text does not contain %q:\n%s", want, got.Text)
		}
	}
	if strings.Contains(got.Text, "uncommitted") || len(got.Text) > maxBytes+200 {
		t.Errorf("text is uncommitted or too long (%d bytes)", len(got.Text))
	}
	again, err := Find(context.Background(), repo, "HEAD", task)
	if err != nil || again.Text != got.Text {
		t.Errorf("the same task gave a different result: %v", err)
	}
}

func TestFindWithoutCodeNamesIsEmpty(t *testing.T) {
	repo := repository(t, map[string]string{"main.go": "package main // the login is broken\n"})
	got, err := Find(context.Background(), repo, "HEAD", "The login is broken, missingName too")
	if err != nil || got.Text != "" || got.Files != nil {
		t.Fatalf("Find() = %+v, %v", got, err)
	}
}

func TestNamedFiles(t *testing.T) {
	files := []string{"a/run.go", "b/data.go", "c/data.go", "root.go", "xrun.go"}
	for task, want := range map[string][]string{
		"see run.go.":       {"a/run.go"},
		`open b\data.go`:    {"b/data.go"},
		"data.go is broken": nil,
		"root.go":           {"root.go"},
		"version 1.2":       nil,
	} {
		if got := namedFiles(files, task); !reflect.DeepEqual(got, want) {
			t.Errorf("namedFiles(%q) = %v, want %v", task, got, want)
		}
	}
}
