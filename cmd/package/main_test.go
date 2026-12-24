package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestArchiveRoundTripAndTamperDetection(t *testing.T) {
	stage := t.TempDir()
	if err := os.WriteFile(filepath.Join(stage, "README.md"), []byte("release instructions"), 0600); err != nil {
		t.Fatal(err)
	}
	files, err := records(stage)
	if err != nil {
		t.Fatal(err)
	}
	m := manifest{Files: files}
	encoded, _ := json.MarshalIndent(m, "", "  ")
	os.WriteFile(filepath.Join(stage, "manifest.json"), append(encoded, '\n'), 0600)
	archive := filepath.Join(t.TempDir(), "release.zip")
	if err := writeArchive(stage, archive); err != nil {
		t.Fatal(err)
	}
	if err := verifyArchive(archive, m); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(stage, "README.md"), bytes.Repeat([]byte("X"), int(m.Files[0].Bytes)), 0600)
	tampered := filepath.Join(t.TempDir(), "tampered.zip")
	if err := writeArchive(stage, tampered); err != nil {
		t.Fatal(err)
	}
	if verifyArchive(tampered, m) == nil {
		t.Fatal("content hash mismatch accepted")
	}
	if writeArchive(stage, archive) == nil {
		t.Fatal("existing archive was overwritten")
	}
}

func TestArchiveRejectsMalformedManifest(t *testing.T) {
	stage := t.TempDir()
	os.WriteFile(filepath.Join(stage, "README.md"), []byte("safe documentation"), 0600)
	files, err := records(stage)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(stage, "manifest.json"), []byte("{}"), 0600)
	archive := filepath.Join(t.TempDir(), "bad-manifest.zip")
	if err := writeArchive(stage, archive); err != nil {
		t.Fatal(err)
	}
	if verifyArchive(archive, manifest{Files: files}) == nil {
		t.Fatal("invalid manifest was ignored")
	}
}

func TestArchiveRejectsUnexpectedAndTraversalEntries(t *testing.T) {
	for _, name := range []string{"../escape", "runtime.db", "C:\\escape"} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "bad.zip")
			file, err := os.Create(path)
			if err != nil {
				t.Fatal(err)
			}
			writer := zip.NewWriter(file)
			entry, _ := writer.Create("manifest.json")
			encoded, _ := json.MarshalIndent(manifest{}, "", "  ")
			entry.Write(append(encoded, '\n'))
			entry, _ = writer.Create(name)
			entry.Write([]byte("unexpected"))
			writer.Close()
			file.Close()
			if verifyArchive(path, manifest{}) == nil {
				t.Fatal("unsafe or unexpected entry accepted")
			}
		})
	}
}

func TestSourceDigestIncludesLocalUncommittedCodeNotRuntimeData(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"cmd", "internal", "migrations"} {
		os.Mkdir(filepath.Join(root, dir), 0700)
	}
	os.WriteFile(filepath.Join(root, "go.mod"), []byte("module test"), 0600)
	os.WriteFile(filepath.Join(root, "go.sum"), nil, 0600)
	before, err := sourceDigest(root)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(root, "config.json"), []byte("not a source input"), 0600)
	after, err := sourceDigest(root)
	if err != nil || before != after {
		t.Fatal("runtime configuration entered source fingerprint")
	}
	os.WriteFile(filepath.Join(root, "internal", "new.go"), []byte("package example"), 0600)
	after, err = sourceDigest(root)
	if err != nil || before == after {
		t.Fatal("uncommitted implementation missing from source fingerprint")
	}
}

func TestTargetsAreExplicitAndUnique(t *testing.T) {
	if _, err := validateTargets([]string{"windows/amd64", "WINDOWS/AMD64"}); err == nil {
		t.Fatal("duplicate target accepted")
	}
	if _, err := validateTargets([]string{"unknown/arch"}); err == nil {
		t.Fatal("unsupported target accepted")
	}
	if _, err := validateTargets(nil); err == nil {
		t.Fatal("empty target accepted")
	}
	if _, err := validateTargets([]string{"windows/amd64", "linux/amd64"}); err != nil {
		t.Fatal(err)
	}
}
