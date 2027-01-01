//go:build !windows

package external

import (
	"errors"
	"syscall"
)

func processAlive(pid int) bool {
	e := syscall.Kill(pid, 0)
	return e == nil || errors.Is(e, syscall.EPERM)
}
