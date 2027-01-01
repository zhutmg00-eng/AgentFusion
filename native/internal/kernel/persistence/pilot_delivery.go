package persistence

import (
	"encoding/json"
	"errors"
	"strings"
)

func (d *DB) verifyPilotSession(id string) error {
	if e := d.checkPilot(); e != nil {
		return e
	}
	r, e := d.query("SELECT 1 FROM kv WHERE k=?", pilotPrefix+id)
	if e != nil {
		return e
	}
	if len(r) != 1 {
		return ErrScope
	}
	return nil
}

// New artifacts cannot acquire an arbitrary project on their first delivery.
// Use the saved session owner before trusting any caller's supplied project,
// then cross-check the canonical session row when there is one.
func (d *DB) verifyLiveScope(sid, pid string) error {
	if e := d.verifyPilotSession(sid); e != nil {
		return e
	}
	rows, e := d.query("SELECT v FROM kv WHERE k=?", pilotPrefix+sid)
	if e != nil {
		return e
	}
	var saved struct{ Project string }
	if len(rows) != 1 || json.Unmarshal([]byte(rows[0][0].s), &saved) != nil {
		return ErrScope
	}
	if saved.Project != "" && saved.Project != pid {
		return ErrScope
	}
	row, e := d.query("SELECT COALESCE(project_id,'') FROM harness_sessions WHERE session_id=?", sid)
	if e != nil {
		return e
	}
	if len(row) == 1 {
		if row[0][0].s == pid {
			return nil
		}
		return ErrScope
	}
	if saved.Project != pid || pid == "" {
		return ErrScope
	}
	return nil
}
func (db *DB) ensurePilotSources(d Delivery) error {
	if strings.EqualFold(d.Path, "inputs") || strings.HasPrefix(strings.ToLower(d.Path), "inputs/") {
		return ErrScope
	}
	r, e := db.query("SELECT root_path FROM projects WHERE id=?", d.ProjectID)
	if e != nil {
		return e
	}
	if len(r) == 0 {
		_, e = db.query("INSERT INTO projects(id,name,root_path,description,created_at,updated_at,last_opened_at) VALUES(?,?,?,'',?,?,?)", d.ProjectID, d.ProjectName, d.ProjectRoot, d.At, d.At, d.At)
		if e != nil {
			return e
		}
	} else if r[0][0].s != d.ProjectRoot {
		return ErrScope
	}
	r, e = db.query("SELECT COALESCE(project_id,'') FROM harness_sessions WHERE session_id=?", d.SessionID)
	if e != nil {
		return e
	}
	if len(r) == 0 {
		preset := d.SessionPreset
		if preset == "" {
			preset = "collaborate"
		}
		_, e = db.query("INSERT INTO harness_sessions(session_id,title,preset,project_id,status,state,settings_json,created_at,updated_at) VALUES(?,?,?,?,'active','idle','{}',?,?)", d.SessionID, d.SessionTitle, preset, d.ProjectID, d.At, d.At)
		if e != nil {
			return e
		}
	} else if r[0][0].s != d.ProjectID {
		return ErrScope
	}
	r, e = db.query("SELECT path,tags_json FROM harness_files WHERE session_id=? AND file_id=?", d.SessionID, d.FileID)
	if e != nil {
		return e
	}
	if len(r) > 0 {
		if r[0][0].s != d.Path {
			return ErrScope
		}
		var tags []string
		if e = json.Unmarshal([]byte(r[0][1].s), &tags); e != nil {
			return errors.New("unknown source file tags")
		}
		for _, tag := range tags {
			t := strings.ToLower(tag)
			if t == "input" || strings.HasPrefix(t, "input:") || t == "attachment" || t == "user-upload" {
				return ErrScope
			}
		}
	} else {
		_, e = db.query("INSERT INTO harness_files(session_id,file_id,path,description,tags_json,updated_at) VALUES(?,?,?,'','[\"output\"]',?)", d.SessionID, d.FileID, d.Path, d.At)
		if e != nil {
			return e
		}
	}
	return nil
}
