package sessionflow

import (
	"agentfusion/native/internal/kernel/persistence"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

type assetScope struct {
	sid, pid, title, project, root string
	db                             *persistence.DB
	legacy                         bool
}
type asset struct {
	a    assetScope
	head M
	rows []M
}
type legacyCatalog struct {
	db     *persistence.DB
	scopes []assetScope
}

// AttachLegacyCopy opens only the exact, explicitly selected test copy underneath the
// pilot root, never a request-supplied database or an editable catalog. Read-only and
// scope-locked; no business session is imported into the runnable pilot writer.
func (v *Server) AttachLegacyCopy(scopes map[string]string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.closing || len(v.runs) > 0 {
		return errors.New("server busy")
	}
	if len(scopes) > 100 {
		return errors.New("too many copy scopes")
	}
	if len(scopes) == 0 {
		if v.legacy != nil {
			e := v.legacy.db.Close()
			v.legacy = nil
			return e
		}
		return nil
	}
	root := filepath.Join(v.root, "legacy-copy")
	file := filepath.Join(root, "data", "fusion.db")
	snap := filepath.Join(root, "harness", "artifacts")
	for _, p := range []string{root, file, snap} {
		resolved, e := filepath.EvalSymlinks(p)
		if e != nil || !strings.EqualFold(filepath.Clean(p), resolved) {
			return errors.New("legacy copy missing or linked")
		}
	}
	db, e := persistence.OpenReadOnly(file)
	if e != nil {
		return e
	}
	ls := &legacyCatalog{db: db}
	for sid, pid := range scopes {
		if !validID.MatchString(sid) || !validID.MatchString(pid) || sid == "" || v.projectRoot(pid) != "" || v.records[sid].ID != "" {
			db.Close()
			return errors.New("ambiguous legacy scope")
		}
		x, e := db.ReadLegacySession(sid, pid, 0)
		if e != nil {
			db.Close()
			return e
		}
		ls.scopes = append(ls.scopes, assetScope{sid, pid, s(x.Session["title"]), s(x.Project["name"]), snap, db, true})
	}
	if v.legacy != nil {
		v.legacy.db.Close()
	}
	v.legacy = ls
	return nil
}
func (v *Server) snapshotRoot() string { return filepath.Join(v.root, "harness", "artifacts") }
func (v *Server) scopesOf(sid string) ([]assetScope, error) {
	ls := []assetScope{}
	for _, proj := range v.projectList() {
		rows, e := v.db.ListPilotArtifacts(proj.ID)
		if e != nil {
			return nil, e
		}
		seen := map[string]bool{}
		for _, m := range rows {
			id := s(m["session_id"])
			if id == "" || seen[id] || (sid != "" && sid != id) {
				continue
			}
			seen[id] = true
			title := ""
			if r, ok := v.records[id]; ok {
				title = r.Title
			}
			ls = append(ls, assetScope{id, proj.ID, title, v.projectName(proj.ID), v.snapshotRoot(), v.db, false})
		}
	}
	if v.legacy != nil {
		for _, a := range v.legacy.scopes {
			if sid == "" || sid == a.sid {
				ls = append(ls, a)
			}
		}
	}
	return ls, nil
}
func (v *Server) assets(scopes []assetScope) ([]asset, error) {
	out := []asset{}
	known := map[string]bool{}
	for _, sc := range scopes {
		var h []M
		var vs map[string][]M
		var e error
		if sc.legacy {
			x, err := sc.db.ReadLegacySession(sc.sid, sc.pid, 0)
			if err != nil {
				return nil, err
			}
			h, vs = x.Artifacts, x.Versions
		} else {
			h, vs, e = sc.db.PilotArtifactCatalog(sc.sid, sc.pid)
			if e != nil {
				return nil, e
			}
		}
		for _, head := range h {
			if s(head["session_id"]) != sc.sid || s(head["project_id"]) != sc.pid {
				return nil, persistence.ErrScope
			}
			id := s(head["artifact_id"])
			if known[id] {
				return nil, bad(409, "不同已授权范围具有相同标识")
			}
			known[id] = true
			r := vs[id]
			sort.SliceStable(r, func(i, j int) bool { return numberV(r[i]["version"]) < numberV(r[j]["version"]) })
			out = append(out, asset{sc, head, r})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		x, y := s(out[i].head["last_delivered_at"]), s(out[j].head["last_delivered_at"])
		if x == y {
			return s(out[i].head["artifact_id"]) < s(out[j].head["artifact_id"])
		}
		return x > y
	})
	return out, nil
}
func numberV(x any) int {
	switch n := x.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	case string:
		q, _ := strconv.Atoi(n)
		return q
	}
	return 0
}
func (a asset) read(n int) (M, []byte, error) {
	if a.a.legacy {
		return a.a.db.ReadLegacyArtifact(a.a.root, a.a.sid, a.a.pid, s(a.head["artifact_id"]), int64(n))
	}
	return a.a.db.ReadPilotArtifact(a.a.root, a.a.sid, a.a.pid, s(a.head["artifact_id"]), int64(n))
}
func (a asset) available() (M, []byte, int) {
	head := numberV(a.head["current_version"])
	for i := len(a.rows) - 1; i >= 0; i-- {
		n := numberV(a.rows[i]["version"])
		if n < 1 || n > head {
			continue
		}
		if m, b, e := a.read(n); e == nil {
			return m, b, n
		}
	}
	return nil, nil, 0
}
func (a asset) meta(n int) M {
	h := M{}
	for k, v := range a.head {
		h[k] = v
	}
	h["session_title"] = a.a.title
	h["project_name"] = a.a.project
	h["available"] = n > 0
	h["available_version"] = n
	h["available_storage"] = nil
	if n > 0 {
		h["available_storage"] = "snapshot"
	}
	h["fallback"] = n > 0 && n != numberV(h["current_version"])
	return h
}

var placeholder = regexp.MustCompile("(?i)^(?:todo|tbd|wip|draft|占位|待补充|待填写|待定|内容待定|placeholder|lorem ipsum|sample text|无|空|none|n/a|nothing|空文件|暂无内容)[。.,，\\s]*$")
var excludeFile = regexp.MustCompile("(?i)截图|截屏|screenshot|screen[_-]?shot|capture|草稿|draft|^(?:build|编译|构建)[-_.]?(?:log|日志)")
var buildLog = regexp.MustCompile("(?i)(^|[-_.])(build|编译|构建)([-_.]|$)")

func artifactType(name string) string {
	switch strings.ToLower(path.Ext(name)) {
	case ".md", ".markdown", ".txt", ".log":
		return "text"
	case ".pdf", ".docx", ".doc", ".pptx", ".ppt", ".rtf":
		return "document"
	case ".csv", ".tsv", ".xlsx", ".xls":
		return "table"
	case ".png", ".jpg", ".jpeg", ".webp", ".gif":
		return "image"
	case ".zip":
		return "archive"
	case ".json", ".js", ".mjs", ".ts", ".tsx", ".jsx", ".html", ".css", ".yaml", ".yml", ".toml", ".ini", ".cfg", ".py", ".sh", ".ps1", ".bat", ".xml", ".svg":
		return "code"
	}
	return ""
}
func isBinaryArtifactExt(ext string) bool {
	switch strings.ToLower(ext) {
	case ".pdf", ".docx", ".doc", ".pptx", ".ppt", ".xlsx", ".xls", ".png", ".jpg", ".jpeg", ".webp", ".gif", ".zip":
		return true
	}
	return false
}
func admitBytes(name string, data []byte) bool {
	ext := strings.ToLower(path.Ext(name))
	if artifactType(name) == "" || excludeFile.MatchString(name) || ext == ".log" && buildLog.MatchString(name) {
		return false
	}
	if len(data) == 0 || len(data) > 32<<20 {
		return false
	}
	if isBinaryArtifactExt(ext) {
		switch ext {
		case ".pdf":
			return bytes.Contains(data[:min(len(data), 1024)], []byte("%PDF-"))
		case ".docx", ".pptx", ".xlsx", ".zip":
			return len(data) >= 4 && data[0] == 'P' && data[1] == 'K' && (data[2] == 3 || data[2] == 5)
		case ".png":
			return len(data) >= 8 && string(data[:4]) == "\x89PNG"
		case ".jpg", ".jpeg":
			return len(data) >= 3 && data[0] == 0xff && data[1] == 0xd8 && data[2] == 0xff
		case ".gif":
			return len(data) >= 6 && (string(data[:6]) == "GIF87a" || string(data[:6]) == "GIF89a")
		case ".webp":
			return len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP"
		default:
			return true
		}
	}
	return admit(name, string(data))
}
func admit(name, content string) bool {
	ext := strings.ToLower(path.Ext(name))
	if artifactType(name) == "" || isBinaryArtifactExt(ext) || excludeFile.MatchString(name) || ext == ".log" && buildLog.MatchString(name) {
		return false
	}
	text := strings.TrimSpace(content)
	if text == "" || placeholder.MatchString(text) {
		return false
	}
	if ext == ".json" {
		var x any
		if json.Unmarshal([]byte(content), &x) != nil {
			return false
		}
		switch x.(type) {
		case map[string]any, []any:
			return true
		}
		return false
	}
	return true
}
func (v *Server) commitFile(ctx context.Context, r *record, f *file, tid, callID string) error {
	return v.commitFileBytes(ctx, r, f, []byte(f.Content), tid, callID)
}
func (v *Server) commitFileBytes(ctx context.Context, r *record, f *file, raw []byte, tid, callID string) error {
	if !admitBytes(f.Name, raw) {
		return errors.New("不支持或不合格的交付文件：请勿把草稿、空文件、占位或损坏文件伪装为成果")
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(raw))
	d := persistence.Delivery{ArtifactID: f.Artifact, ProjectID: r.Project, ProjectRoot: v.projectRoot(r.Project), ProjectName: v.projectName(r.Project), SessionTitle: r.Title, SessionPreset: r.Preset, SessionID: r.ID, FileID: f.ID, Path: f.Name, Title: f.Name, Type: artifactType(f.Name), Source: "agent", At: f.Updated, TurnID: tid, EventKind: "deliver", EventKey: r.ID + ":" + tid + ":" + callID, ExpectedVersion: int64(f.Version)}
	out, e := v.db.CommitPilotDelivery(ctx, v.snapshotRoot(), d, raw, func(x persistence.DeliveryResult) (json.RawMessage, error) {
		if x.Version < 1 {
			return nil, errors.New("invalid committed version")
		}
		f.Version = int(x.Version)
		f.LatestDigest = digest
		f.History = nil
		f.Bytes = len(raw)
		r.Files[f.Name] = *f
		if r.Plan || r.Goal || r.ReviewRequested {
			r.Pending = &binding{f.Artifact, f.Version, f.ID, f.Name}
			r.DeliveryTurn = tid
		}
		r.Updated = now()
		encoded, e := json.Marshal(r)
		if len(encoded) > 24<<20 {
			return nil, errors.New("session quota reached")
		}
		return encoded, e
	})
	if e != nil {
		return errors.New("版本事务未能提交；原记录保持不变")
	}
	if out.Duplicate {
		return errors.New("已记录的交付事件；不会重放")
	}
	v.records[r.ID] = *r
	return nil
}
func (v *Server) verified(r record, b *binding, plan bool) bool {
	if !current(r, b, plan) {
		return false
	}
	heads, _, e := v.db.PilotArtifactCatalog(r.ID, r.Project)
	if e != nil {
		return false
	}
	for _, h := range heads {
		if h["artifact_id"] == b.ID && h["file_id"] == b.File && h["status"] == "active" && numberV(h["current_version"]) == b.Version {
			_, data, e := v.db.ReadPilotArtifact(v.snapshotRoot(), r.ID, r.Project, b.ID, int64(b.Version))
			return e == nil && (!plan || string(data) == r.Files[b.Name].Content)
		}
	}
	return false
}
func preview(name string, b []byte) (t string, truncated, binary bool) {
	const maxN = 200000
	ext := strings.ToLower(path.Ext(name))
	ok := strings.Contains("|.md|.txt|.json|.py|.js|.mjs|.ts|.tsx|.jsx|.html|.css|.yml|.yaml|.csv|.log|.sh|.ps1|.toml|.ini|.cfg|.xml|.svg|", "|"+ext+"|")
	if !ok {
		return "", false, true
	}
	n := min(len(b), maxN)
	s := strings.ToValidUTF8(string(b[:n]), string(utf8.RuneError))
	if n < len(b) {
		return s + fmt.Sprintf("\n\n…（已截断，完整文件 %d 字节）", len(b)), true, false
	}
	return s, false, false
}
func bytesOut(w http.ResponseWriter, name string, b []byte, attachment bool) {
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	disp := "inline"
	if attachment {
		disp = "attachment"
	}
	w.Header().Set("Content-Disposition", mime.FormatMediaType(disp, map[string]string{"filename": path.Base(name)}))
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	w.WriteHeader(200)
	_, _ = w.Write(b)
}
func qint(r *http.Request, key string, def, lo, hi int) int {
	i, e := strconv.Atoi(r.URL.Query().Get(key))
	if e != nil {
		return def
	}
	return min(hi, max(lo, i))
}
func isArtifactRoute(p []string) bool {
	return len(p) >= 2 && p[0] == "api" && (p[1] == "artifacts" || len(p) >= 4 && (p[1] == "sessions" || p[1] == "projects") && p[3] == "artifacts")
}

// serveArtifacts only serves reviewed IDs, scoped collections and versioned bytes. No
// path from an HTTP query is ever interpreted as a disk filename or database path.
func (v *Server) serveArtifacts(w http.ResponseWriter, r *http.Request, p []string) {
	if r.Method != "GET" {
		fail(w, bad(501, "试用不支持归入/删除旧产物"))
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.closing {
		fail(w, bad(503, "服务正在关闭"))
		return
	}
	sid, pid := "", ""
	if p[1] == "sessions" {
		sid = p[2]
		rec, ok := v.records[sid]
		legacy := false
		if v.legacy != nil {
			for _, sc := range v.legacy.scopes {
				if sc.sid == sid {
					legacy = true
					break
				}
			}
		}
		if !ok && !legacy {
			fail(w, bad(404, "session not found"))
			return
		}
		if len(p) > 4 {
			if !ok || len(p) > 6 || len(p) == 6 && p[5] != "raw" {
				fail(w, bad(404, "file not found"))
				return
			}
			if im, ok := findImage(rec, p[4]); ok {
				data, valid := imageBytes(rec, im)
				if !valid {
					fail(w, bad(409, "图片内容不匹配"))
					return
				}
				bytesOut(w, im.Name, data, len(p) == 5)
				return
			}
			if f, yes := findInput(rec, p[4]); yes {
				bytesOut(w, path.Base(f.Path), f.bytes(), len(p) == 5)
				return
			}
			for _, f := range rec.Files {
				if p[4] == f.ID {
					if f.Binary && f.Artifact != "" && f.Version > 0 {
						if _, raw, err := v.db.ReadPilotArtifact(v.snapshotRoot(), sid, rec.Project, f.Artifact, int64(f.Version)); err == nil {
							bytesOut(w, f.Name, raw, len(p) == 5)
							return
						}
					}
					bytesOut(w, f.Name, []byte(f.Content), len(p) == 5)
					return
				}
			}
			fail(w, bad(404, "file not found"))
			return
		}
	}
	if p[1] == "projects" && len(p) == 4 {
		pid = p[2]
	} else if len(p) == 4 && p[1] == "artifacts" && p[2] == "project" {
		pid = p[3]
	}
	scopes, scopeErr := v.scopesOf(sid)
	if scopeErr != nil {
		fail(w, scopeErr)
		return
	}
	if pid != "" {
		found := v.projectRoot(pid) != ""
		if v.legacy != nil {
			for _, a := range v.legacy.scopes {
				if a.pid == pid {
					found = true
					break
				}
			}
		}
		if !found {
			fail(w, bad(404, "project not found"))
			return
		}
		keep := scopes[:0]
		for _, a := range scopes {
			if a.pid == pid {
				keep = append(keep, a)
			}
		}
		scopes = keep
	}
	assets, e := v.assets(scopes)
	if e != nil {
		fail(w, e)
		return
	}
	if sid != "" {
		arr := []M{}
		for _, a := range assets {
			_, _, n := a.available()
			arr = append(arr, a.meta(n))
		}
		reply(w, 200, M{"session_id": sid, "artifacts": arr})
		return
	}
	if pid != "" {
		needle := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
		typ := r.URL.Query().Get("type")
		arr := []M{}
		name := v.projectName(pid)
		for _, a := range assets {
			name = a.a.project
			if a.head["status"] != "active" || typ != "" && a.head["type"] != typ || !strings.Contains(strings.ToLower(s(a.head["title"])+"\n"+s(a.head["path"])), needle) {
				continue
			}
			_, _, n := a.available()
			if n > 0 {
				arr = append(arr, a.meta(n))
			}
		}
		offset, limit := qint(r, "offset", 0, 0, 1<<30), qint(r, "limit", 50, 1, 200)
		total := len(arr)
		start := min(total, offset)
		end := min(total, start+limit)
		reply(w, 200, M{"ok": true, "project": M{"id": pid, "name": name}, "total": total, "offset": offset, "limit": limit, "has_more": end < total, "artifacts": arr[start:end]})
		return
	}
	if len(p) == 2 {
		groups := []M{}
		index := map[string]int{}
		bound := qint(r, "latest", 3, 1, 10)
		for _, a := range assets {
			if a.head["status"] != "active" {
				continue
			}
			_, _, n := a.available()
			if n == 0 {
				continue
			}
			i, ok := index[a.a.pid]
			if !ok {
				i = len(groups)
				index[a.a.pid] = i
				groups = append(groups, M{"project_id": a.a.pid, "project_name": a.a.project, "total": 0, "latest": []M{}})
			}
			g := groups[i]
			g["total"] = g["total"].(int) + 1
			latest := g["latest"].([]M)
			if len(latest) < bound {
				g["latest"] = append(latest, a.meta(n))
			}
		}
		reply(w, 200, M{"groups": groups, "unassigned_count": 0, "unassigned_available": 0})
		return
	}
	if p[1] != "artifacts" || len(p) < 3 || len(p) > 4 {
		fail(w, bad(404, "artifact not found"))
		return
	}
	for _, a := range assets {
		if a.head["artifact_id"] != p[2] {
			continue
		}
		m, data, n := a.available()
		meta := a.meta(n)
		if len(p) == 3 || p[3] == "versions" {
			reply(w, 200, M{"artifact": meta, "versions": a.rows})
			return
		}
		if p[3] != "raw" && p[3] != "preview" {
			fail(w, bad(404, "unknown artifact operation"))
			return
		}
		if key := r.URL.Query().Get("version"); key != "" {
			requested, err := strconv.Atoi(key)
			if err != nil || requested < 1 {
				fail(w, bad(400, "invalid artifact version"))
				return
			}
			present := false
			for _, row := range a.rows {
				if numberV(row["version"]) == requested {
					present = true
					break
				}
			}
			if !present {
				fail(w, bad(404, "version not found"))
				return
			}
			m, data, err = a.read(requested)
			if err != nil {
				code := 410
				if strings.Contains(err.Error(), "checksum") || strings.Contains(err.Error(), "size mismatch") {
					code = 422
				}
				fail(w, bad(code, "不可读取或内容校验失败"))
				return
			}
			n = requested
		}
		if n < 1 {
			fail(w, bad(410, "没有可用的版本"))
			return
		}
		if p[3] == "raw" {
			bytesOut(w, s(a.head["title"]), data, false)
			return
		}
		t, tr, bin := preview(s(a.head["path"]), data)
		reply(w, 200, M{"artifact_id": a.head["artifact_id"], "title": a.head["title"], "type": a.head["type"], "session_id": a.a.sid, "session_title": a.a.title, "project_id": a.a.pid, "version": m, "available_version": meta["available_version"], "fallback": n != numberV(a.head["current_version"]) && r.URL.Query().Get("version") == "", "notice": "", "storage": "snapshot", "binary": bin, "truncated": tr, "content": t, "artifact": meta})
		return
	}
	fail(w, bad(404, "artifact not found"))
}

var _ = os.ErrClosed
