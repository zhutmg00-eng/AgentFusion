//go:build windows

package host

import (
	"os/exec"
	"strconv"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// createNoWindow keeps the console-subsystem node.exe from flashing a console
// window behind the native UI. syscall does not export the constant on every
// Go release, so it is declared here (winbase.h).
const createNoWindow = 0x08000000

// platformSysProcAttr starts the child without a visible console.
func platformSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
}

// processJob wraps a Windows job object configured with KILL_ON_JOB_CLOSE, so
// closing the handle (normally on Close, and always when the host dies) tears
// down the whole Node process tree: node.exe plus anything it spawned.
//
// The handle is owned by the Go host only; it is never inherited by the child
// or handed to any sub-tool. Child processes join the job by assignment, not by
// inheritance, so they cannot opt out with CREATE_BREAKAWAY_FROM_JOB unless the
// job allows it (JOB_OBJECT_LIMIT_BREAKAWAY_OK is not set here).
//
// The assignment happens right after os/exec starts the process (see the comment
// in Launch): a process cannot be created suspended through os/exec without a
// custom CreateProcess, and the protocol guarantees the child blocks on the init
// frame we have not written yet, so it cannot spawn anything before assignment.
type processJob struct {
	handle windows.Handle
	once   sync.Once
}

// newProcessJob creates a job object limited only by KILL_ON_JOB_CLOSE.
func newProcessJob() (*processJob, error) {
	handle, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, err
	}
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(
		handle,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	); err != nil {
		_ = windows.CloseHandle(handle)
		return nil, err
	}
	return &processJob{handle: handle}, nil
}

// assign puts the process into the job. It must run before the child spawns any
// descendant that has to be tracked.
func (j *processJob) assign(pid int) error {
	const access = windows.PROCESS_SET_QUOTA | windows.PROCESS_TERMINATE | windows.PROCESS_QUERY_LIMITED_INFORMATION
	proc, err := windows.OpenProcess(access, false, uint32(pid))
	if err != nil {
		return err
	}
	defer func() { _ = windows.CloseHandle(proc) }()
	return windows.AssignProcessToJobObject(j.handle, proc)
}

// terminate kills every process in the job but keeps the handle open so the
// job stays usable for the final close.
func (j *processJob) terminate() error {
	if j == nil || j.handle == 0 {
		return nil
	}
	return windows.TerminateJobObject(j.handle, 1)
}

// close releases the job handle; KILL_ON_JOB_CLOSE kills whatever is still in
// the job as a side effect. It is idempotent.
func (j *processJob) close() error {
	if j == nil {
		return nil
	}
	var err error
	j.once.Do(func() {
		if j.handle != 0 {
			err = windows.CloseHandle(j.handle)
			j.handle = 0
		}
	})
	return err
}

// killProcessTree terminates the process and its descendants. With a job
// object attached the job does this; this fallback covers the case where the
// job assignment failed. taskkill /T walks the whole tree so grandchildren do
// not survive the root's death; TerminateProcess stays as the last resort.
func killProcessTree(pid int) error {
	if pid <= 0 {
		return nil
	}
	cmd := exec.Command("taskkill", "/PID", strconv.Itoa(pid), "/T", "/F")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
	if err := cmd.Run(); err == nil {
		return nil
	}
	proc, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return err
	}
	defer func() { _ = windows.CloseHandle(proc) }()
	return windows.TerminateProcess(proc, 1)
}
