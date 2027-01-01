//go:build !windows

package external

import (
	"errors"
	"os/exec"
	"syscall"
)

func prepareCmd(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }
func containProcess(cmd *exec.Cmd) (func() error, error) {
	pid := cmd.Process.Pid
	return func() error {
		e := syscall.Kill(-pid, syscall.SIGKILL)
		if errors.Is(e, syscall.ESRCH) {
			return nil
		}
		return e
	}, nil
}
