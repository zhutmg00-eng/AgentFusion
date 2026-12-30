package app

import (
	"context"
	"errors"

	"agentfusion/native/internal/host"
)

// LaunchError wraps a host.Launch failure and keeps the bounded stderr tail
// for the native error page (MYGO_SCREENS §2「日志」).
type LaunchError struct {
	Err  error
	Tail string
}

// Error implements the error interface.
func (e *LaunchError) Error() string {
	if e == nil || e.Err == nil {
		return ""
	}
	return e.Err.Error()
}

// Unwrap exposes the host error for errors.Is / errors.As.
func (e *LaunchError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// StderrTail is the bounded stderr tail the child wrote before failing.
func (e *LaunchError) StderrTail() string {
	if e == nil {
		return ""
	}
	return e.Tail
}

// HostLauncher adapts host.Launch (DESKTOP_PROTOCOL §1–§3) into a Launcher.
// The token stays inside the host instance and is only handed to the client.
func HostLauncher(opts host.Options) Launcher {
	return func(ctx context.Context) (*Service, error) {
		inst, err := host.Launch(ctx, opts)
		if err != nil {
			return nil, &LaunchError{Err: err, Tail: hostStderrTail(err)}
		}
		return &Service{
			BaseURL:  inst.BaseURL,
			Token:    inst.Token,
			PID:      inst.PID,
			Done:     inst.Done(),
			Stderr:   inst.StderrTail,
			Shutdown: inst.Shutdown,
			Kill: func() error {
				_ = inst.Kill()
				return inst.Close()
			},
			Close: inst.Close,
		}, nil
	}
}

// hostStderrTail reads the stderr tail a host.Error carries.
func hostStderrTail(err error) string {
	var herr *host.Error
	if errors.As(err, &herr) {
		return herr.Stderr
	}
	return ""
}
