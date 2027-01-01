package persistence

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

var storageID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,96}$`)

type Delivery struct {
	ProjectRoot, ProjectName, SessionTitle, SessionPreset                            string
	ArtifactID, ProjectID, SessionID, FileID, Path, Title, Type, Source, Description string
	EventKey, EventKind, TurnID, Note, At                                            string
	MessageSeq                                                                       *int64
	ExpectedVersion                                                                  int64
}
type DeliveryResult struct {
	Version              int64
	StoragePath          string
	Duplicate, Unchanged bool
}

var ErrVersionConflict = errors.New("artifact current version differs")
var ErrScope = errors.New("artifact identity not in source scope")

func nullText(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// CommitApprovedDelivery is the storage boundary, not the admission boundary.
// Only call AFTER checking actor, write permission, file ownership, input
// protection, format and source snapshot at the session layer. No tool/API
// exposes this candidate method. Bytes are never fetched from model paths.
func (db *DB) CommitApprovedDelivery(snapshotRoot string, d Delivery, data []byte) (DeliveryResult, error) {
	return db.commitDelivery(context.Background(), snapshotRoot, d, data, nil)
}
func (db *DB) CommitPilotDelivery(ctx context.Context, snapshotRoot string, d Delivery, data []byte, build func(DeliveryResult) (json.RawMessage, error)) (DeliveryResult, error) {
	if ctx == nil || build == nil || !validPilotID(d.SessionID) || d.EventKey == "" || d.ProjectID == "" || !filepath.IsAbs(d.ProjectRoot) || !fs.ValidPath(d.Path) || strings.ContainsAny(d.Path, "\\:") {
		return DeliveryResult{}, ErrScope
	}
	return db.commitDelivery(ctx, snapshotRoot, d, data, build)
}
func (db *DB) commitDelivery(ctx context.Context, snapshotRoot string, d Delivery, data []byte, build func(DeliveryResult) (json.RawMessage, error)) (DeliveryResult, error) {
	var out DeliveryResult
	if !storageID.MatchString(d.ArtifactID) || d.SessionID == "" || d.FileID == "" || d.At == "" || d.ExpectedVersion < 0 || len(data) == 0 || len(data) > 50<<20 {
		return out, errors.New("invalid approved artifact")
	}
	if d.EventKind == "" {
		d.EventKind = "deliver"
	}
	if d.Type == "" {
		d.Type = "file"
	}
	if d.Source == "" {
		d.Source = "agent"
	}
	if !filepath.IsAbs(snapshotRoot) {
		return out, errors.New("absolute snapshot root required")
	}
	rt, e := os.OpenRoot(snapshotRoot)
	if e != nil {
		return out, e
	}
	defer rt.Close()
	want := fmt.Sprintf("%x", sha256.Sum256(data))
	db.mu.Lock()
	defer db.mu.Unlock()
	owned := ""
	e = db.tx(func() error {
		if er := ctx.Err(); er != nil {
			return er
		}
		if build != nil {
			if e := db.verifyLiveScope(d.SessionID, d.ProjectID); e != nil {
				return e
			}
		}
		finish := func() error {
			if e := ctx.Err(); e != nil {
				return e
			}
			if build == nil {
				return nil
			}
			raw, e := build(out)
			if e != nil {
				return e
			}
			if !json.Valid(raw) {
				return errors.New("invalid session binding state")
			}
			if e = ctx.Err(); e != nil {
				return e
			}
			_, e = db.query("UPDATE kv SET v=? WHERE k=?", string(raw), pilotPrefix+d.SessionID)
			return e
		}
		if d.EventKey != "" {
			r, e := db.query("SELECT ev.artifact_id,COALESCE(a.project_id,''),a.session_id,a.file_id FROM artifact_events ev LEFT JOIN artifacts a ON a.artifact_id=ev.artifact_id WHERE ev.event_key=?", d.EventKey)
			if e != nil {
				return e
			}
			if len(r) != 0 {
				if r[0][0].s != d.ArtifactID || r[0][1].s != d.ProjectID || r[0][2].s != d.SessionID || r[0][3].s != d.FileID {
					return ErrScope
				}
				out.Duplicate = true
				return nil
			}
		}
		if build != nil {
			if e := db.ensurePilotSources(d); e != nil {
				return e
			}
		}
		r, e := db.query("SELECT COALESCE(project_id,''),session_id,file_id,current_version FROM artifacts WHERE artifact_id=?", d.ArtifactID)
		if e != nil {
			return e
		}
		version := int64(0)
		exists := len(r) > 0
		if exists {
			v := r[0]
			if v[0].s != d.ProjectID || v[1].s != d.SessionID || v[2].s != d.FileID {
				return ErrScope
			}
			version, e = strconv.ParseInt(v[3].s, 10, 64)
			if e != nil {
				return e
			}
		}
		if version != d.ExpectedVersion {
			return ErrVersionConflict
		}
		addEvent := func() error {
			if d.EventKey == "" {
				return nil
			}
			_, e := db.query("INSERT INTO artifact_events(event_key,artifact_id,kind,created_at) VALUES(?,?,?,?)", d.EventKey, d.ArtifactID, d.EventKind, d.At)
			return e
		}
		if exists && d.EventKind == "deliver" && version > 0 {
			previous, e := db.query("SELECT content_hash,storage_path FROM artifact_versions WHERE artifact_id=? AND version=?", d.ArtifactID, version)
			if e != nil {
				return e
			}
			if len(previous) > 0 && previous[0][0].s == want {
				out = DeliveryResult{Version: version, StoragePath: previous[0][1].s, Unchanged: true}
				if e := addEvent(); e != nil {
					return e
				}
				return finish()
			}
		}
		version++
		if e = rt.MkdirAll(d.ArtifactID, 0700); e != nil {
			return e
		}
		// Request-independent random suffix ensures cleanup cannot unlink another
		// delivery's snapshot. Extensions are display hints only, never paths.
		var tag [12]byte
		if _, e = rand.Read(tag[:]); e != nil {
			return e
		}
		ext := strings.ToLower(filepath.Ext(d.Path))
		if len(ext) > 16 || strings.Trim(ext, ".abcdefghijklmnopqrstuvwxyz0123456789") != "" {
			ext = ""
		}
		rel := fmt.Sprintf("%s/v%d-%s%s", d.ArtifactID, version, hex.EncodeToString(tag[:]), ext)
		p := filepath.FromSlash(rel)
		f, e := rt.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			return e
		}
		owned = rel
		_, e = f.Write(data)
		if e == nil {
			e = f.Sync()
		}
		closeErr := f.Close()
		if e != nil {
			return e
		}
		if closeErr != nil {
			return closeErr
		}
		h, e := digestFile(rt, rel)
		if e != nil {
			return e
		}
		if h.SHA != want || h.Size != int64(len(data)) {
			return errors.New("unverified artifact snapshot")
		}
		if !exists {
			_, e = db.query("INSERT INTO artifacts(artifact_id,project_id,session_id,file_id,path,title,type,status,source,description,current_version,version_count,availability_state,available_version,available_storage,availability_checked_at,created_at,updated_at,last_delivered_at) VALUES(?,?,?,?,?,?,?,'active',?,?,?,1,'available',?,'snapshot',?,?,?,?)", d.ArtifactID, nullText(d.ProjectID), d.SessionID, d.FileID, d.Path, d.Title, d.Type, d.Source, d.Description, version, version, d.At, d.At, d.At, d.At)
		} else {
			_, e = db.query("UPDATE artifacts SET path=?,title=?,type=?,description=?,status='active',current_version=?,version_count=version_count+1,availability_state='available',available_version=?,available_storage='snapshot',availability_checked_at=?,updated_at=?,last_delivered_at=? WHERE artifact_id=?", d.Path, d.Title, d.Type, d.Description, version, version, d.At, d.At, d.At, d.ArtifactID)
		}
		if e != nil {
			return e
		}
		var seq any
		if d.MessageSeq != nil {
			seq = *d.MessageSeq
		}
		_, e = db.query("INSERT INTO artifact_versions(artifact_id,version,turn_id,message_seq,storage_path,file_id,path,content_hash,size,note,created_at) VALUES(?,?,?,?,?,?,?,?,?,?,?)", d.ArtifactID, version, nullText(d.TurnID), seq, rel, d.FileID, d.Path, want, len(data), nullText(d.Note), d.At)
		if e != nil {
			return e
		}
		if e = addEvent(); e != nil {
			return e
		}
		out = DeliveryResult{Version: version, StoragePath: rel}
		return finish()
	})
	if e != nil && owned != "" {
		// If commit/rollback outcome is unknown, retain the uniquely owned file
		// rather than deleting anything potentially referenced.
		r, probe := db.query("SELECT 1 FROM artifact_versions WHERE storage_path=? LIMIT 1", owned)
		if probe == nil && len(r) == 0 {
			if removeErr := rt.Remove(filepath.FromSlash(owned)); removeErr != nil && !errors.Is(removeErr, fs.ErrNotExist) {
				return DeliveryResult{}, errors.Join(e, removeErr)
			}
		}
	}
	return out, e
}
