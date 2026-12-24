package workspace

import (
	"errors"
	"path/filepath"
)

var (
	ErrOutside      = errors.New("directory is outside the configured workspace")
	ErrInaccessible = errors.New("directory is not accessible")
)

// Resolve returns the real path of an existing directory inside one of the
// roots. Links are followed first, so neither they nor ".." can lead outside.
// This limits where a task starts; it does not sandbox the agent.
func Resolve(roots []string, path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", ErrOutside
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", ErrInaccessible
	}
	for _, root := range roots {
		realRoot, err := filepath.EvalSymlinks(root)
		if err != nil {
			continue // For example, no run has created the worktree root yet.
		}
		if relative, err := filepath.Rel(realRoot, real); err == nil && filepath.IsLocal(relative) {
			return real, nil
		}
	}
	return "", ErrOutside
}
