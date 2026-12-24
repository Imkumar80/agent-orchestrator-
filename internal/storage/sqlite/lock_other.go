//go:build !windows && !darwin && !dragonfly && !freebsd && !linux && !netbsd && !openbsd

package sqlite

import "os"

func lockFile(*os.File) error { return errLockUnsupported }
