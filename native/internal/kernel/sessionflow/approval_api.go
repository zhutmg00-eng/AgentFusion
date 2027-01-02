package sessionflow

import (
	"agentfusion/native/internal/kernel/external"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
)

func (v *Server) initApprovalAudit() error {
	rows, e := v.db.LoadPilotApprovalAudit()
	if e != nil {
		return e
	}
	return v.approvals.AttachAudit(rows, v.db.AppendPilotApprovalAudit)
}

// Called by the already authenticated pilot HTTP boundary. No route here
// grants capabilities or creates pending requests.
func (v *Server) routeApproval(req *http.Request, body M) (int, any, bool) {
	return v.approvals.HTTP(req.Method, req.URL.Path, req.URL.Query(), body)
}
func (v *Server) approveExternal(ctx context.Context, i external.Invocation) (bool, error) {
	sid, tid, ok := strings.Cut(i.Session, "\x1f")
	if !ok || !validScope(sid, tid) || i.ID == "" {
		return false, errors.New("unapproved external capability")
	}
	current := func() bool {
		v.mu.Lock()
		defer v.mu.Unlock()
		r, ok := v.records[sid]
		return ok && !v.closing && !v.automationStopped && v.external != nil && v.external.sup.Available(i.Session, i.Name) && ctx.Err() == nil && r.Active == tid && (r.BrowserEnabled || !strings.HasPrefix(i.Name, "browser_")) && !r.SessionRO && !r.TurnRO && !planning(r) && r.Preset != "review" && r.Preset != "research" && r.Preset != "document" && r.Preset != "operate"
	}
	if !current() {
		return false, errors.New("session no longer authorizes external actions")
	}
	var preview M
	if json.Unmarshal(i.Args, &preview) != nil {
		return false, external.ErrDenied
	}
	allow, e := v.approvals.AskExternal(ctx, sid, tid, i.ID, i.Name, preview, func(kind string, p M) { v.notify(sid, kind, p, true) })
	if e != nil || !allow {
		return false, e
	}
	if !current() {
		return false, errors.New("approval invalidated before execution")
	}
	return true, nil
}
