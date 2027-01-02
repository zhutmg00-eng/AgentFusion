package persistence

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// LegacySessionView is a read-side contract for an explicit, scoped DB COPY.
// Reopened is an inspection projection. It cannot resume a pending ask_user,
// dispatch a previous action or confer any permission.
type LegacySessionView struct {
	Session      map[string]any              `json:"session"`
	Project      map[string]any              `json:"project"`
	Goal         map[string]any              `json:"goal"`
	Messages     []map[string]any            `json:"messages"`
	Files        []map[string]any            `json:"files"`
	Subruns      []map[string]any            `json:"subruns"`
	Artifacts    []map[string]any            `json:"artifacts"`
	Versions     map[string][]map[string]any `json:"versions"`
	Reopened     map[string]any              `json:"reopened"`
	ApprovalMode string                      `json:"approval_mode"`
}

func (d *DB) maps(query string, args ...any) ([]map[string]any, error) {
	r, e := d.query(query, args...)
	if e != nil {
		return nil, e
	}
	out := make([]map[string]any, len(r))
	for i, row := range r {
		m := map[string]any{}
		for _, c := range row {
			m[c.name] = c.value
		}
		out[i] = m
	}
	return out, nil
}
func normalizeJSON(m map[string]any, k string, missing any) {
	raw, _ := m[k].(string)
	var v any
	if raw == "" || json.Unmarshal([]byte(raw), &v) != nil {
		v = missing
	}
	m[k] = v
}
func (d *DB) hasTable(name string) (bool, error) {
	r, e := d.query("SELECT 1 FROM sqlite_master WHERE type='table' AND name=?", name)
	return len(r) == 1, e
}

const artifactHeads = "SELECT a.artifact_id, NULLIF(a.project_id,'') AS project_id,a.session_id,a.file_id,COALESCE(a.path,'') AS path,COALESCE(a.title,'') AS title,COALESCE(NULLIF(a.type,''),'file') AS type,COALESCE(NULLIF(a.status,''),'active') AS status,COALESCE(NULLIF(a.source,''),'agent') AS source,COALESCE(a.description,'') AS description,COALESCE(a.current_version,0) AS current_version,COALESCE(a.version_count,0) AS version_count,COALESCE(NULLIF(a.availability_state,''),'unknown') AS availability_state,a.available_version,NULLIF(a.available_storage,'') AS available_storage,NULLIF(a.availability_checked_at,'') AS availability_checked_at,NULLIF(a.created_at,'') AS created_at,NULLIF(a.updated_at,'') AS updated_at,NULLIF(a.last_delivered_at,'') AS last_delivered_at,p.name AS project_name FROM artifacts a LEFT JOIN projects p ON p.id=a.project_id WHERE a.session_id=? AND COALESCE(a.project_id,'')=? ORDER BY a.last_delivered_at DESC,a.created_at DESC"
const versionRows = "SELECT artifact_id,version,NULLIF(turn_id,'') AS turn_id,message_seq,COALESCE(storage_path,'') AS storage_path,NULLIF(file_id,'') AS file_id,COALESCE(path,'') AS path,COALESCE(content_hash,'') AS content_hash,COALESCE(size,0) AS size,COALESCE(note,'') AS note,NULLIF(created_at,'') AS created_at FROM artifact_versions WHERE artifact_id=?"

// Read041Session explicitly asks how the published 0.4.1 HarnessManager
// projected these fields. It did not expose the later Plan/Goal fields or
// reconstruct approved_plan from an old workbench blob. Preserve raw settings
// for inspection but NEVER treat this historical projection as executable.
func (d *DB) Read041Session(sid, pid string, limit int) (*LegacySessionView, error) {
	v, e := d.ReadLegacySession(sid, pid, limit)
	if e != nil {
		return nil, e
	}
	for _, k := range []string{"plan_mode", "goal_mode", "plan_pending", "approved_plan"} {
		v.Reopened[k] = nil
	}
	return v, nil
}
func (d *DB) ReadLegacySession(sid, pid string, limit int) (*LegacySessionView, error) {
	if sid == "" || limit < 0 || limit > 5000 {
		return nil, ErrScope
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.writable {
		return nil, errors.New("legacy inspection requires a read-only handle")
	}
	if e := d.exec("BEGIN"); e != nil {
		return nil, e
	}
	defer d.exec("ROLLBACK")
	rows, e := d.maps("SELECT session_id,COALESCE(title,'') AS title,COALESCE(NULLIF(preset,''),'collaborate') AS preset,NULLIF(project_id,'') AS project_id,COALESCE(NULLIF(status,''),'active') AS status,COALESCE(NULLIF(state,''),'idle') AS state,NULLIF(error,'') AS error,NULLIF(model,'') AS model,settings_json AS settings,NULLIF(created_at,'') AS created_at,NULLIF(updated_at,'') AS updated_at,NULLIF(last_message_at,'') AS last_message_at,COALESCE(NULLIF(title_source,''),'auto') AS title_source,COALESCE(title_revision,0) AS title_revision,title_task_json AS title_task,recap_json AS recap,last_opened_at,NULLIF(last_auto_shown_recap_id,'') AS last_auto_shown_recap_id FROM harness_sessions WHERE session_id=? AND COALESCE(project_id,'')=?", sid, pid)
	if e != nil {
		return nil, e
	}
	if len(rows) != 1 {
		return nil, ErrScope
	}
	v := &LegacySessionView{Session: rows[0], Versions: map[string][]map[string]any{}, ApprovalMode: "smart"}
	m := v.Session
	normalizeJSON(m, "settings", map[string]any{})
	if m["settings"] == nil {
		m["settings"] = map[string]any{}
	}
	normalizeJSON(m, "title_task", nil)
	normalizeJSON(m, "recap", nil)
	if pid != "" {
		r, e := d.maps("SELECT id,COALESCE(name,'') AS name,COALESCE(root_path,'') AS root_path,COALESCE(description,'') AS description,COALESCE(created_at,'') AS created_at,COALESCE(updated_at,'') AS updated_at,COALESCE(last_opened_at,'') AS last_opened_at FROM projects WHERE id=?", pid)
		if e != nil {
			return nil, e
		}
		if len(r) == 1 {
			v.Project = r[0]
		}
	}
	v.Messages, e = d.maps("SELECT * FROM (SELECT session_id,seq,speaker,COALESCE(content,'') AS content,COALESCE(NULLIF(kind,''),'message') AS kind,meta_json AS meta,NULLIF(ts,'') AS ts FROM harness_messages WHERE session_id=? ORDER BY seq DESC LIMIT ?) ORDER BY seq", sid, limit)
	if e != nil {
		return nil, e
	}
	for _, m := range v.Messages {
		normalizeJSON(m, "meta", nil)
	}
	v.Files, e = d.maps("SELECT session_id,file_id,path,COALESCE(description,'') AS description,tags_json AS tags,updated_at FROM harness_files WHERE session_id=? ORDER BY updated_at ASC", sid)
	if e != nil {
		return nil, e
	}
	for _, m := range v.Files {
		normalizeJSON(m, "tags", []any{})
	}
	v.Subruns, e = d.maps("SELECT session_id,run_id,NULLIF(tool_call_id,'') AS tool_call_id,NULLIF(parent_run_id,'') AS parent_run_id,COALESCE(NULLIF(agent,''),'worker') AS agent,COALESCE(task,'') AS task,COALESCE(NULLIF(status,''),'running') AS status,result,error,usage_json AS usage,ms,events_json AS events,NULLIF(created_at,'') AS created_at,NULLIF(updated_at,'') AS updated_at FROM harness_subruns WHERE session_id=? ORDER BY created_at ASC,rowid ASC", sid)
	if e != nil {
		return nil, e
	}
	for _, m := range v.Subruns {
		normalizeJSON(m, "usage", nil)
		normalizeJSON(m, "events", []any{})
		if m["events"] == nil {
			m["events"] = []any{}
		}
	}
	if ok, e := d.hasTable("harness_goal_checklists"); e != nil {
		return nil, e
	} else if ok {
		rs, e := d.maps("SELECT session_id,COALESCE(NULLIF(contract_status,''),'agreed') AS contract_status,NULLIF(plan_artifact_id,'') AS plan_artifact_id,plan_version,COALESCE(workspace_revision,0) AS workspace_revision,criteria_json AS criteria,COALESCE(updated_at,0) AS updated_at FROM harness_goal_checklists WHERE session_id=?", sid)
		if e != nil {
			return nil, e
		}
		if len(rs) > 0 {
			v.Goal = rs[0]
			normalizeJSON(v.Goal, "criteria", []any{})
		}
	}
	v.Artifacts, e = d.maps(artifactHeads, sid, pid)
	if e != nil {
		return nil, e
	}
	for _, a := range v.Artifacts {
		if a["project_name"] == nil {
			delete(a, "project_name")
		}
		id, _ := a["artifact_id"].(string)
		v.Versions[id], e = d.maps(versionRows+" ORDER BY version ASC", id)
		if e != nil {
			return nil, e
		}
	}
	if ok, e := d.hasTable("appr_settings"); e != nil {
		return nil, e
	} else if ok {
		rs, e := d.query("SELECT mode FROM appr_settings WHERE scope_key IN (?, 'global') AND mode IN ('ask','smart','assist','yolo') ORDER BY CASE WHEN scope_key=? THEN 0 ELSE 1 END LIMIT 1", sid, sid)
		if e != nil {
			return nil, e
		}
		if len(rs) > 0 {
			v.ApprovalMode = rs[0][0].s
		}
	}
	settings, _ := m["settings"].(map[string]any)
	wb, _ := settings["workbench"].(map[string]any)
	preset, _ := m["preset"].(string)
	state, _ := m["state"].(string)
	if state == "queued" || state == "running" {
		state = "interrupted"
	}
	var ro any = false
	if preset == "review" || preset == "research" {
		ro = "preset"
	} else if settings["read_only"] == true || settings["read_only"] == "session" {
		ro = "session"
	}
	plan := settings["plan_mode"] == true || preset == "plan"
	goal := settings["goal_mode"] == true || preset == "goal"
	v.Reopened = map[string]any{"session_id": sid, "state": state, "plan_mode": plan, "goal_mode": goal, "read_only": ro, "pending_review": wb["pending_review"], "accepted_review": wb["accepted_review"], "approved_plan": wb["approved_plan"], "plan_pending": plan && wb["approved_plan"] == nil && wb["pending_review"] != nil && state == "ready"}
	return v, nil
}

// ReadLegacyArtifact never accepts a raw database-supplied absolute filename.
// The owning session/project is required and independently bound in SQL. Old
// versions are allowed only within that same artifact. Bytes must match the
// committed size and hash before delivery; no mutable-workspace fallback.
func (d *DB) ReadLegacyArtifact(root, sid, pid, id string, version int64) (map[string]any, []byte, error) {
	return d.readArtifact(false, root, sid, pid, id, version)
}
func (d *DB) ReadPilotArtifact(root, sid, pid, id string, version int64) (map[string]any, []byte, error) {
	return d.readArtifact(true, root, sid, pid, id, version)
}
func (d *DB) readArtifact(pilot bool, root, sid, pid, id string, version int64) (map[string]any, []byte, error) {
	if !storageID.MatchString(id) || sid == "" || version < 0 || !filepath.IsAbs(root) {
		return nil, nil, ErrScope
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if !pilot && d.writable {
		return nil, nil, errors.New("legacy inspection requires a read-only handle")
	}
	if e := d.exec("BEGIN"); e != nil {
		return nil, nil, e
	}
	defer d.exec("ROLLBACK")
	var r [][]cell
	var e error
	if pilot {
		if e = d.verifyReadScope(sid, pid); e != nil {
			return nil, nil, e
		}
		r, e = d.query("SELECT current_version FROM artifacts WHERE artifact_id=? AND session_id=? AND COALESCE(project_id,'')=? AND status='active'", id, sid, pid)
	} else {
		r, e = d.query("SELECT current_version FROM artifacts WHERE artifact_id=? AND session_id=? AND COALESCE(project_id,'')=? AND status='active'", id, sid, pid)
	}
	if e != nil {
		return nil, nil, e
	}
	if len(r) != 1 {
		return nil, nil, ErrScope
	}
	if version == 0 {
		version, _ = r[0][0].value.(int64)
	}
	rows, e := d.maps(versionRows+" AND version=?", id, version)
	if e != nil {
		return nil, nil, e
	}
	if len(rows) != 1 {
		return nil, nil, ErrScope
	}
	v := rows[0]
	rel, _ := v["storage_path"].(string)
	size, _ := v["size"].(int64)
	hash, _ := v["content_hash"].(string)
	if size < 0 || size > 50<<20 || len(hash) != 64 || !fs.ValidPath(rel) || strings.ContainsAny(rel, "\\:") || !strings.HasPrefix(rel, id+"/") {
		return nil, nil, ErrScope
	}
	rt, e := os.OpenRoot(root)
	if e != nil {
		return nil, nil, e
	}
	defer rt.Close()
	f, e := rt.Open(filepath.FromSlash(rel))
	if e != nil {
		return nil, nil, errors.New("snapshot unavailable")
	}
	defer f.Close()
	st, e := f.Stat()
	if e != nil || !st.Mode().IsRegular() || st.Size() != size {
		return nil, nil, errors.New("snapshot size mismatch")
	}
	b, e := io.ReadAll(io.LimitReader(f, size+1))
	if e != nil || int64(len(b)) != size {
		return nil, nil, errors.New("snapshot length mismatch")
	}
	h := sha256.Sum256(b)
	if !strings.EqualFold(hex.EncodeToString(h[:]), hash) {
		return nil, nil, errors.New("snapshot checksum mismatch")
	}
	return v, b, nil
}
func (d *DB) PilotArtifactCatalog(sid, pid string) ([]map[string]any, map[string][]map[string]any, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if e := d.exec("BEGIN"); e != nil {
		return nil, nil, e
	}
	defer d.exec("ROLLBACK")
	if e := d.verifyReadScope(sid, pid); e != nil {
		return nil, nil, e
	}
	heads, e := d.maps(strings.Replace(artifactHeads, "WHERE a.session_id=?", "WHERE a.status='active' AND a.session_id=?", 1), sid, pid)
	if e != nil {
		return nil, nil, e
	}
	versions := map[string][]map[string]any{}
	for _, a := range heads {
		if a["project_name"] == nil {
			delete(a, "project_name")
		}
		id, _ := a["artifact_id"].(string)
		versions[id], e = d.maps(versionRows+" ORDER BY version ASC", id)
		if e != nil {
			return nil, nil, e
		}
	}
	return heads, versions, nil
}
func (d *DB) ListLegacyArtifacts(pid string) ([]map[string]any, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.writable {
		return nil, errors.New("legacy inspection requires a read-only handle")
	}
	q := strings.Replace(artifactHeads, "WHERE a.session_id=? AND COALESCE(a.project_id,'')=?", "WHERE COALESCE(a.project_id,'')=? AND a.status='active'", 1)
	r, e := d.maps(q, pid)
	if e != nil {
		return nil, e
	}
	for _, a := range r {
		if a["project_name"] == nil {
			delete(a, "project_name")
		}
	}
	return r, nil
}
func (d *DB) verifyReadScope(sid, pid string) error {
	if !validPilotID(sid) || pid == "" {
		return ErrScope
	}
	if e := d.checkPilot(); e != nil {
		return e
	}
	r, e := d.query("SELECT 1 FROM kv WHERE k=?", pilotPrefix+sid)
	if e != nil {
		return e
	}
	if len(r) == 1 {
		return d.verifyLiveScope(sid, pid)
	}
	row, e := d.query("SELECT v FROM kv WHERE k=?", "agentfusion/go-pilot-tombstone/"+sid)
	if e != nil {
		return e
	}
	if len(row) == 1 && row[0][0].s == pid {
		return nil
	}
	return ErrScope
}
func (d *DB) ListPilotArtifacts(pid string) ([]map[string]any, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if pid == "" {
		return nil, ErrScope
	}
	if e := d.checkPilot(); e != nil {
		return nil, e
	}
	allowed := "WHERE a.project_id=? AND a.status='active' AND (EXISTS(SELECT 1 FROM kv k JOIN harness_sessions s ON s.session_id=a.session_id AND s.project_id=a.project_id WHERE k.k='agentfusion/go-pilot-session/'||a.session_id) OR EXISTS(SELECT 1 FROM kv t WHERE t.k='agentfusion/go-pilot-tombstone/'||a.session_id AND t.v=a.project_id AND NOT EXISTS(SELECT 1 FROM kv live WHERE live.k='agentfusion/go-pilot-session/'||a.session_id)))"
	q := strings.Replace(artifactHeads, "WHERE a.session_id=? AND COALESCE(a.project_id,'')=?", allowed, 1)
	r, e := d.maps(q, pid)
	if e != nil {
		return nil, e
	}
	for _, a := range r {
		if a["project_name"] == nil {
			delete(a, "project_name")
		}
	}
	return r, nil
}
