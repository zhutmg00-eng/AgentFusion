package gateway

import (
	"agentfusion/native/internal/kernel/catalog"
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"
)

type Selection struct { // nil = include discovered catalog. An empty non-nil list retains none.
	RetainIDs []string
	DefaultID string
	ManualID  string // separately requested manual entry; never implicitly resurrect an old provider's ID
}

var manualID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:/-]{0,199}$`)

// Preview never changes the active generation, even on success.
func Preview(ctx context.Context, c catalog.Config, client *http.Client) ([]Obj, error) {
	return catalog.Discover(ctx, c, client)
}
func (r *Runtime) ApplySelection(ctx context.Context, cfg catalog.Config, selection Selection) error {
	c, e := catalog.Normalize(cfg)
	if e != nil {
		return e
	}
	r.mu.Lock()
	r.revision++
	rev := r.revision
	if c != r.config {
		r.config = c
		_ = r.gw.Replace(nil, "", "")
	}
	r.mu.Unlock()
	rows, e := catalog.Discover(ctx, c, r.client)
	if e != nil && selection.ManualID == "" {
		return e
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	allowed := map[string]bool{}
	for _, id := range selection.RetainIDs {
		if !manualID.MatchString(id) {
			return errors.New("invalid retained model id")
		}
		allowed[id] = true
	}
	out := []Obj{}
	included := map[string]bool{}
	for _, m := range rows {
		id := m["id"].(string)
		if selection.RetainIDs == nil || allowed[id] || id == selection.ManualID {
			out = append(out, m)
			included[id] = true
		}
	}
	for id := range allowed {
		if !included[id] && id != selection.ManualID {
			return errors.New("retained model not in current catalog")
		}
	}
	if id := selection.ManualID; id != "" && !included[id] {
		if !manualID.MatchString(id) || c.Key != "" && strings.Contains(id, c.Key) {
			return errors.New("invalid manual model")
		}
		m, e := catalog.Manual(c, id)
		if e != nil {
			return e
		}
		out = append(out, m)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if rev != r.revision {
		return errors.New("catalog selection superseded")
	}
	return r.gw.Replace(out, selection.DefaultID, c.Key)
}
