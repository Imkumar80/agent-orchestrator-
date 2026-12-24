//go:build !unix

package workspace

import "os"

func openEntry(root *os.Root, path string) (*os.File, error) { return root.Open(path) }
