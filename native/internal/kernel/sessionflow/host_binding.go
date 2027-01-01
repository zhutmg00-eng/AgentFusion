package sessionflow

import (
	"errors"
	"path/filepath"
	"strings"
)

// SetExternal authorizes only a trusted host's fixture, not arbitrary model input;
// both a separate session-level explicit opt-in and fresh external approval still apply.
// Ordinary Open (including all default sessions) has no helper and starts zero external processes.
func (v *Server) SetExternal(options *ExternalOptions) error {
	v.automationMu.Lock()
	defer v.automationMu.Unlock()
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.closing || len(v.runs) != 0 {
		return errors.New("pilot server busy")
	}
	if options != nil && options.AllowBrowserClose && !strings.EqualFold(filepath.Clean(options.DataRoot), filepath.Join(v.root, "external-runtime")) {
		return errors.New("external helper requires its own isolated data root")
	}
	if options != nil && options.AllowBrowserClose && options.Approve == nil {
		copyOptions := *options
		copyOptions.Approve = v.approveExternal
		options = &copyOptions
	}
	next, e := newExternalService(options)
	if e != nil {
		return e
	}
	if next != nil && v.automationStopped {
		next.sup.EmergencyStop()
	}
	old := v.external
	v.external = next
	return old.Close()
}
