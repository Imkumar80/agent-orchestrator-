package workspace

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInspectBoundariesAndExactOutput(t *testing.T) {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "result.txt"), []byte("RESULT_OK"), 0600)
	r, err := Inspect(root, "result.txt")
	if err != nil || r.Text != "RESULT_OK" || r.Truncated {
		t.Fatalf("result: %+v %v", r, err)
	}
	r, err = Inspect(root, "")
	if err != nil || len(r.Entries) != 1 {
		t.Fatal(r, err)
	}
	if _, err = Inspect(root, "../outside"); err == nil {
		t.Fatal("traversal accepted")
	}
	if _, err = Inspect(root, root); err == nil {
		t.Fatal("absolute path accepted")
	}
	os.WriteFile(filepath.Join(root, "large.txt"), []byte(strings.Repeat("a", 70000)), 0600)
	r, err = Inspect(root, "large.txt")
	if err != nil || !r.Truncated || len(r.Text) != 65536 {
		t.Fatal("unbounded preview")
	}
	os.WriteFile(filepath.Join(root, "binary"), []byte{0, 1}, 0600)
	if _, err = Inspect(root, "binary"); err == nil {
		t.Fatal("binary accepted")
	}
}
func TestInspectRejectsSymlinkEscape(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(outside, "secret"), []byte("not-visible"), 0600)
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Skipf("host disallows symlinks: %v", err)
	}
	if _, err := Inspect(root, "escape/secret"); err == nil {
		t.Fatal("symlink escaped root")
	}
}
