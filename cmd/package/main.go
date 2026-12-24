// Command package builds local release archives. It never publishes or changes Git state.
package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"time"
)

type fileRecord struct {
	Path   string `json:"path"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}
type manifest struct {
	FormatVersion int          `json:"format_version"`
	Target        string       `json:"target"`
	BuiltAt       time.Time    `json:"built_at_utc"`
	Go            string       `json:"go"`
	SourceMode    string       `json:"source_mode"`
	SourceHead    string       `json:"source_head,omitempty"`
	SourceDirty   *bool        `json:"source_dirty,omitempty"`
	SourceSHA256  string       `json:"source_sha256"`
	Tests         string       `json:"tests"`
	Files         []fileRecord `json:"files"`
}

func main() {
	output := flag.String("out", "", "new output directory; default .dist/releases/local-TIMESTAMP")
	targets := flag.String("targets", "windows/amd64,linux/amd64", "comma-separated compilation targets")
	flag.Parse()
	if flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "unexpected arguments")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := build(ctx, *output, strings.Split(*targets, ",")); err != nil {
		fmt.Fprintln(os.Stderr, "package:", err)
		os.Exit(1)
	}
}

func build(ctx context.Context, output string, targets []string) error {
	root, err := os.Getwd()
	if err != nil {
		return err
	}
	if _, err = os.Stat(filepath.Join(root, "go.mod")); err != nil {
		return errors.New("run the packaging command from the repository root")
	}
	if output == "" {
		output = filepath.Join(root, ".dist", "releases", "local-"+time.Now().UTC().Format("20060102T150405.000000000Z"))
	}
	output, err = filepath.Abs(output)
	if err != nil {
		return err
	}
	if _, err = os.Lstat(output); err == nil {
		return errors.New("refusing to overwrite an existing release directory")
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	targets, err = validateTargets(targets)
	if err != nil {
		return err
	}
	goBinary, err := exec.LookPath("go")
	if err != nil {
		return errors.New("Go must be installed and on PATH")
	}
	hostEnv := buildEnv(runtime.GOOS, runtime.GOARCH)
	for _, args := range [][]string{{"test", "-count=1", "-timeout", "180s", "./..."}, {"vet", "./..."}} {
		if err = run(ctx, root, hostEnv, goBinary, args...); err != nil {
			return err
		}
	}
	version, err := capture(ctx, root, hostEnv, goBinary, "version")
	if err != nil {
		return err
	}
	head := ""
	var dirty *bool
	if git, err := exec.LookPath("git"); err == nil {
		head, err = capture(ctx, root, nil, git, "rev-parse", "HEAD")
		if err != nil {
			return errors.New("cannot record source HEAD")
		}
		status, err := capture(ctx, root, nil, git, "status", "--porcelain")
		if err != nil {
			return errors.New("cannot record source status")
		}
		value := status != ""
		dirty = &value
	}
	digest, err := sourceDigest(root)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(output), 0755); err != nil {
		return err
	}
	if err = os.Mkdir(output, 0755); err != nil {
		return err
	}
	documents := []string{"README.md", "SKILL.md", "docs/release.md", "docs/productization.md", "docs/interactive-tui.md", "docs/memory.md", "docs/recovery.md", "docs/codex-integration.md", "docs/codex-runtime-audit.md", "docs/provider-expansion/SKILL.md", "docs/provider-expansion/acp-v1-foundation.md", "docs/provider-expansion/acp-provider-adapter.md", "docs/provider-expansion/process-supervisor.md", "docs/provider-expansion/claude-integration.md", "docs/provider-expansion/opencode-integration.md", "configs/claude-acp.example.json", "configs/codex-acp.example.json", "configs/opencode-acp.example.json"}
	decisions, err := filepath.Glob(filepath.Join(root, "docs", "decisions", "*.md"))
	if err != nil {
		return err
	}
	for _, path := range decisions {
		rel, _ := filepath.Rel(root, path)
		documents = append(documents, filepath.ToSlash(rel))
	}
	sums := strings.Builder{}
	for _, target := range targets {
		parts := strings.Split(target, "/")
		suffix := ""
		if parts[0] == "windows" {
			suffix = ".exe"
		}
		label := "agent-orchestrator-" + parts[0] + "-" + parts[1]
		stage := filepath.Join(output, label)
		if err = os.Mkdir(stage, 0755); err != nil {
			return err
		}
		env := buildEnv(parts[0], parts[1])
		for _, binary := range []struct{ name, path string }{{"agent-orchestrator", "./cmd/orchestrator"}, {"orchestrator-server", "./cmd/server"}} {
			if err = run(ctx, root, env, goBinary, "build", "-trimpath", "-buildvcs=false", "-o", filepath.Join(stage, binary.name+suffix), binary.path); err != nil {
				return err
			}
		}
		for _, relative := range documents {
			if err = copyDocument(root, stage, relative); err != nil {
				return err
			}
		}
		files, err := records(stage)
		if err != nil {
			return err
		}
		m := manifest{FormatVersion: 1, Target: target, BuiltAt: time.Now().UTC(), Go: version, SourceMode: "local-working-tree", SourceHead: head, SourceDirty: dirty, SourceSHA256: digest, Tests: "host go test -count=1 -timeout 180s ./... and go vet ./... passed; compilation is not runtime verification", Files: files}
		data, err := json.MarshalIndent(m, "", "  ")
		if err != nil {
			return err
		}
		if err = os.WriteFile(filepath.Join(stage, "manifest.json"), append(data, '\n'), 0644); err != nil {
			return err
		}
		archive := filepath.Join(output, label+".zip")
		if err = writeArchive(stage, archive); err != nil {
			return err
		}
		if err = verifyArchive(archive, m); err != nil {
			return err
		}
		sum, err := hashFile(archive)
		if err != nil {
			return err
		}
		fmt.Fprintf(&sums, "%s  %s\n", sum, filepath.Base(archive))
		fmt.Println("Verified", archive)
	}
	if err = os.WriteFile(filepath.Join(output, "SHA256SUMS"), []byte(sums.String()), 0644); err != nil {
		return err
	}
	fmt.Println("Local release ready:", output)
	return nil
}

func validateTargets(targets []string) ([]string, error) {
	allowed := map[string]bool{"windows/amd64": true, "windows/386": true, "windows/arm64": true, "linux/amd64": true, "linux/arm64": true}
	seen := map[string]bool{}
	if len(targets) == 0 {
		return nil, errors.New("at least one target is required")
	}
	for i, target := range targets {
		target = strings.ToLower(strings.TrimSpace(target))
		if !allowed[target] || seen[target] {
			return nil, errors.New("choose distinct supported targets: windows/amd64, windows/386, windows/arm64, linux/amd64, linux/arm64")
		}
		seen[target] = true
		targets[i] = target
	}
	return targets, nil
}
func buildEnv(goos, arch string) []string {
	env := []string{}
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if !strings.EqualFold(key, "GOOS") && !strings.EqualFold(key, "GOARCH") && !strings.EqualFold(key, "CGO_ENABLED") {
			env = append(env, entry)
		}
	}
	return append(env, "GOOS="+goos, "GOARCH="+arch, "CGO_ENABLED=0")
}
func run(ctx context.Context, root string, env []string, command string, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, command, args...)
	cmd.Dir = root
	cmd.Env = env
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s failed: %w", filepath.Base(command), err)
	}
	return nil
}
func capture(ctx context.Context, root string, env []string, command string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, command, args...)
	cmd.Dir = root
	cmd.Env = env
	data, err := cmd.Output()
	return strings.TrimSpace(string(data)), err
}
func hashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err = io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
func sourceDigest(root string) (string, error) {
	files := []string{"go.mod", "go.sum"}
	for _, dir := range []string{"cmd", "internal", "migrations"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.Type()&os.ModeSymlink != 0 {
				return errors.New("linked source input is unsupported")
			}
			if !d.IsDir() && (filepath.Ext(path) == ".go" || filepath.Ext(path) == ".sql") {
				rel, _ := filepath.Rel(root, path)
				files = append(files, filepath.ToSlash(rel))
			}
			return nil
		})
		if err != nil {
			return "", err
		}
	}
	sort.Strings(files)
	h := sha256.New()
	for _, relative := range files {
		sum, err := hashFile(filepath.Join(root, filepath.FromSlash(relative)))
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%s  %s\n", sum, relative)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
func copyDocument(root, stage, relative string) error {
	source := filepath.Join(root, filepath.FromSlash(relative))
	info, err := os.Lstat(source)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("refusing non-regular document %s", relative)
	}
	target := filepath.Join(stage, filepath.FromSlash(relative))
	if err = os.MkdirAll(filepath.Dir(target), 0755); err != nil {
		return err
	}
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	return errors.Join(copyErr, out.Close())
}
func records(root string) ([]fileRecord, error) {
	result := []fileRecord{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return errors.New("archive input must be regular")
		}
		rel, _ := filepath.Rel(root, path)
		sum, err := hashFile(path)
		if err != nil {
			return err
		}
		result = append(result, fileRecord{filepath.ToSlash(rel), info.Size(), sum})
		return nil
	})
	return result, err
}
func writeArchive(stage, path string) error {
	out, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	writer := zip.NewWriter(out)
	walkErr := filepath.WalkDir(stage, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		header, err := zip.FileInfoHeader(info)
		if err != nil {
			return err
		}
		relative, _ := filepath.Rel(stage, path)
		header.Name = filepath.ToSlash(relative)
		header.Method = zip.Deflate
		if header.Name == "agent-orchestrator" || header.Name == "orchestrator-server" {
			header.SetMode(0755)
		}
		entry, err := writer.CreateHeader(header)
		if err != nil {
			return err
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(entry, f)
		return errors.Join(copyErr, f.Close())
	})
	return errors.Join(walkErr, writer.Close(), out.Close())
}
func verifyArchive(path string, m manifest) error {
	reader, err := zip.OpenReader(path)
	if err != nil {
		return err
	}
	defer reader.Close()
	expected := map[string]fileRecord{}
	for _, file := range m.Files {
		if !fs.ValidPath(file.Path) || strings.Contains(file.Path, "\\") {
			return errors.New("unsafe archive name")
		}
		expected[file.Path] = file
	}
	seen := map[string]bool{}
	for _, entry := range reader.File {
		if !fs.ValidPath(entry.Name) || strings.Contains(entry.Name, "\\") || seen[entry.Name] {
			return errors.New("unsafe or duplicate archive entry")
		}
		seen[entry.Name] = true
		if entry.Name == "manifest.json" {
			stream, err := entry.Open()
			if err != nil {
				return err
			}
			data, readErr := io.ReadAll(io.LimitReader(stream, (1<<20)+1))
			err = errors.Join(readErr, stream.Close())
			if err != nil {
				return err
			}
			expectedJSON, err := json.MarshalIndent(m, "", "  ")
			if err != nil {
				return err
			}
			if len(data) > 1<<20 || !bytes.Equal(data, append(expectedJSON, '\n')) {
				return errors.New("archive manifest mismatch")
			}
			continue
		}
		file, ok := expected[entry.Name]
		if !ok || entry.UncompressedSize64 != uint64(file.Bytes) {
			return errors.New("unexpected archive entry")
		}
		stream, err := entry.Open()
		if err != nil {
			return err
		}
		h := sha256.New()
		_, readErr := io.Copy(h, stream)
		err = errors.Join(readErr, stream.Close())
		if err != nil {
			return err
		}
		if hex.EncodeToString(h.Sum(nil)) != file.SHA256 {
			return errors.New("archive checksum mismatch")
		}
	}
	if len(seen) != len(expected)+1 || !seen["manifest.json"] {
		return errors.New("archive file inventory mismatch")
	}
	return nil
}
