package sessionflow

import (
	"agentfusion/native/internal/kernel/external"
	"context"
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
	if !ok || !validScope(sid, tid) || i.Name != "browser_close" || i.ID == "" {
		return false, errors.New("unapproved external capability")
	}
	current := func() bool {
		v.mu.Lock()
		defer v.mu.Unlock()
		r, ok := v.records[sid]
		return ok && !v.closing && ctx.Err() == nil && r.Active == tid && r.BrowserEnabled && !r.SessionRO && !r.TurnRO && !planning(r) && r.Preset != "review" && r.Preset != "research" && r.Preset != "document" && r.Preset != "operate"
	}
	if !current() {
		return false, errors.New("session no longer authorizes external actions")
	}
	allow, e := v.approvals.AskNotify(ctx, sid, tid, i.ID, i.Name, "", func(kind string, p M) { v.notify(sid, kind, p, true) })
	if e != nil || !allow {
		return false, e
	}
	if !current() {
		return false, errors.New("approval invalidated before execution")
	}
	return true, nil
}
