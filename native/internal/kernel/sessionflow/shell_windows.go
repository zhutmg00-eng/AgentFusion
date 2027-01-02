//go:build windows

package sessionflow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// resolvePowerShellExe prefers PowerShell 7 (pwsh): on PATH first, then its
// usual install locations (an installer that did not update PATH for this
// process, or the Store alias), and only then Windows PowerShell 5.1.
func resolvePowerShellExe() (string, error) {
	if p, err := exec.LookPath("pwsh.exe"); err == nil && p != "" {
		return p, nil
	}
	var cands []string
	for _, env := range []string{"ProgramFiles", "ProgramW6432", "ProgramFiles(x86)"} {
		if root := os.Getenv(env); root != "" {
			cands = append(cands, filepath.Join(root, "PowerShell", "7", "pwsh.exe"), filepath.Join(root, "PowerShell", "7-preview", "pwsh.exe"))
		}
	}
	if local := os.Getenv("LOCALAPPDATA"); local != "" {
		cands = append(cands, filepath.Join(local, "Microsoft", "WindowsApps", "pwsh.exe"))
	}
	for _, c := range cands {
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			return c, nil
		}
	}
	if p, err := exec.LookPath("powershell.exe"); err == nil && p != "" {
		return p, nil
	}
	if sysRoot := os.Getenv("SystemRoot"); sysRoot != "" {
		fallback := filepath.Join(sysRoot, "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
		if st, err := os.Stat(fallback); err == nil && !st.IsDir() {
			return fallback, nil
		}
	}
	return "", errors.New("未找到 PowerShell 可执行文件")
}

func runContainedShell(ctx context.Context, dir, command string, timeout time.Duration) (string, int, bool, error) {
	exe, err := resolvePowerShellExe()
	if err != nil {
		return "", -1, false, err
	}
	// The command is parsed only after UTF-8 and plain-text output are set,
	// so even a parse error (e.g. a bash heredoc) comes back readable. We also
	// validate syntax before appending the status capture and propagate both
	// native $LASTEXITCODE and cmdlet $? failures, because dot-sourcing a
	// scriptblock otherwise resets the process exit code to 0.
	wrapped := "[Console]::InputEncoding = [Console]::OutputEncoding = [System.Text.UTF8Encoding]::new($false); $OutputEncoding = [Console]::OutputEncoding; " +
		"$ProgressPreference = 'SilentlyContinue'; if ($PSStyle) { $PSStyle.OutputRendering = 'PlainText' }; " +
		"$global:LASTEXITCODE = 0; $__afc = $env:AF_SHELL_COMMAND; Remove-Item Env:AF_SHELL_COMMAND -ErrorAction SilentlyContinue; " +
		"$null = [scriptblock]::Create($__afc); $__af_ok = $true; " +
		". ([scriptblock]::Create($__afc + [Environment]::NewLine + '$__af_ok = $?')); " +
		"if ($LASTEXITCODE -and $LASTEXITCODE -ne 0) { exit $LASTEXITCODE }; if (-not $__af_ok) { exit 1 }"
	tctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return "", -1, false, fmt.Errorf("create job: %w", err)
	}
	var jinfo windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	jinfo.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&jinfo)), uint32(unsafe.Sizeof(jinfo))); err != nil {
		windows.CloseHandle(job)
		return "", -1, false, fmt.Errorf("configure job: %w", err)
	}
	defer windows.CloseHandle(job)

	out := &boundedOutput{}
	cmd := exec.Command(exe, "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", wrapped)
	cmd.Dir = dir
	cmd.Env = append(shellEnv(), "AF_SHELL_COMMAND="+command)
	cmd.Stdout = out
	cmd.Stderr = out
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: windows.CREATE_NO_WINDOW | windows.CREATE_SUSPENDED,
	}
	if err := cmd.Start(); err != nil {
		return "", -1, false, err
	}

	// Open the child process and its main thread to bind into the Job Object
	// before resuming execution, guaranteeing every grandchild is terminated on
	// timeout or user stop.
	procH, err := windows.OpenProcess(windows.PROCESS_ALL_ACCESS, false, uint32(cmd.Process.Pid))
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return "", -1, false, fmt.Errorf("open child process: %w", err)
	}
	if err := windows.AssignProcessToJobObject(job, procH); err != nil {
		windows.CloseHandle(procH)
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return "", -1, false, fmt.Errorf("assign job: %w", err)
	}
	windows.CloseHandle(procH)

	if err := resumeMainThread(uint32(cmd.Process.Pid)); err != nil {
		_ = windows.TerminateJobObject(job, 1)
		_ = cmd.Wait()
		return "", -1, false, err
	}

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	timedOut := false
	var waitErr error
	select {
	case waitErr = <-done:
	case <-tctx.Done():
		timedOut = ctx.Err() == nil && errors.Is(tctx.Err(), context.DeadlineExceeded)
		_ = windows.TerminateJobObject(job, 1)
		waitErr = <-done
	}

	exitCode := 0
	if waitErr != nil {
		var ex *exec.ExitError
		if errors.As(waitErr, &ex) {
			exitCode = ex.ExitCode()
		} else {
			exitCode = 1
		}
	}
	return out.String(), exitCode, timedOut, nil
}

func resumeMainThread(pid uint32) error {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(snap)
	var te windows.ThreadEntry32
	te.Size = uint32(unsafe.Sizeof(te))
	if err := windows.Thread32First(snap, &te); err != nil {
		return err
	}
	resumed := false
	for {
		if te.OwnerProcessID == pid {
			th, err := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, te.ThreadID)
			if err == nil {
				_, rerr := windows.ResumeThread(th)
				windows.CloseHandle(th)
				if rerr == nil {
					resumed = true
				}
			}
		}
		if err := windows.Thread32Next(snap, &te); err != nil {
			break
		}
	}
	if !resumed {
		return errors.New("无法恢复子进程主线程")
	}
	return nil
}
