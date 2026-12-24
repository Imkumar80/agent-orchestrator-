package sqlite

import (
	"errors"
	"fmt"
	"os"
)

// LockOwnerPrefix marks lease owners that also hold the database lock file.
const LockOwnerPrefix = "locked:"

var (
	ErrDatabaseLocked  = errors.New("the database is in use by another running server")
	errLockUnsupported = errors.New("file locks are not supported on this platform")
)

// LockDatabase takes an operating system lock beside the database. The system
// releases it when the process ends, however it ends, so holding it proves that
// no other server that uses this lock is running. It returns nil without an
// error where file locks are not supported.
func LockDatabase(path string) (*os.File, error) {
	file, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open database lock: %w", err)
	}
	if err := lockFile(file); err != nil {
		_ = file.Close()
		if errors.Is(err, errLockUnsupported) {
			return nil, nil
		}
		return nil, err
	}
	return file, nil
}
