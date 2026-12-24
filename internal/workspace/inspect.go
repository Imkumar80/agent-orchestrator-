// Package workspace exposes bounded, read-only inspection beneath a configured root.
package workspace

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

type Entry struct {
	Name      string `json:"name"`
	Directory bool   `json:"directory"`
	Size      int64  `json:"size"`
}
type Result struct {
	Path      string  `json:"path"`
	Entries   []Entry `json:"entries,omitempty"`
	Text      string  `json:"text,omitempty"`
	Truncated bool    `json:"truncated"`
}

func Inspect(root, relative string) (Result, error) {
	r := Result{Path: relative}
	if root == "" {
		return r, errors.New("no workspace configured")
	}
	if filepath.IsAbs(relative) {
		return r, errors.New("use a relative workspace path")
	}
	directory, err := os.OpenRoot(root)
	if err != nil {
		return r, errors.New("workspace inaccessible")
	}
	defer directory.Close()
	if relative == "" {
		relative = "."
	}
	metadata, err := directory.Stat(relative)
	if err != nil {
		return r, errors.New("workspace entry inaccessible")
	}
	if !metadata.IsDir() && !metadata.Mode().IsRegular() {
		return r, errors.New("only regular files and directories can be inspected")
	}
	f, err := openEntry(directory, relative)
	if err != nil {
		return r, errors.New("workspace entry inaccessible")
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return r, err
	}
	if info.IsDir() {
		items, err := f.ReadDir(101)
		if err != nil {
			return r, err
		}
		if len(items) > 100 {
			r.Truncated = true
			items = items[:100]
		}
		for _, item := range items {
			if item.Type()&os.ModeSymlink != 0 {
				continue
			}
			v, err := item.Info()
			if err == nil {
				r.Entries = append(r.Entries, Entry{Name: item.Name(), Directory: item.IsDir(), Size: v.Size()})
			}
		}
		return r, nil
	}
	if !info.Mode().IsRegular() {
		return r, errors.New("only regular files and directories can be inspected")
	}
	data, err := io.ReadAll(io.LimitReader(f, 65537))
	if err != nil {
		return r, err
	}
	if len(data) > 65536 {
		data = data[:65536]
		r.Truncated = true
	}
	if strings.IndexByte(string(data), 0) >= 0 {
		return r, errors.New("binary preview is unsupported")
	}
	r.Text = string(data)
	return r, nil
}
