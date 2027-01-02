// Package sessionflow owns the Go desktop session service and the separate synthetic pilot.
package sessionflow

import (
	"agentfusion/native/internal/kernel/execution"
	"agentfusion/native/internal/kernel/extensions"
	"agentfusion/native/internal/kernel/gateway"
	"agentfusion/native/internal/kernel/persistence"
	"agentfusion/native/internal/kernel/turn"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type M = map[string]any
type Notify func(thread, topic, sender string, payload any, persistent bool) error
type binding struct {
	ID      string `json:"artifact_id"`
	Version int    `json:"version"`
	File    string `json:"file_id"`
	Name    string `json:"title"`
}
type file struct {
	LatestDigest                         string
	ID, Artifact, Name, Content, Updated string
	Version                              int
	History                              []string
	Binary                               bool `json:",omitempty"`
	Bytes                                int  `json:",omitempty"`
}
type record struct {
	Board                                                                     *nativeBoard `json:",omitempty"`
	Imported                                                                  bool         `json:",omitempty"`
	Aux                                                                       auxRecord
	pendingImages                                                             []imageUpload
	forceImages                                                               bool
	ImageRefs                                                                 []imageRef     `json:",omitempty"`
	Source                                                                    string         `json:",omitempty"`
	Inputs                                                                    []privateInput `json:",omitempty"`
	FirstInputDisplay, FirstInputTurn                                         string         `json:",omitempty"`
	Compactions                                                               []savedCut
	SummaryRequests                                                           int
	ContextSuspension                                                         M
	Protocol, DeliveryTurn                                                    string
	BrowserEnabled                                                            bool
	DisableChildren                                                           bool
	ID, Project, Title, Preset, State, Model, Created, Updated, Active, Error string
	Plan, Goal, SessionRO, TurnRO, TaskWrite, TurnWrite                       bool
	Approved, Pending, Accepted                                               *binding
	History, Messages                                                         []M
	Files                                                                     map[string]file
	Actions                                                                   map[string]bool
	Turns                                                                     map[string]string
	RequestHash                                                               string
	ReviewRequested                                                           bool
}
type run struct {
	id     string
	stop   context.CancelFunc
	runner *turn.Runner
	ask    map[string]*question
	done   chan struct{}
}
type question struct {
	id, text, created string
	opts              []string
	answer            chan string
	// closed is set under v.mu by whichever side resolves the question first:
	// an HTTP answer, or the asking turn on timeout/stop. The loser sees it.
	closed bool
}
type Server struct {
	desktop           *desktopState
	endpoint          string
	contextTrials     map[string]ContextTrial
	automationMu      sync.Mutex
	automationStopped bool
	legacy            *legacyCatalog
	approvals         *execution.ApprovalBroker
	protocol          string
	external          *externalService
	children          *childService
	snapshots         map[string]*extensions.Snapshot
	mu                sync.Mutex
	live              map[string]*swarmLive // swarm file isolation by board ID (swarm_fs.go)
	swarmActMu        sync.Mutex
	swarmAct          map[string]map[string]string // transient live member activity (boardID -> member -> status)
	root, workspace   string
	db                *persistence.DB
	gw                *gateway.Gateway
	ctx               context.Context
	cancel            context.CancelFunc
	records           map[string]record
	runs              map[string]*run
	publish           Notify
	terminalSink      func(persistence.TerminalBatch) (bool, error)
	terminalPending   bool
	closing           bool
	wg                sync.WaitGroup
	sw                sessionWrites
}

func s(v any) string { t, _ := v.(string); return t }
func o(v any) M      { m, _ := v.(map[string]any); return m }
func now() string    { return time.Now().UTC().Format("2006-01-02T15:04:05.000Z") }
func id(prefix string) string {
	var a [16]byte
	if _, e := rand.Read(a[:]); e != nil {
		panic(e)
	}
	return prefix + hex.EncodeToString(a[:])
}
func onlyLoopback(raw string) bool {
	u, e := url.Parse(raw)
	if e != nil || u.Scheme != "http" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	ip := net.ParseIP(u.Hostname())
	return ip != nil && ip.IsLoopback()
}
func Open(ctx context.Context, root, endpoint string, publish func(thread, topic, sender string, payload any, persistent bool) error) (*Server, error) {
	return OpenWithProtocol(ctx, root, endpoint, "openai-completions", publish)
}

// OpenWithProtocol pins the explicit synthetic profile; no guessing or protocol fallback.
func OpenWithProtocol(ctx context.Context, root, endpoint, protocol string, publish func(thread, topic, sender string, payload any, persistent bool) error) (*Server, error) {
	switch protocol {
	case "openai-completions", "openai-responses", "anthropic-messages":
	default:
		return nil, errors.New("unsupported explicit pilot protocol")
	}
	if ctx == nil || !onlyLoopback(endpoint) || !filepath.IsAbs(root) {
		return nil, errors.New("explicit absolute pilot root and loopback model fixture required")
	}
	return openServer(ctx, root, endpoint, protocol, nil, publish)
}

func OpenDesktop(ctx context.Context, root string, vault Vault, publish Notify) (*Server, error) {
	if ctx == nil || !filepath.IsAbs(root) || vault == nil {
		return nil, errors.New("独立 Go 服务需要独立数据根和凭据保护")
	}
	return openServer(ctx, root, "", "", &desktopState{vault: vault}, publish)
}

func openServer(ctx context.Context, root, endpoint, protocol string, desktop *desktopState, publish Notify) (*Server, error) {
	root = filepath.Clean(root)
	rr, e := filepath.EvalSymlinks(root)
	if e != nil || !strings.EqualFold(rr, root) {
		return nil, errors.New("ambiguous pilot root")
	}
	rt, e := os.OpenRoot(root)
	if e != nil {
		return nil, e
	}
	defer rt.Close()
	for _, dir := range []string{"workspace", "data", "harness", "harness/artifacts"} {
		if e = rt.Mkdir(dir, 0700); e != nil && !errors.Is(e, os.ErrExist) {
			return nil, e
		}
		p, e := rt.Lstat(dir)
		if e != nil || !p.IsDir() || p.Mode()&os.ModeSymlink != 0 {
			return nil, errors.New("invalid pilot directory")
		}
	}
	path := filepath.Join(root, "data", "go-pilot.db")
	if fi, e := os.Lstat(path); e == nil && !fi.Mode().IsRegular() {
		return nil, errors.New("invalid pilot database")
	}
	db, e := persistence.OpenPilotBusiness(path)
	if e != nil {
		return nil, e
	}
	model := M{"id": "pilot-chat", "api": protocol, "baseUrl": strings.TrimSuffix(endpoint, "/"), "contextWindow": 128000, "maxOutputTokens": 4096, "input": []string{"text"}}
	// No Client.Timeout: it would cut a long stream mid-body. Headers are bounded
	// by the transport, body inactivity by the adapters, total time by the turn ctx.
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.ResponseHeaderTimeout = 90 * time.Second
	client := &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	var gw *gateway.Gateway
	if desktop != nil {
		desktop.client = client
		if e = desktop.restore(db); e == nil {
			gw, e = gateway.New(desktop.profile.Models, desktop.profile.Model, desktop.profile.Config.Key, client)
		}
	} else {
		gw, e = gateway.New([]M{model}, "pilot-chat", "", client)
	}
	if e != nil {
		db.Close()
		return nil, e
	}
	c, cancel := context.WithCancel(ctx)
	srv := &Server{desktop: desktop, endpoint: endpoint, contextTrials: map[string]ContextTrial{}, protocol: protocol, root: root, workspace: filepath.Join(root, "workspace"), db: db, gw: gw, ctx: c, cancel: cancel, records: map[string]record{}, runs: map[string]*run{}, publish: publish}
	srv.approvals = execution.NewApprovalBroker(0)
	if e = srv.initApprovalAudit(); e != nil {
		cancel()
		db.Close()
		return nil, e
	}
	srv.children, e = openChildren(root, srv.workspace, gw, srv)
	if e != nil {
		srv.Close()
		return nil, e
	}
	srv.snapshots = make(map[string]*extensions.Snapshot)
	saved, e := db.LoadPilotSessions()
	if e != nil {
		srv.Close()
		return nil, e
	}
	for _, raw := range saved {
		var stamp struct{ Protocol string }
		if json.Unmarshal(raw, &stamp) != nil {
			srv.Close()
			return nil, errors.New("invalid saved protocol")
		}
		if stamp.Protocol == "" {
			stamp.Protocol = "openai-completions"
		}
		if desktop == nil && stamp.Protocol != protocol {
			srv.Close()
			return nil, errors.New("saved session belongs to a different pilot protocol")
		}
	}
	for k, raw := range saved {
		var r record
		if json.Unmarshal(raw, &r) != nil || r.ID != k || r.Files == nil || r.Actions == nil || r.Turns == nil {
			srv.Close()
			return nil, errors.New("invalid persistent pilot session")
		}
		if desktop != nil && (r.Source == "" || r.Model == "") {
			srv.Close()
			return nil, errors.New("会话缺少模型来源")
		}
		if r.Active != "" {
			r.Board.settle("stopped", "服务重启，未重放成员任务")
			srv.closeFS(r.Board, false)
			r.Turns[r.Active] = "interrupted"
			r.State = "attention"
			r.Error = "上次回合被中断，已停止；不会自动重放工具。"
			r.Active = ""
			r.TurnRO = false
			r.Updated = now()
			if e = srv.save(r); e != nil {
				srv.Close()
				return nil, e
			}
		} else {
			srv.records[k] = r
		}
	}
	return srv, nil
}
func (v *Server) Close() error {
	v.mu.Lock()
	if v.closing {
		v.mu.Unlock()
		return nil
	}
	v.closing = true
	v.cancel()
	for _, r := range v.runs {
		r.stop()
	}
	v.mu.Unlock()
	if v.approvals != nil {
		v.approvals.Close()
	}
	v.wg.Wait()
	if v.desktop != nil {
		v.desktop.client.CloseIdleConnections()
	}
	var e error
	if v.children != nil {
		e = v.children.Close()
	}
	if v.legacy != nil {
		e = errors.Join(e, v.legacy.db.Close())
	}
	return errors.Join(e, v.external.Close(), v.db.Close())
}
func (v *Server) save(r record) error {
	return v.saveWithTerminal(r, nil)
}
func (v *Server) saveWithTerminal(r record, pending *persistence.TerminalBatch) error {
	// Callers hold v.mu and must have quiesced r.ID before reading the record.
	if v.writes().inflight[r.ID] {
		return errConcurrentWrite
	}
	raw, e := json.Marshal(r)
	if e != nil {
		return e
	}
	if len(raw) > maxSessionBytes {
		return errors.New("pilot session size limit")
	}
	if e = v.db.SavePilotTerminal(r.ID, raw, pending); e != nil {
		return e
	}
	v.records[r.ID] = r
	return nil
}
func clone(r record) record {
	b, _ := json.Marshal(r)
	var c record
	_ = json.Unmarshal(b, &c)
	return c
}
func (v *Server) notify(sid, kind string, p any, persistent bool) {
	if v.publish != nil {
		_ = v.publish("session:"+sid, "session."+sid+"."+kind, "server", p, persistent)
	}
}
func (v *Server) snapshot(r record, full bool) M {
	msgs := r.Messages
	if msgs == nil {
		msgs = []M{}
	}
	asks := []M{}
	if a := v.runs[r.ID]; a != nil {
		for _, q := range a.ask {
			asks = append(asks, M{"id": q.id, "question": q.text, "options": q.opts, "created_at": q.created})
		}
	}
	var ro any = false
	if r.Preset == "review" || r.Preset == "research" {
		ro = "preset"
	} else if r.SessionRO {
		ro = "session"
	} else if r.TurnRO {
		ro = "turn"
	}
	var active any
	if r.Active != "" {
		active = r.Active
	}
	var problem any
	if r.Error != "" {
		problem = r.Error
	}
	var preview, speaker, ts string
	if len(msgs) > 0 {
		m := msgs[len(msgs)-1]
		preview = s(m["content"])
		if p := []rune(preview); len(p) > 140 {
			preview = string(p[:140])
		}
		speaker = s(m["speaker"])
		ts = s(m["ts"])
	}
	w := M{"id": r.ID, "session_id": r.ID, "title": r.Title, "project_id": r.Project, "preset": r.Preset, "preset_label": r.Preset, "plan_mode": r.Plan, "goal_mode": r.Goal, "plan_pending": r.Plan && r.Approved == nil && r.Pending != nil && r.State == "ready", "read_only": ro, "allow_task_file_write": r.TaskWrite && (r.Active == "" || r.TurnWrite), "state": r.State, "model": r.Model, "busy": r.Active != "", "active": active, "error": problem, "pending_review": r.Pending, "accepted_review": r.Accepted, "pending_asks": asks, "created_at": r.Created, "updated_at": r.Updated, "last_message_at": ts, "last_preview": preview, "last_speaker": speaker, "message_count": len(msgs), "file_count": len(r.Files) + len(r.Inputs) + len(r.ImageRefs), "subrun_count": 0}
	if v.desktop != nil {
		w["usage"] = v.db.DesktopUsage(r.ID)
		if r.Imported {
			w["source"] = "offline_import"
			w["imported"] = true
		}
	}
	if full {
		if r.Board != nil {
			w["swarm"] = v.boardSnapshot(r.Board)
		}
		w["messages"] = msgs
		w["files"] = filesOf(r)
		w["subruns"] = []any{}
		if v.desktop != nil && v.children != nil {
			rows, err := v.children.manager.SessionRecords(v.ctx, r.Project, r.ID)
			if err == nil {
				w["subruns"] = rows
				w["subrun_count"] = len(rows)
			}
		}
		w["turn_changes"] = []any{}
		w["settings"] = M{"plan_mode": r.Plan, "goal_mode": r.Goal, "workbench": M{"approved_plan": r.Approved, "pending_review": r.Pending, "accepted_review": r.Accepted}}
	}
	return w
}
func filesOf(r record) []M {
	out := []M{}
	for _, im := range r.ImageRefs {
		m := im.public()
		m["tags"] = []string{"input", "image"}
		out = append(out, m)
	}
	for _, f := range r.Inputs {
		out = append(out, f.meta())
	}
	for _, f := range r.Files {
		out = append(out, M{"file_id": f.ID, "path": f.Name, "name": f.Name, "updated_at": f.Updated, "tags": []string{}, "description": ""})
	}
	return out
}

type problem struct {
	code int
	msg  string
}

func (p *problem) Error() string { return p.msg }
func bad(n int, t string) error  { return &problem{n, t} }
func code(e error) int {
	var p *problem
	if errors.As(e, &p) {
		return p.code
	}
	return 500
}
func reply(w http.ResponseWriter, n int, x any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(n)
	_ = json.NewEncoder(w).Encode(x)
}
func fail(w http.ResponseWriter, e error) {
	var vc *visionConflict
	if errors.As(e, &vc) {
		reply(w, 409, M{"error": vc.Error(), "code": "VISION_MODEL_REQUIRED", "model": vc.model, "vision_models": vc.choices})
		return
	}
	msg := e.Error()
	if code(e) >= 500 {
		msg = "本地试用服务不可用；未切换后端。"
	}
	reply(w, code(e), M{"error": msg})
}
func checkedKeys(body M, allowed ...string) error {
	ok := map[string]bool{}
	for _, k := range allowed {
		ok[k] = true
	}
	for k := range body {
		if !ok[k] {
			return bad(422, fmt.Sprintf("当前试用不支持 %s", k))
		}
	}
	return nil
}
