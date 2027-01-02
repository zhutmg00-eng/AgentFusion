package persistence

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

const tombPrefix = "agentfusion/go-pilot-tombstone/"

type Deletion struct {
	IDs           []string
	RetainedFiles int
}

func (db *DB) PilotDeleted(id string) (bool, error) {
	if !validPilotID(id) {
		return false, ErrScope
	}
	db.mu.Lock()
	defer db.mu.Unlock()
	if e := db.checkPilot(); e != nil {
		return false, e
	}
	r, e := db.query("SELECT 1 FROM kv WHERE k=?", tombPrefix+id)
	return len(r) > 0, e
}

// DeletePilotOwned commits all authoritative business metadata first. Only
// hash-verified, version-owned files under the dedicated snapshot root can be
// unlinked afterwards. Never traverses or removes project/input directories.
// Call only after the host has quiesced and holds its exclusive pilot data lock.
func (db *DB) DeletePilotOwned(ctx context.Context, snapshotRoot, project, id string, erase bool) (Deletion, error) {
	var out Deletion
	var refs []ArtifactVersion
	if !validPilotID(id) || project == "" || !filepath.IsAbs(snapshotRoot) || ctx == nil {
		return out, ErrScope
	}
	db.mu.Lock()
	defer db.mu.Unlock()
	err := db.tx(func() error {
		if e := ctx.Err(); e != nil {
			return e
		}
		if e := db.verifyPilotSession(id); e != nil {
			return e
		}
		raw, e := db.query("SELECT v FROM kv WHERE k=?", pilotPrefix+id)
		if e != nil {
			return e
		}
		var binding struct{ ID, Project string }
		if len(raw) != 1 || json.Unmarshal([]byte(raw[0][0].s), &binding) != nil || binding.ID != "" && binding.ID != id || binding.Project != "" && binding.Project != project {
			return ErrScope
		}
		links, e := db.query("SELECT COALESCE(project_id,'') FROM harness_sessions WHERE session_id=?", id)
		if e != nil {
			return e
		}
		if len(links) > 1 || len(links) == 1 && links[0][0].s != project || len(links) == 0 && binding.Project == "" {
			return ErrScope
		}
		rows, e := db.query("SELECT artifact_id,COALESCE(project_id,'') FROM artifacts WHERE session_id=?", id)
		if e != nil {
			return e
		}
		for _, row := range rows {
			aid := row[0].s
			if !storageID.MatchString(aid) || row[1].s != project {
				return ErrScope
			}
			out.IDs = append(out.IDs, aid)
			versions, e := db.query("SELECT version,storage_path,content_hash,size FROM artifact_versions WHERE artifact_id=?", aid)
			if e != nil {
				return e
			}
			if len(versions) == 0 {
				return errors.New("artifact has no recoverable version")
			}
			for _, v := range versions {
				n, ok := v[0].value.(int64)
				size, sized := v[3].value.(int64)
				if !ok || !sized {
					return ErrScope
				}
				refs = append(refs, ArtifactVersion{aid, n, v[1].s, v[2].s, size})
			}
		}
		if len(refs) > 0 {
			if e := VerifySnapshots(snapshotRoot, refs); e != nil {
				return e
			}
		}
		if erase {
			for _, aid := range out.IDs {
				for _, table := range []string{"artifact_versions", "artifact_events", "artifacts"} {
					if _, e = db.query("DELETE FROM "+table+" WHERE artifact_id=?", aid); e != nil {
						return e
					}
				}
			}
		}
		for _, table := range []string{"harness_files", "harness_messages", "harness_subruns", "harness_task_reflections", "harness_reflection_candidates", "harness_turn_changes", "harness_sessions"} {
			if _, e = db.query("DELETE FROM "+table+" WHERE session_id=?", id); e != nil {
				return e
			}
		}
		if e = db.deleteTerminals(id); e != nil {
			return e
		}
		if _, e = db.query("DELETE FROM kv WHERE k=?", pilotPrefix+id); e != nil {
			return e
		}
		if _, e = db.query("INSERT INTO kv(k,v) VALUES(?,?)", tombPrefix+id, project); e != nil {
			return e
		}
		return ctx.Err()
	})
	if err != nil {
		return Deletion{}, err
	}
	if !erase || len(refs) == 0 {
		return out, nil
	}
	rt, e := os.OpenRoot(snapshotRoot)
	if e != nil {
		out.RetainedFiles = len(refs)
		return out, nil
	}
	defer rt.Close()
	for _, ref := range refs {
		dir, e := rt.Lstat(ref.ArtifactID)
		if e != nil || !dir.IsDir() || dir.Mode()&os.ModeSymlink != 0 {
			out.RetainedFiles++
			continue
		}
		rel := filepath.FromSlash(ref.Path)
		f, e := rt.Lstat(rel)
		if e != nil || !f.Mode().IsRegular() {
			out.RetainedFiles++
			continue
		}
		v, e := digestFile(rt, ref.Path)
		if e != nil || v.Size != ref.Size || !strings.EqualFold(v.SHA, ref.Hash) {
			out.RetainedFiles++
			continue
		}
		if e = rt.Remove(rel); e != nil {
			out.RetainedFiles++
		}
	}
	// Remove only known empty directories. Never recursively remove a directory
	// that may contain an untracked file.
	for _, id := range out.IDs {
		_ = rt.Remove(id)
	}
	return out, nil
}
