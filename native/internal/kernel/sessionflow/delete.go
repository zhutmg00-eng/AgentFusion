package sessionflow

import (
	"agentfusion/native/internal/kernel/persistence"
	"context"
	"net/http"
	"path/filepath"
	"strings"
)

// deleteSessionLocked is called with v.mu held. A running turn must first be
// stopped and drained; this is deliberately stricter than the original API.
func (v *Server) deleteSessionLocked(req *http.Request, r record, b M) (int, any, error) {
	if e := checkedKeys(b, "artifacts_mode"); e != nil {
		return 0, nil, e
	}
	if r.Active != "" || v.runs[r.ID] != nil {
		return 0, nil, bad(409, "请先停止回合并等待已经发出的工具完成")
	}
	mode := strings.ToLower(strings.TrimSpace(req.URL.Query().Get("artifacts_mode")))
	bm, ok := b["artifacts_mode"].(string)
	if val, present := b["artifacts_mode"]; present && val != nil && !ok {
		return 0, nil, bad(400, "artifacts_mode 须为 detach 或 delete")
	}
	if mode != "" && bm != "" && mode != strings.ToLower(strings.TrimSpace(bm)) {
		return 0, nil, bad(400, "冲突的 artifacts_mode")
	}
	if mode == "" {
		mode = strings.ToLower(strings.TrimSpace(bm))
	}
	explicit := mode != ""
	if mode == "" {
		mode = "detach"
	}
	if mode != "detach" && mode != "delete" {
		return 0, nil, bad(400, "artifacts_mode 须为 detach 或 delete")
	}
	// Cross-ledger cascades must not pretend to be atomic. Until a durable
	// cross-database outbox is in place, fail closed if this session owns children.
	if v.children != nil && v.children.db != nil {
		has := false
		e := v.children.db.KernelLedgerTx(req.Context(), func(tx *persistence.LedgerTx) error {
			rows, e := tx.Query("SELECT id FROM kernel_tasks WHERE thread_id=? LIMIT 1", r.ID)
			has = len(rows) > 0
			return e
		})
		if e != nil {
			return 0, nil, e
		}
		if has {
			return 0, nil, bad(409, "此会话包含子代理账本；未验证跨库删除，不删除任何记录")
		}
	}
	group := filepath.Join(v.root, "harness", "artifacts")
	res, e := v.db.DeletePilotOwned(req.Context(), group, r.Project, r.ID, mode == "delete")
	if e != nil {
		return 0, nil, e
	}
	delete(v.records, r.ID)
	delete(v.snapshots, r.ID)
	// No worktree/project file is deleted; only proven session-owned snapshots in
	// the explicit delete case are eligible for cleanup.
	out := M{"ok": true, "session_id": r.ID}
	if explicit || len(res.IDs) > 0 {
		out["artifacts_mode"] = mode
		out["deleted_artifacts"] = 0
		out["materialized_snapshots"] = 0
		if mode == "delete" {
			out["deleted_artifacts"] = len(res.IDs)
			out["deleted_artifact_ids"] = res.IDs
		}
	}
	if res.RetainedFiles > 0 {
		out["cleanup_pending"] = true
		out["retained_snapshot_files"] = res.RetainedFiles
	}
	if v.publish != nil {
		if e := v.publish("session:"+r.ID, "session."+r.ID+".deleted", "server", M{"session_id": r.ID, "artifacts_mode": mode}, true); e != nil {
			out["event_cleanup_pending"] = true
		}
	}
	return 200, out, nil
}

// Exposed for the host to scrub deleted sessions' old event payloads on startup.
func (v *Server) IsPilotDeleted(ctx context.Context, sid string) (bool, error) {
	if e := ctx.Err(); e != nil {
		return false, e
	}
	return v.db.PilotDeleted(sid)
}
