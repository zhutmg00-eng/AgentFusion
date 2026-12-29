//go:build !windows

package host

import (
	"errors"
	"syscall"
)

// processAlive reports whether pid is still running. It is the no-orphan check
// used by the process tests.
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
