package extensions

import (
	"context"
	"encoding/json"
	"errors"
)

// Pure execution-time admission: Node owns the active registry, immutable tool
// identity and project path; only eligibility flags cross this private channel.
// A positive response cannot activate an extension or replace host permissions.
func PluginAdmission(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	var p struct{ Active, Enabled, Bound, ScopeOK, ReadOnly, ToolReadOnly *bool }
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(raw) > 1024 || json.Unmarshal(raw, &p) != nil || p.Active == nil || p.Enabled == nil || p.Bound == nil || p.ScopeOK == nil || p.ReadOnly == nil || p.ToolReadOnly == nil {
		return nil, errors.New("invalid plugin eligibility flags")
	}
	return json.Marshal(map[string]bool{"permit": *p.Active && *p.Enabled && *p.Bound && *p.ScopeOK && (!*p.ReadOnly || *p.ToolReadOnly)})
}
