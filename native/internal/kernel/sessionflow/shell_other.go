//go:build !windows

package sessionflow

import (
	"context"
	"errors"
	"os/exec"
	"syscall"
	"time"
)

func runContainedShell(ctx context.Context, dir, command string, timeout time.Duration) (string, int, bool, error) {
	shell, err := exec.LookPath("bash")
	if err != nil {
		shell, err = exec.LookPath("sh")
		if err != nil {
			return "", -1, false, errors.New("未找到 bash 或 sh")
		}
	}
	tctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	out := &boundedOutput{}
	cmd := exec.Command(shell, "-c", command)
	cmd.Dir = dir
	cmd.Env = shellEnv()
	cmd.Stdout = out
	cmd.Stderr = out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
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
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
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
