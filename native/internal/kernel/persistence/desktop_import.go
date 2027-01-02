package persistence

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"agentfusion/native/internal/kernel/catalog"
)

// A desktop root is published exactly once, after BOTH new stores are closed
// and independently reopened. The input is an offline, checkpointed copy;
// no copied approval/configuration, old absolute project path, or old turn
// is allowed to drive execution. The old databases remain separately intact.
type DesktopImportOptions struct{ Project, Provider, Endpoint, Model, Protocol string }
type DesktopImportReport struct {
	Stage                                                      string `json:"stage"`
	Sessions, Messages, Files, Versions, Usage, ActiveBranches int
	Cursor                                                     int64 `json:"cursor"`
}

const freshProject = "pilot-project"

var desktopSessionID = regexp.MustCompile("^[a-zA-Z0-9_-]{1,80}$")

const importMax = 20 << 20

func ImportOfflineDesktop(ctx context.Context, source, out string, opt DesktopImportOptions) (DesktopImportReport, error) {
	return importOfflineDesktop(ctx, source, out, opt, nil)
}
func importOfflineDesktop(ctx context.Context, source, out string, opt DesktopImportOptions, beforePublish func() error) (r DesktopImportReport, err error) {
	r.Stage = "preflight"
	cfg, e := catalog.Normalize(catalog.Config{Provider: opt.Provider, Base: opt.Endpoint})
	if cfg.Key != "" || e != nil || opt.Model == "" || !utf8.ValidString(opt.Model) || len(opt.Model) > 256 || strings.ContainsAny(opt.Model, "\x00\n\r") || !slices.Contains([]string{"openai-completions", "openai-responses", "anthropic-messages"}, opt.Protocol) || (opt.Project != "" && !desktopSessionID.MatchString(opt.Project)) {
		return r, errors.New("invalid explicit project/model binding")
	}
	// Owned, release-free read handles deny write/delete opens on Windows.
	// openFrozen and final comparison also check for WAL/SHM/journal sidecars.
	if !filepath.IsAbs(source) || filepath.Clean(source) != source {
		return r, ErrScope
	}
	real, e := filepath.EvalSymlinks(source)
	if e != nil || !strings.EqualFold(real, source) {
		return r, ErrScope
	}
	rt, e := os.OpenRoot(source)
	if e != nil {
		return r, e
	}
	defer rt.Close()
	// Explicitly refuse both a running old Node writer and a partial Go import,
	// even if an idle process has not opened its database yet.
	for _, n := range []string{".agentfusion-go-v1", "desktop-owner.json", "pilot-owner.lock"} {
		if _, x := rt.Lstat(n); !errors.Is(x, fs.ErrNotExist) {
			return r, errors.New("source is not an offline legacy copy")
		}
	}
	if _, x := rt.Lstat(".agentfusion.lock"); x == nil {
		if e := checkPlainPath(rt, ".agentfusion.lock"); e != nil {
			return r, e
		}
		f, e := leaseFrozenFile(filepath.Join(source, ".agentfusion.lock"))
		if e != nil {
			return r, errors.New("desktop owner is still active")
		}
		defer f.Close()
	} else if !errors.Is(x, fs.ErrNotExist) {
		return r, x
	}
	for _, p := range []string{"data/fusion.db", "data/kernel.db"} {
		if e = checkPlainPath(rt, p); e != nil {
			return r, e
		}
		f, e := leaseFrozenFile(filepath.Join(source, filepath.FromSlash(p)))
		if e != nil {
			return r, errors.New("source database has a writer or cannot be held")
		}
		defer f.Close()
	}
	r.Stage = "backup-verify-rollback"
	checks, e := RehearseMigration(ctx, source, out)
	if e != nil {
		return r, e
	}
	if checks.Stage != "complete" {
		return r, errors.New("incomplete rehearsal")
	}
	// Upgraded COPY is for reading only. No legacy KV, pending approval or
	// project path is copied into the new software's active database.
	root := filepath.Join(out, "candidate")
	from, e := os.OpenRoot(root)
	if e != nil {
		return r, e
	}
	defer from.Close()
	old, e := OpenReadOnly(filepath.Join(root, "data", "fusion.db"))
	if e != nil {
		return r, e
	}
	defer old.Close()
	kernel, e := OpenReadOnly(filepath.Join(root, "data", "kernel.db"))
	if e != nil {
		return r, e
	}
	defer kernel.Close()
	r.Stage = "select-project"
	ids, e := old.query("SELECT session_id FROM harness_sessions WHERE COALESCE(project_id,'')=? ORDER BY session_id", opt.Project)
	if e != nil || len(ids) == 0 {
		return r, errors.New("selected project has no available sessions")
	}
	r.Stage = "stage"
	final := filepath.Join(out, "desktop")
	stage, e := os.MkdirTemp(out, ".desktop-unpublished-")
	if e != nil {
		return r, e
	}
	// With no ready marker the host refuses every partial root; .pending also
	// makes an unfinished root nonempty even before either database exists.
	if e = os.WriteFile(filepath.Join(stage, ".import-pending"), []byte("offline projection v1\n"), 0600); e != nil {
		return r, e
	}
	to, e := os.OpenRoot(stage)
	if e != nil {
		return r, e
	}
	defer to.Close()
	for _, p := range []string{"data", "workspace", "harness/artifacts"} {
		if e = to.MkdirAll(filepath.FromSlash(p), 0700); e != nil {
			return r, e
		}
	}
	db, e := OpenPilotBusiness(filepath.Join(stage, "data", "go-pilot.db"))
	if e != nil {
		return r, e
	}
	defer db.Close()
	e = db.tx(func() error {
		for _, row := range ids {
			if e := ctx.Err(); e != nil {
				return e
			}
			sid := row[0].s
			if !desktopSessionID.MatchString(sid) {
				return ErrScope
			}
			if e := importSession(ctx, old, kernel, db, from, to, final, sid, opt, cfg, &r); e != nil {
				return e
			}
			r.Sessions++
		}
		return ctx.Err()
	})
	if e != nil {
		return r, e
	}
	if e = db.Integrity(); e != nil {
		return r, e
	}
	if e = db.Close(); e != nil {
		return r, e
	}
	r.Stage = "reopen"
	db2, e := OpenPilotBusiness(filepath.Join(stage, "data", "go-pilot.db"))
	if e != nil {
		return r, e
	}
	states, e := db2.LoadPilotSessions()
	ce := db2.Close()
	if e != nil || ce != nil || len(states) != r.Sessions {
		return r, errors.New("projection readback mismatch")
	}
	journal := filepath.Join(stage, "data", "go-events.db")
	j, _, e := OpenEventJournal(journal)
	if e != nil {
		return r, e
	}
	e = j.seedImportBase(checks.EventSequence)
	ce = j.Close()
	if e != nil {
		return r, e
	}
	if ce != nil {
		return r, ce
	}
	j, last, e := OpenEventJournal(journal)
	if e != nil {
		return r, e
	}
	r.Cursor = int64(last)
	ce = j.Close()
	if ce != nil || r.Cursor != checks.EventSequence {
		return r, errors.New("event frontier readback mismatch")
	}
	// Publish path and non-sensitive receipt last. If interrupted re-run with
	// a new output. Do not delete/over-write old data or an existing result.
	if e = ctx.Err(); e != nil {
		return r, e
	}
	r.Stage = "verified"
	msg, e := json.Marshal(r)
	if e != nil {
		return r, e
	}
	if e = os.WriteFile(filepath.Join(stage, "import-receipt.json"), msg, 0600); e != nil {
		return r, e
	}
	if beforePublish != nil {
		if e = beforePublish(); e != nil {
			return r, e
		}
	}
	if e = to.Remove(".import-pending"); e != nil {
		return r, e
	}
	if e = os.WriteFile(filepath.Join(stage, ".agentfusion-go-v1"), []byte("AgentFusion Go desktop v1\n"+final+"\n"), 0600); e != nil {
		return r, e
	}
	if e = to.Close(); e != nil {
		return r, e
	}
	if e = os.Rename(stage, final); e != nil {
		return r, e
	}
	r.Stage = "complete"
	return r, nil
}

type importedInput struct {
	ID, Path, Content, Description, Updated string
	BinaryData                              []byte `json:",omitempty"`
}

func importSession(ctx context.Context, old, kernel, db *DB, src, dst *os.Root, final, sid string, opt DesktopImportOptions, cfg catalog.Config, r *DesktopImportReport) error {
	type M = map[string]any
	// Preflight the serialized-record quota before allocating bodies. An
	// unsupported size is rejected, never accepted as a truncated history.
	rows, e := old.query("SELECT count(*),coalesce(sum(length(CAST(content AS BLOB))),0) FROM harness_messages WHERE session_id=?", sid)
	if e != nil {
		return e
	}
	if rows[0][0].value.(int64) > 200000 || rows[0][1].value.(int64) > importMax {
		return errors.New("legacy session exceeds safe single-record limit; use recovery archive")
	}
	v, e := old.ReadLegacySession(sid, opt.Project, 0)
	if e != nil {
		return e
	}
	messages, e := old.maps("SELECT seq,speaker,kind,content,ts FROM harness_messages WHERE session_id=? ORDER BY seq", sid)
	if e != nil {
		return e
	}
	history := []M{}
	for i, m := range messages {
		seq, ok := m["seq"].(int64)
		if !ok || seq < 1 || seq >= 9007199254740000 {
			return errors.New("out-of-range legacy message sequence")
		}
		// The UI preserves old seq including gaps. No old tool-call metadata is
		// executable in the model context; restore only visible conversation text.
		role, _ := m["speaker"].(string)
		content, _ := m["content"].(string)
		if !utf8.ValidString(content) {
			return errors.New("non-UTF8 legacy message")
		}
		m["session_id"] = sid
		m["meta"] = nil
		r.Messages++
		if role == "user" || role == "assistant" {
			history = append(history, M{"role": role, "content": []any{M{"type": "text", "text": content}}})
		}
		if i%64 == 0 {
			if e = ctx.Err(); e != nil {
				return e
			}
		}
	}
	history, fromBranch, e := importedBranch(kernel, sid, history)
	if e != nil {
		return e
	}
	if fromBranch {
		r.ActiveBranches++
	}
	inputs := []importedInput{}
	total := 0
	seenFiles := map[string]bool{}
	for _, f := range v.Files {
		fid, _ := f["file_id"].(string)
		name, _ := f["path"].(string)
		if !storageID.MatchString(fid) || seenFiles[fid] || !fs.ValidPath(name) || name == "." || strings.ContainsAny(name, "\\:") {
			return ErrScope
		}
		seenFiles[fid] = true
		rel := "harness/files/" + sid + "/" + name
		if e = checkPlainPath(src, rel); e != nil {
			return e
		}
		sf, e := src.Open(filepath.FromSlash(rel))
		if e != nil {
			return e
		}
		b, e := io.ReadAll(io.LimitReader(sf, int64(importMax-total+1)))
		ce := sf.Close()
		if e != nil {
			return e
		}
		if ce != nil {
			return ce
		}
		total += len(b)
		if total > importMax {
			return errors.New("registered files exceed desktop record limit")
		}
		desc, _ := f["description"].(string)
		upd, _ := f["updated_at"].(string)
		in := importedInput{ID: fid, Path: name, Description: desc, Updated: upd}
		if utf8.Valid(b) && !strings.ContainsRune(string(b), 0) {
			in.Content = string(b)
		} else {
			in.BinaryData = b
		}
		inputs = append(inputs, in)
		r.Files++
	}
	preset, _ := v.Session["preset"].(string)
	if !slices.Contains([]string{"collaborate", "review", "research", "plan", "goal", "document", "operate"}, preset) {
		preset = "review"
	}
	rec := M{"ID": sid, "Project": freshProject, "Title": v.Session["title"], "Preset": preset, "Plan": v.Reopened["plan_mode"] == true, "Goal": v.Reopened["goal_mode"] == true, "State": "idle", "SessionRO": true, "TaskWrite": false, "TurnWrite": false, "DisableChildren": true, "Source": cfg.Provider + "\n" + cfg.Base, "Model": opt.Model, "Protocol": opt.Protocol, "Messages": messages, "History": history, "Inputs": inputs, "Files": M{}, "Actions": M{}, "Turns": M{}, "Created": v.Session["created_at"], "Updated": v.Session["updated_at"], "Imported": true}
	raw, e := json.Marshal(rec)
	if e != nil || len(raw) > importMax {
		return errors.New("converted record exceeds desktop quota")
	}
	if _, e = db.query("INSERT INTO kv(k,v) VALUES(?,?)", pilotPrefix+sid, string(raw)); e != nil {
		return e
	}
	if _, e = db.query("INSERT OR IGNORE INTO projects(id,name,root_path) VALUES(?,?,?)", freshProject, "本地工作区", filepath.Join(final, "workspace")); e != nil {
		return e
	}
	if _, e = db.query("INSERT INTO harness_sessions(session_id,title,preset,project_id,status,state,settings_json) VALUES(?,?,?,?,'active','idle','{}')", sid, v.Session["title"], preset, freshProject); e != nil {
		return e
	}
	// Only exact version bytes and row data from known tables are copied; no
	// schema, triggers, approval request, prepaid credit, active tool or KV.
	for _, h := range v.Artifacts {
		id, _ := h["artifact_id"].(string)
		if !storageID.MatchString(id) {
			return ErrScope
		}
		h["project_id"] = freshProject
		if e = insertAllowed(db, "artifacts", h, "artifact_id project_id session_id file_id path title type status source description current_version version_count availability_state available_version available_storage availability_checked_at created_at updated_at last_delivered_at"); e != nil {
			return e
		}
		for _, ver := range v.Versions[id] {
			path, _ := ver["storage_path"].(string)
			size, ok := ver["size"].(int64)
			hash, _ := ver["content_hash"].(string)
			if !ok || !fs.ValidPath(path) || !strings.HasPrefix(path, id+"/") || strings.ContainsAny(path, "\\:") {
				return ErrScope
			}
			rel := "harness/artifacts/" + path
			if e = checkPlainPath(src, rel); e != nil {
				return e
			}
			if e = copyFile(ctx, src, dst, rel, FileDigest{Size: size, SHA: strings.ToLower(hash)}); e != nil {
				return e
			}
			if e = insertAllowed(db, "artifact_versions", ver, "artifact_id version turn_id message_seq storage_path file_id path content_hash size note created_at"); e != nil {
				return e
			}
			r.Versions++
		}
	}
	var after int64
	for {
		if e = ctx.Err(); e != nil {
			return e
		}
		us, e := old.maps("SELECT id,bot_id,room_id,model,input_tokens,output_tokens,ms,ts,ttft_ms,tps,cache_read_tokens,cache_write_tokens FROM usage WHERE room_id=? AND id>? ORDER BY id LIMIT 128", sid, after)
		if e != nil {
			return e
		}
		for _, u := range us {
			if e = insertAllowed(db, "usage", u, "id bot_id room_id model input_tokens output_tokens ms ts ttft_ms tps cache_read_tokens cache_write_tokens"); e != nil {
				return e
			}
			r.Usage++
			after = u["id"].(int64)
		}
		if len(us) < 128 {
			break
		}
	}
	return nil
}

// Table/column arguments are exclusively compile-time whitelists above.
func insertAllowed(db *DB, tab string, row map[string]any, cols string) error {
	names := strings.Fields(cols)
	args := []any{}
	ph := []string{}
	for _, k := range names {
		val, ok := row[k]
		if !ok {
			return fmt.Errorf("missing import column %s.%s", tab, k)
		}
		args = append(args, val)
		ph = append(ph, "?")
	}
	_, e := db.query("INSERT INTO "+tab+"("+strings.Join(names, ",")+") VALUES("+strings.Join(ph, ",")+")", args...)
	return e
}
