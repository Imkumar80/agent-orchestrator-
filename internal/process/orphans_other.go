//go:build !linux

package process

// StopMarked is only available on Linux. Windows needs no search, because the
// system ends a job's processes together with the server.
func StopMarked([]string) int { return 0 }
