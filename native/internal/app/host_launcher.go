package app

// LaunchError wraps a backend startup failure and keeps any bounded diagnostic
// tail for the native error page (MYGO_SCREENS §2「日志」).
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

// Unwrap exposes the underlying error for errors.Is / errors.As.
func (e *LaunchError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// StderrTail is any bounded diagnostic tail captured before startup failed.
func (e *LaunchError) StderrTail() string {
	if e == nil {
		return ""
	}
	return e.Tail
}
