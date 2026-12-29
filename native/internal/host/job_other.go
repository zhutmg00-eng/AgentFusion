//go:build !windows

package host

import (
	"errors"
	"syscall"
)

// ErrJobUnsupported is returned by the process job stubs on platforms without
// Windows job objects. Launch treats it as "no job": the child is still started
// and can be killed, only tree wide cleanup is best effort (process group).
var ErrJobUnsupported = errors.New("host: job objects are only available on Windows")

// processJob is the non-Windows placeholder. Every operation reports
// ErrJobUnsupported so callers can keep one code path.
type processJob struct{}

func newProcessJob() (*processJob, error) { return nil, ErrJobUnsupported }

func (j *processJob) assign(pid int) error { return ErrJobUnsupported }

func (j *processJob) terminate() error { return ErrJobUnsupported }

func (j *processJob) close() error { return ErrJobUnsupported }

// platformSysProcAttr puts the child in its own process group so the whole
// group can be signalled.
func platformSysProcAttr() *syscall.SysProcAttr { return &syscall.SysProcAttr{Setpgid: true} }

// killProcessTree signals the child's process group (and the child itself), the
// closest non-Windows equivalent of a job object.
func killProcessTree(pid int) error {
	if pid <= 0 {
		return nil
	}
	if err := syscall.Kill(-pid, syscall.SIGKILL); err == nil {
		return nil
	}
	return syscall.Kill(pid, syscall.SIGKILL)
}
