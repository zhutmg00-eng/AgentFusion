// Package app wires the W1 layers (host / client / state / views) into the
// native desktop shell described in docs/MYGO_DESKTOP.md §2–§4.
//
// Dependency direction (DEV_CONVENTIONS §2.2): views → 用例与状态 → 协议类型，
// 外部实现从入口注入。The controller in this file imports neither MyGo nor the
// ui package: it takes a Post callback (main thread), a Launcher, an API factory
// and a theme callback, so it can be tested without a window at all.
package app

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"agentfusion/native/internal/client"
	"agentfusion/native/internal/state"
	"agentfusion/native/internal/views"
)

// Phase is which root screen the shell shows (MYGO_SCREENS §2「启动和故障」).
type Phase int

// The three root phases: starting → workbench, or starting → error.
const (
	// PhaseStarting shows the startup page (data root + 「正在启动服务…」).
	PhaseStarting Phase = iota
	// PhaseError shows the failure page; it needs no HTTP at all.
	PhaseError
	// PhaseWorkbench shows views.Workbench with the live model.
	PhaseWorkbench
)

// Failure is what the error page shows: the message, the bounded stderr tail
// and the data root the service was started against.
type Failure struct {
	Title    string
	Detail   string
	Stderr   string
	DataRoot string
}

// Service is the running Node child as the controller sees it. It is the
// subset of host.Instance the shell needs, expressed as plain callbacks so a
// test can fake it without a process.
type Service struct {
	BaseURL  string
	Token    string
	PID      int
	Done     <-chan struct{}
	Stderr   func() string
	Shutdown func() error
	Kill     func() error
}

// Launcher starts the service (host.Launch in the real app).
type Launcher func(ctx context.Context) (*Service, error)

// API is the loopback client surface the controller uses. *client.Client
// satisfies it; tests point it at an httptest fake service.
type API interface {
	Health(ctx context.Context) (*client.Health, error)
	Presets(ctx context.Context) (*client.PresetsResponse, error)
	Projects(ctx context.Context) (*client.ProjectList, error)
	Sessions(ctx context.Context, projectID string) (*client.SessionList, error)
	Session(ctx context.Context, id string) (*client.Session, error)
	Approvals(ctx context.Context) (*client.Approvals, error)
	ApprovalsAudit(ctx context.Context) ([]client.ApprovalAuditEntry, error)
	ApprovalMode(ctx context.Context) (*client.ApprovalModeResult, error)
	SetApprovalMode(ctx context.Context, mode string) (*client.ApprovalModeResult, error)
	Settings(ctx context.Context) (*client.Settings, error)
	UpdateSettings(ctx context.Context, req client.UpdateSettingsRequest) (*client.Settings, error)
	Models(ctx context.Context) (*client.ModelsResponse, error)
	RefreshModels(ctx context.Context) (*client.ModelsResponse, error)
	VerifyModel(ctx context.Context, model string) (*client.VerifyModelResult, error)
	UpdateStatus(ctx context.Context, refresh bool) (*client.UpdateStatus, error)
	SessionContext(ctx context.Context, sessionID string) (*client.SessionContextReport, error)
	CreateSession(ctx context.Context, req client.CreateSessionRequest) (*client.Session, error)
	DeleteSession(ctx context.Context, sessionID string) error
	RenameSession(ctx context.Context, sessionID, title string) (*client.Session, error)
	SendMessage(ctx context.Context, sessionID, content, thinkingLevel string) (*client.SendMessageResult, error)
	Abort(ctx context.Context, sessionID, turnID string) (*client.AbortResult, error)
	Accept(ctx context.Context, sessionID string) (*client.Session, error)
	DecideApproval(ctx context.Context, id, decision, scope, by string) (*client.ApprovalDecisionResult, error)
	Events(ctx context.Context, lastEventID string) (*client.EventStream, error)
}

// Options configures a Controller. Everything external is injected here.
type Options struct {
	// DataRoot is the resolved data root, shown on both the startup and the
	// error page.
	DataRoot string
	// Launch starts the service. nil means the controller cannot start one.
	Launch Launcher
	// NewAPI builds the client for one service instance (client.New).
	NewAPI func(baseURL, token string) (API, error)
	// Post runs fn on the main thread (ui.Context.Post in the real app).
	Post func(func())
	// ToggleTheme switches light/dark (implemented in cmd on the ui.Context).
	ToggleTheme func()
	// OnEffortChange is called after the user picks another thinking effort
	// (cmd persists it through internal/prefs).
	OnEffortChange func(views.Effort)
	// InitialEffort seeds the thinking-effort control from saved preferences.
	// nil keeps the views default (medium). It is passed into the model
	// constructor rather than written with SetEffort, because Prepare runs
	// inside the root view body and MyGo only allows signal writes there in
	// event handlers or Watch apply.
	InitialEffort *views.Effort
	// Notify shows a placeholder message (mygo.Dialog.Message in cmd).
	Notify func(title, message string)
	// PickFiles opens an OS file picker to select input materials for a new task
	// (wired to mygo.Dialog.Open in cmd).
	PickFiles func() ([]string, error)

	// HealthInterval is how often the controller probes /api/health.
	HealthInterval time.Duration
	// OfflineAfter is how long the service may stay unreachable before the
	// connection state turns ConnOffline (ConnDegraded before that).
	OfflineAfter time.Duration
	// RefreshDebounce is the debounce window for the authoritative refresh
	// that follows a persistent event.
	RefreshDebounce time.Duration
	// RequestTimeout bounds one non-streaming request.
	RequestTimeout time.Duration
}

func (o Options) withDefaults() Options {
	if o.NewAPI == nil {
		o.NewAPI = func(baseURL, token string) (API, error) { return client.New(baseURL, token) }
	}
	if o.Notify == nil {
		o.Notify = func(string, string) {}
	}
	if o.HealthInterval <= 0 {
		o.HealthInterval = 20 * time.Second
	}
	if o.OfflineAfter <= 0 {
		o.OfflineAfter = 45 * time.Second
	}
	if o.RefreshDebounce <= 0 {
		o.RefreshDebounce = 120 * time.Millisecond
	}
	if o.RequestTimeout <= 0 {
		o.RequestTimeout = 20 * time.Second
	}
	return o
}

// Controller owns the shell state: it starts the service, merges the SSE
// stream into state.Snapshot and projects it into views.Model.
type Controller struct {
	opts  Options
	model *views.Model
	act   views.Actions

	mu        sync.Mutex
	post      func(func())
	observer  func()
	phase     Phase
	failure   Failure
	conn      views.ConnectionState
	modelOK   bool
	api       API
	svc       *Service
	dead      bool
	runCtx    context.Context
	runCancel context.CancelFunc
	connStop  context.CancelFunc
	selected  string

	snap          state.Snapshot
	dedupe        *state.Dedupe
	gen           state.Generation
	sessions      map[string]*client.Session
	contexts      map[string]*client.SessionContextReport
	approvalsRaw  map[string]client.Approval
	projects      []client.Project
	presets       []client.Preset
	defaultPreset string

	refreshMu  sync.Mutex
	dirty      bool
	refreshing bool
	timer      *time.Timer

	approvalMu    sync.Mutex
	approvalState map[string]string

	newTaskMu           sync.Mutex
	pendingNewTaskSig   string
	pendingNewTaskReqID string

	submitting atomic.Bool
	retry      chan struct{}

	// Main-thread only (touched inside Post callbacks).
	streamID  string
	pushed    string
	detailSig string
}

// New creates a controller with an empty model in the starting phase.
func New(opts Options) *Controller {
	model := views.NewModel()
	if opts.InitialEffort != nil {
		model = views.NewModelWithEffort(*opts.InitialEffort)
	}
	c := &Controller{
		opts:          opts.withDefaults(),
		model:         model,
		phase:         PhaseStarting,
		conn:          views.ConnStarting,
		sessions:      map[string]*client.Session{},
		contexts:      map[string]*client.SessionContextReport{},
		approvalsRaw:  map[string]client.Approval{},
		approvalState: map[string]string{},
		dedupe:        state.NewDedupe(0),
		retry:         make(chan struct{}, 1),
	}
	c.failure.DataRoot = opts.DataRoot
	c.act = c.buildActions()
	return c
}

// Model returns the view model the workbench renders.
func (c *Controller) Model() *views.Model { return c.model }

// Actions returns the callbacks handed to views.Workbench.
func (c *Controller) Actions() views.Actions { return c.act }

// SetPost installs the main-thread scheduler. It must be called before Start.
func (c *Controller) SetPost(post func(func())) {
	c.mu.Lock()
	c.post = post
	c.mu.Unlock()
}

// Observe installs the change callback that runs on the main thread whenever
// the phase or the failure description changed.
func (c *Controller) Observe(fn func()) {
	c.mu.Lock()
	c.observer = fn
	c.mu.Unlock()
}

// Phase reports the current root phase.
func (c *Controller) Phase() Phase {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.phase
}

// Failure reports the error page content.
func (c *Controller) Failure() Failure {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.failure
}

// Conn reports the connection state.
func (c *Controller) Conn() views.ConnectionState {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.conn
}

// postToMain runs fn on the main thread. Without an installed Post (tests that
// do not care) it runs inline.
func (c *Controller) postToMain(fn func()) {
	c.mu.Lock()
	post := c.post
	c.mu.Unlock()
	if post == nil {
		fn()
		return
	}
	post(fn)
}

// Start launches the service and begins merging events. It returns at once;
// the work happens on background goroutines.
func (c *Controller) Start() {
	c.mu.Lock()
	if c.runCtx != nil {
		c.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	c.runCtx, c.runCancel = ctx, cancel
	c.mu.Unlock()
	go c.run(ctx)
}

// Retry re-runs the startup from the error page (a fresh launch, a fresh
// token, and a fresh instance id).
func (c *Controller) Retry() {
	c.mu.Lock()
	started := c.runCtx != nil
	c.mu.Unlock()
	if !started {
		c.Start()
		return
	}
	c.setPhase(PhaseStarting, Failure{DataRoot: c.opts.DataRoot})
	c.signalRetry()
}

// Close cancels every pump and stops the service once. It is idempotent.
func (c *Controller) Close() {
	c.mu.Lock()
	cancel := c.runCancel
	c.runCtx, c.runCancel = nil, nil
	connStop := c.connStop
	c.connStop = nil
	svc := c.svc
	c.svc, c.api = nil, nil
	c.dead = true
	c.conn = views.ConnOffline
	c.mu.Unlock()

	if connStop != nil {
		connStop()
	}
	if cancel != nil {
		cancel()
	}
	c.refreshMu.Lock()
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
	c.refreshMu.Unlock()
	if svc != nil {
		c.stopService(svc)
	}
}

// stopService asks the service to stop and forces it down when it refuses.
func (c *Controller) stopService(svc *Service) {
	if svc == nil {
		return
	}
	if svc.Shutdown != nil {
		if err := svc.Shutdown(); err == nil {
			return
		}
	}
	if svc.Kill != nil {
		_ = svc.Kill()
	}
}

func (c *Controller) signalRetry() {
	select {
	case c.retry <- struct{}{}:
	default:
	}
}

// ---------- run loop ----------

func (c *Controller) run(ctx context.Context) {
	for {
		if ctx.Err() != nil {
			return
		}
		svc, api, err := c.connect(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			c.setFailure(err)
			select {
			case <-ctx.Done():
				return
			case <-c.retry:
				continue
			}
		}

		connCtx, connStop := context.WithCancel(ctx)
		c.mu.Lock()
		c.svc, c.api = svc, api
		c.dead = false
		c.connStop = connStop
		c.conn = views.ConnOnline
		c.mu.Unlock()
		c.setPhase(PhaseWorkbench, Failure{DataRoot: c.opts.DataRoot})
		c.publish()

		go c.pumpEvents(connCtx, api)
		go c.probeLoop(connCtx, api)

		select {
		case <-ctx.Done():
			connStop()
			return
		case <-svc.Done:
			// The child exited: keep the draft and the history, forbid writes.
			connStop()
			c.mu.Lock()
			c.dead = true
			c.conn = views.ConnOffline
			c.api = nil
			c.mu.Unlock()
			c.publish()
			select {
			case <-ctx.Done():
				return
			case <-c.retry:
				c.setPhase(PhaseStarting, Failure{DataRoot: c.opts.DataRoot})
				c.mu.Lock()
				old := c.svc
				c.svc = nil
				c.mu.Unlock()
				c.stopService(old)
				continue
			}
		case <-c.retry:
			// A manual reconnect: drop this instance and start over.
			connStop()
			c.mu.Lock()
			old := c.svc
			c.svc, c.api = nil, nil
			c.mu.Unlock()
			c.stopService(old)
			continue
		}
	}
}

// connect launches the service, checks health and loads the first snapshot.
// A 200 from /api/health is not model readiness: see modelReady.
func (c *Controller) connect(ctx context.Context) (*Service, API, error) {
	if c.opts.Launch == nil {
		return nil, nil, errors.New("没有可用的服务启动器")
	}
	svc, err := c.opts.Launch(ctx)
	if err != nil {
		return nil, nil, err
	}
	if svc == nil {
		return nil, nil, errors.New("服务启动器没有返回实例")
	}
	api, err := c.opts.NewAPI(svc.BaseURL, svc.Token)
	if err != nil {
		c.stopService(svc)
		return nil, nil, err
	}
	h, err := api.Health(ctx)
	if err != nil {
		c.stopService(svc)
		return nil, nil, err
	}
	c.mu.Lock()
	c.modelOK = modelReady(h)
	c.snap = state.Snapshot{}
	c.dedupe = state.NewDedupe(0)
	c.gen = state.Generation{}
	c.sessions = map[string]*client.Session{}
	c.contexts = map[string]*client.SessionContextReport{}
	c.approvalsRaw = map[string]client.Approval{}
	c.approvalState = map[string]string{}
	c.api = api
	c.mu.Unlock()

	// The first load is best effort: a broken list keeps the workbench usable
	// (readable history is not guaranteed) and the refresh loop repairs it.
	c.reloadAll(ctx)
	return svc, api, nil
}

// modelReady decides whether a task can be started. The service returns 200 as
// soon as the HTTP layer is up, so the gateway block is what decides:
// gateway.ok, a non-empty model catalog and a selected model
// (MYGO_DESKTOP §4「不把健康检查的 HTTP 200 当作模型就绪」).
func modelReady(h *client.Health) bool {
	if h == nil {
		return false
	}
	if !h.Gateway.OK || h.Gateway.Models <= 0 {
		return false
	}
	return strings.TrimSpace(h.Model) != ""
}

func (c *Controller) setPhase(p Phase, f Failure) {
	c.mu.Lock()
	changed := c.phase != p || c.failure != f
	c.phase = p
	c.failure = f
	obs := c.observer
	c.mu.Unlock()
	if changed && obs != nil {
		c.postToMain(obs)
	}
}

func (c *Controller) setFailure(err error) {
	f := Failure{Title: "服务启动失败", Detail: err.Error(), DataRoot: c.opts.DataRoot}
	// A launch failure carries the bounded stderr tail for the error page.
	var carrier interface{ StderrTail() string }
	if errors.As(err, &carrier) {
		if tail := carrier.StderrTail(); tail != "" {
			f.Stderr = tail
			f.Detail = strings.TrimSpace(strings.SplitN(f.Detail, " | stderr:", 2)[0])
		}
	}
	c.mu.Lock()
	c.phase = PhaseError
	c.failure = f
	c.conn = views.ConnOffline
	obs := c.observer
	c.mu.Unlock()
	if obs != nil {
		c.postToMain(obs)
	}
	c.publish()
}

// ---------- event pump ----------

func (c *Controller) pumpEvents(ctx context.Context, api API) {
	for {
		if ctx.Err() != nil {
			return
		}
		stream, err := api.Events(ctx, "")
		if err != nil {
			if !c.degradeThenWait(ctx, err) {
				return
			}
			continue
		}
		err = c.consumeEvents(ctx, stream)
		_ = stream.Close()
		if ctx.Err() != nil {
			return
		}
		if !c.degradeThenWait(ctx, err) {
			return
		}
	}
}

// degradeThenWait marks the connection as degraded and waits before retrying.
// It reports whether the pump should keep running.
func (c *Controller) degradeThenWait(ctx context.Context, _ error) bool {
	c.mu.Lock()
	if c.conn == views.ConnOnline {
		c.conn = views.ConnDegraded
	}
	c.mu.Unlock()
	c.publish()
	timer := time.NewTimer(300 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (c *Controller) consumeEvents(ctx context.Context, stream *client.EventStream) error {
	for {
		ev, err := stream.Next()
		if err != nil {
			return err
		}
		c.handleEvent(ev)
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
}

// handleEvent merges one SSE frame. The JSON body is
// {topic, sender, payload} (src/api/server.js writeEvent); a frame that does
// not parse is dropped instead of crashing the shell.
func (c *Controller) handleEvent(ev client.Event) {
	if ev.OnlyID || ev.Data == "" {
		return
	}
	var body struct {
		Topic   string          `json:"topic"`
		Sender  string          `json:"sender"`
		Payload json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal([]byte(ev.Data), &body); err != nil || body.Topic == "" {
		return
	}
	se := state.Event{Topic: body.Topic, Sender: body.Sender, Payload: body.Payload}
	durable := ev.Persistent && ev.ID != ""
	if durable {
		se.ID = ev.ID
	}

	c.mu.Lock()
	c.snap = c.snap.Apply(se, c.dedupe)
	recovered := c.conn != views.ConnOnline
	if recovered {
		// A frame is proof of life: the stream is back.
		c.conn = views.ConnOnline
	}
	c.mu.Unlock()

	c.publish()
	if durable {
		// 持久事件：防抖拉一次权威快照（sessions / 当前会话 / approvals）。
		c.markDirty()
	}
	if recovered {
		c.markDirty()
	}
}

// probeLoop is the health probe that decides ConnDegraded / ConnOffline and
// reloads everything once the service answers again.
func (c *Controller) probeLoop(ctx context.Context, api API) {
	ticker := time.NewTicker(c.opts.HealthInterval)
	defer ticker.Stop()
	var failingSince time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			hctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			h, err := api.Health(hctx)
			cancel()
			if err == nil && h != nil {
				c.mu.Lock()
				wasDown := c.conn != views.ConnOnline
				c.conn = views.ConnOnline
				c.modelOK = modelReady(h)
				c.mu.Unlock()
				failingSince = time.Time{}
				if wasDown {
					c.markDirty()
				}
				c.publish()
				continue
			}
			if failingSince.IsZero() {
				failingSince = time.Now()
			}
			c.mu.Lock()
			switch {
			case time.Since(failingSince) >= c.opts.OfflineAfter:
				c.conn = views.ConnOffline
			case c.conn == views.ConnOnline:
				c.conn = views.ConnDegraded
			}
			c.mu.Unlock()
			c.publish()
		}
	}
}

// ---------- authoritative refresh ----------

// markDirty schedules a debounced authoritative refresh. Calls that arrive
// while a refresh is in flight are merged into one more round.
func (c *Controller) markDirty() {
	c.refreshMu.Lock()
	c.dirty = true
	if c.timer != nil {
		c.timer.Stop()
	}
	c.timer = time.AfterFunc(c.opts.RefreshDebounce, c.refreshTick)
	c.refreshMu.Unlock()
}

func (c *Controller) refreshTick() {
	c.refreshMu.Lock()
	if c.refreshing || !c.dirty {
		c.refreshMu.Unlock()
		return
	}
	c.dirty = false
	c.refreshing = true
	c.refreshMu.Unlock()

	go func() {
		ctx, cancel := c.reqCtx()
		defer cancel()
		c.reloadAll(ctx)
		c.refreshMu.Lock()
		again := c.dirty
		c.refreshing = false
		c.refreshMu.Unlock()
		if again {
			c.markDirty()
		}
	}()
}

func (c *Controller) reqCtx() (context.Context, context.CancelFunc) {
	c.mu.Lock()
	base := c.runCtx
	c.mu.Unlock()
	if base == nil {
		base = context.Background()
	}
	return context.WithTimeout(base, c.opts.RequestTimeout)
}

// reloadAll refetches the session list, the current session snapshot, the
// approvals and the projects, then publishes the merged view state.
func (c *Controller) reloadAll(ctx context.Context) {
	c.mu.Lock()
	api := c.api
	sel := c.selected
	c.mu.Unlock()
	if api == nil {
		return
	}
	if list, err := api.Sessions(ctx, ""); err == nil && list != nil {
		summaries := make([]state.SessionSummary, 0, len(list.Sessions))
		for i := range list.Sessions {
			s := &list.Sessions[i]
			sid := sessionIDOf(s)
			if sid == "" {
				continue
			}
			summary := sessionToStateSnapshot(s).Summary
			summaries = append(summaries, summary)
			if _, ok := c.sessions[sid]; !ok {
				c.mu.Lock()
				c.sessions[sid] = s
				c.mu.Unlock()
			}
		}
		active := ""
		if list.ActiveProjectID != nil {
			active = *list.ActiveProjectID
		}
		c.mu.Lock()
		c.snap = c.snap.ApplySessions(summaries, active)
		c.mu.Unlock()
	}
	if pl, err := api.Projects(ctx); err == nil && pl != nil {
		c.mu.Lock()
		c.projects = pl.Projects
		c.mu.Unlock()
	}
	if pr, err := api.Presets(ctx); err == nil && pr != nil && len(pr.Presets) > 0 {
		c.mu.Lock()
		c.presets = pr.Presets
		c.defaultPreset = pr.DefaultPreset
		c.mu.Unlock()
		opts := viewPresets(pr.Presets, pr.DefaultPreset)
		defKey := pr.DefaultPreset
		c.postToMain(func() { c.model.SetPresets(opts, defKey) })
	}
	if ap, err := api.Approvals(ctx); err == nil && ap != nil {
		c.mu.Lock()
		pending := make([]state.Approval, 0, len(ap.Approvals))
		raw := make(map[string]client.Approval, len(ap.Approvals))
		for _, a := range ap.Approvals {
			if a.ID == "" {
				continue
			}
			raw[a.ID] = a
			pending = append(pending, state.Approval{
				ID: a.ID, Tool: a.Tool, SessionID: a.SessionID, Status: a.Status, Reason: a.Reason,
			})
		}
		c.snap = c.snap.ApplyApprovals(pending)
		c.approvalsRaw = raw
		c.mu.Unlock()
		c.forgetResolvedApprovals()
	}
	if sel != "" {
		c.loadSession(ctx, api, sel)
	}
	c.publish()
}

func (c *Controller) forgetResolvedApprovals() {
	c.mu.Lock()
	pending := map[string]bool{}
	for _, a := range c.snap.PendingApprovals {
		pending[a.ID] = true
	}
	c.mu.Unlock()
	c.approvalMu.Lock()
	for id := range c.approvalState {
		if !pending[id] {
			delete(c.approvalState, id)
		}
	}
	c.approvalMu.Unlock()
}

// loadSession fetches GET /api/sessions/:id and installs it when the response
// is still current: the generation and the event mark captured before the
// request guard against a stale response overwriting newer state.
func (c *Controller) loadSession(ctx context.Context, api API, id string) {
	if id == "" {
		return
	}
	c.mu.Lock()
	tok := c.snap.LoadToken(&c.gen)
	c.mu.Unlock()

	sess, err := api.Session(ctx, id)
	if err != nil || sess == nil {
		return
	}
	report, _ := api.SessionContext(ctx, id)

	c.mu.Lock()
	next, ok := c.snap.ApplyCurrentSnapshot(sessionToStateSnapshot(sess), tok, &c.gen)
	if ok {
		c.snap = next
	}
	c.sessions[id] = sess
	if report != nil {
		c.contexts[id] = report
	}
	c.mu.Unlock()
	if !ok {
		// 期间有新事件或换了会话：再拉一次，不用过期响应覆盖新值。
		c.markDirty()
	}
}

// ---------- projection ----------

// viewState is the plain-data projection pushed to views.Model on the main
// thread.
type viewState struct {
	conn       views.ConnectionState
	modelReady bool
	projects   []views.Project
	sessions   []views.SessionSummary
	detail     *views.SessionDetail
	streamID   string
	streamText string
}

// publish projects the current state and applies it on the main thread.
func (c *Controller) publish() {
	c.mu.Lock()
	ws := c.viewStateLocked()
	c.mu.Unlock()
	c.postToMain(func() { c.applyView(ws) })
}

func (c *Controller) viewStateLocked() viewState {
	ws := viewState{
		conn:       c.conn,
		modelReady: c.modelOK,
		projects:   viewProjects(c.projects),
		sessions:   c.viewSessionsLocked(),
	}
	if c.selected != "" {
		ws.detail, ws.streamID, ws.streamText = c.viewDetailLocked(c.selected)
	}
	return ws
}

func (c *Controller) viewSessionsLocked() []views.SessionSummary {
	names := projectNameIndex(c.projects)
	counts := map[string]int{}
	for _, a := range c.snap.PendingApprovals {
		counts[a.SessionID]++
	}
	now := time.Now()
	out := make([]views.SessionSummary, 0, len(c.snap.Sessions))
	for _, s := range c.snap.Sessions {
		row := views.SessionSummary{
			ID:        s.SessionID,
			Title:     s.Title,
			State:     taskState(s.State),
			Approvals: counts[s.SessionID],
			UpdatedAt: timeLabel(s.UpdatedAt, now),
		}
		if s.ProjectID != nil {
			row.ProjectID = *s.ProjectID
			row.ProjectName = names[*s.ProjectID]
		}
		if fetched := c.sessions[s.SessionID]; fetched != nil {
			row.Mode = fetched.PresetLabel
			if fetched.Model != nil {
				row.Model = *fetched.Model
			}
		}
		out = append(out, row)
	}
	return out
}

// viewDetailLocked builds the snapshot of one session.
func (c *Controller) viewDetailLocked(id string) (*views.SessionDetail, string, string) {
	names := projectNameIndex(c.projects)
	fetched := c.sessions[id]
	detail := &views.SessionDetail{ID: id}

	var stateText string
	for _, s := range c.snap.Sessions {
		if s.SessionID == id {
			detail.Title = s.Title
			stateText = s.State
			if s.ProjectID != nil {
				detail.ProjectName = names[*s.ProjectID]
			}
			break
		}
	}
	if fetched != nil {
		if detail.Title == "" {
			detail.Title = fetched.Title
		}
		if stateText == "" {
			stateText = fetched.State
		}
		detail.Mode = fetched.PresetLabel
		if fetched.Model != nil {
			detail.Model = *fetched.Model
		}
		if detail.ProjectName == "" && fetched.ProjectID != nil {
			detail.ProjectName = names[*fetched.ProjectID]
		}
		detail.Inputs, detail.Deliverables = fileItems(fetched.Files)
		detail.UpdatedAt = timeLabel(fetched.UpdatedAt, time.Now())
	}
	detail.State = taskState(stateText)

	// 待审批：以 state 的待办集合为准，用最近一次 /api/approvals 补全文。
	// （调用方持有 c.mu，这里只读。）
	for _, a := range c.snap.PendingApprovals {
		if a.SessionID != "" && a.SessionID != id {
			continue
		}
		var raw *client.Approval
		if got, ok := c.approvalsRaw[a.ID]; ok {
			raw = &got
		}
		detail.Approvals = append(detail.Approvals, viewApproval(a, raw))
	}
	if rep, ok := c.contexts[id]; ok {
		detail.Usage = contextUsage(rep)
	}

	// 消息块：只有当前会话的 state 消息属于这个会话。
	if c.snap.CurrentSessionID == id {
		for _, m := range c.snap.Messages {
			detail.Blocks = append(detail.Blocks, messageBlocks(m)...)
		}
	}
	// 流式正文：取主代理（run_id 为空）的 live 回合，没有就取最后一个有正文的。
	live := c.snap.LiveFor(id)
	streamIdx := -1
	for i := len(live) - 1; i >= 0; i-- {
		if live[i].Key.RunID == "" && (live[i].Text != "" || len(live[i].Sealed) > 0 || len(live[i].Timeline) > 0 || live[i].Thinking != "") {
			streamIdx = i
			break
		}
	}
	if streamIdx < 0 {
		for i := len(live) - 1; i >= 0; i-- {
			if live[i].Text != "" {
				streamIdx = i
				break
			}
		}
	}
	streamID, streamText := "", ""
	for i, turn := range live {
		blocks, id := liveBlocks(turn, i == streamIdx)
		detail.Blocks = append(detail.Blocks, blocks...)
		if i == streamIdx {
			streamID, streamText = id, turn.Text
		}
	}
	return detail, streamID, streamText
}

// applyView writes the projection into views.Model. It runs on the main
// thread only, and is the only place that touches the model's signals.
func (c *Controller) applyView(ws viewState) {
	m := c.model
	m.SetConn(ws.conn)
	m.SetModelReady(ws.modelReady)
	m.SetProjects(ws.projects)
	m.SetSessions(ws.sessions)

	// 1) 流式目标变了（或回合结束了）：先给上一段封口，它的正文写回块里。
	if ws.streamID != c.streamID {
		if c.streamID != "" {
			m.SealChunk(c.streamID)
		}
		c.streamID, c.pushed = ws.streamID, ""
	}
	// 2) 结构变了才整体换快照；纯文本增量不动块列表。
	if sig := detailSignature(ws.detail); sig != c.detailSig {
		c.detailSig = sig
		if ws.detail != nil {
			m.SetDetail(ws.detail)
		}
	}
	// 3) 增量：只把还没推过的部分追加到流式正文块。
	if ws.streamID == "" {
		return
	}
	if !strings.HasPrefix(ws.streamText, c.pushed) {
		// state 回退（极少见）：这一帧不推，等权威快照校准。
		c.pushed = ""
		return
	}
	if delta := ws.streamText[len(c.pushed):]; delta != "" {
		if m.AppendChunk(ws.streamID, delta) {
			c.pushed = ws.streamText
		}
	}
}

// ---------- actions ----------

func (c *Controller) buildActions() views.Actions {
	return views.Actions{
		OnSubmit:              c.actionSubmit,
		OnCreateTask:          c.actionCreateTask,
		OnPickAttachments:     c.actionPickAttachments,
		OnStop:                c.actionStop,
		OnAccept:              c.actionAccept,
		OnDeleteSession:       c.actionDeleteSession,
		OnRenameSession:       c.actionRenameSession,
		OnApproval:            c.actionApproval,
		OnNewTask:             c.actionNewTask,
		OnSelectSession:       c.actionSelectSession,
		OnRefresh:             c.actionRefresh,
		OnOpenSettings:        c.actionOpenSettings,
		OnOpenSettingsSection: c.actionOpenSettingsSection,
		OnSaveConnection:      c.actionSaveConnection,
		OnSelectModel:         c.actionSelectModel,
		OnRefreshModels:       c.actionRefreshModels,
		OnVerifyModel:         c.actionVerifyModel,
		OnSetApprovalMode:     c.actionSetApprovalMode,
		OnCheckUpdate:         c.actionCheckUpdate,
		OnToggleTheme:         c.actionToggleTheme,
		OnChangeEffort:        c.actionChangeEffort,
		OnOpenFile:            c.actionOpenFile,
	}
}

// actionChangeEffort 在用户切换本轮思考强度后通知入口（偏好落盘）。
func (c *Controller) actionChangeEffort(e views.Effort) {
	if c.opts.OnEffortChange != nil {
		c.opts.OnEffortChange(e)
	}
}

// actionCreateTask submits the New Task form (preset, project, title, effort,
// input attachments) with an immutable 32-char lowercase hex request_id that is
// reused if the user retries the exact same payload after a failure.
func (c *Controller) actionCreateTask(req views.NewTaskSubmit) {
	req.Prompt = strings.TrimSpace(req.Prompt)
	if req.Prompt == "" {
		return
	}
	if !c.submitting.CompareAndSwap(false, true) {
		return
	}
	c.mu.Lock()
	api, offline := c.api, c.conn.Offline()
	c.mu.Unlock()
	if api == nil || offline {
		c.submitting.Store(false)
		c.postToMain(func() { c.model.NewTaskError.Set("服务未连接，无法创建任务。") })
		return
	}

	reqID := c.requestIDForNewTask(req)
	c.postToMain(func() {
		c.model.NewTaskSubmitting.Set(true)
		c.model.NewTaskError.Set("")
	})

	inputs := make([]client.Input, 0, len(req.Inputs))
	for _, att := range req.Inputs {
		inputs = append(inputs, client.Input{Name: att.Name, Content: att.Content})
	}
	payload := client.CreateSessionRequest{
		Prompt:        req.Prompt,
		Preset:        strings.TrimSpace(req.Preset),
		Title:         strings.TrimSpace(req.Title),
		ProjectID:     &client.ProjectRef{Value: strings.TrimSpace(req.ProjectID)},
		ThinkingLevel: thinkingLevel(req.Effort),
		RequestID:     reqID,
		Inputs:        inputs,
	}

	go func() {
		defer c.submitting.Store(false)
		ctx, cancel := c.reqCtx()
		defer cancel()
		sess, err := api.CreateSession(ctx, payload)
		if err != nil || sess == nil {
			msg := friendlyError(err)
			if msg == "" {
				msg = "创建任务失败，请重试。"
			}
			c.postToMain(func() {
				c.model.NewTaskSubmitting.Set(false)
				c.model.NewTaskError.Set(msg)
			})
			c.markDirty()
			c.publish()
			return
		}
		c.clearPendingNewTaskID()
		id := sessionIDOf(sess)
		c.mu.Lock()
		c.selected = id
		c.sessions[id] = sess
		c.gen.Next()
		c.mu.Unlock()
		c.postToMain(func() {
			c.model.ClearNewTaskForm()
			c.model.SelectSession(id)
			c.publish()
		})
		c.loadSession(ctx, api, id)
		c.markDirty()
		c.publish()
	}()
}

// requestIDForNewTask returns the existing 32-char hex request_id when retrying
// the exact same immutable new-task payload, or generates a fresh one when any
// field changed.
func (c *Controller) requestIDForNewTask(req views.NewTaskSubmit) string {
	sig := newTaskFingerprint(req)
	c.newTaskMu.Lock()
	defer c.newTaskMu.Unlock()
	if c.pendingNewTaskSig == sig && c.pendingNewTaskReqID != "" {
		return c.pendingNewTaskReqID
	}
	id := newRequestID()
	c.pendingNewTaskSig = sig
	c.pendingNewTaskReqID = id
	return id
}

func (c *Controller) clearPendingNewTaskID() {
	c.newTaskMu.Lock()
	c.pendingNewTaskSig = ""
	c.pendingNewTaskReqID = ""
	c.newTaskMu.Unlock()
}

func newTaskFingerprint(req views.NewTaskSubmit) string {
	h := sha256.New()
	write := func(s string) {
		_, _ = fmt.Fprintf(h, "%d:%s|", len(s), s)
	}
	write(req.Prompt)
	write(req.Preset)
	write(req.ProjectID)
	write(req.Title)
	write(thinkingLevel(req.Effort))
	for _, att := range req.Inputs {
		write(att.Name)
		write(att.Content)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// actionPickAttachments opens the OS file picker (injected via Options.PickFiles),
// reads up to MaxAttachmentBytes+1 bytes per file, validates format/size/UTF-8
// and adds them to the new-task form. Any validation failure is shown inline
// instead of silently dropping files.
func (c *Controller) actionPickAttachments() {
	if c.opts.PickFiles == nil {
		return
	}
	go func() {
		paths, err := c.opts.PickFiles()
		if err != nil {
			c.postToMain(func() { c.model.NewTaskError.Set("选择文件失败：" + err.Error()) })
			return
		}
		if len(paths) == 0 {
			return
		}
		type readItem struct {
			name string
			data []byte
			err  error
		}
		items := make([]readItem, 0, len(paths))
		for _, p := range paths {
			data, rerr := readBoundedFile(p, views.MaxAttachmentBytes+1)
			items = append(items, readItem{name: filepath.Base(p), data: data, err: rerr})
		}
		c.postToMain(func() {
			var errs []string
			for _, it := range items {
				if it.err != nil {
					errs = append(errs, fmt.Sprintf("读取 %s 失败：%v", it.name, it.err))
					continue
				}
				if verr := c.model.AddAttachment(it.name, it.data); verr != nil {
					errs = append(errs, verr.Error())
				}
			}
			if len(errs) > 0 {
				c.model.NewTaskError.Set(strings.Join(errs, "；"))
			}
		})
	}()
}

func readBoundedFile(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return io.ReadAll(io.LimitReader(f, limit))
}

// actionSubmit 提交新任务或追问。运行中不重复提交；只有服务端受理成功后
// 才清空草稿（MYGO_SCREENS §1）。
func (c *Controller) actionSubmit(text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	if d := c.model.Current(); d != nil && d.Running() {
		return
	}
	level := thinkingLevel(c.model.Effort.Peek())
	if !c.submitting.CompareAndSwap(false, true) {
		return
	}

	c.mu.Lock()
	api, sel, offline := c.api, c.selected, c.conn.Offline()
	c.mu.Unlock()
	if api == nil || offline {
		c.submitting.Store(false)
		return
	}

	go func() {
		defer c.submitting.Store(false)
		ctx, cancel := c.reqCtx()
		defer cancel()
		if sel == "" {
			sess, err := api.CreateSession(ctx, client.CreateSessionRequest{
				Prompt:        text,
				ThinkingLevel: level,
				RequestID:     newRequestID(),
			})
			if err != nil || sess == nil {
				c.postToMain(func() { c.model.NewTaskError.Set(friendlyError(err)) })
				c.markDirty()
				c.publish()
				return
			}
			id := sessionIDOf(sess)
			c.mu.Lock()
			c.selected = id
			c.sessions[id] = sess
			c.gen.Next()
			c.mu.Unlock()
			c.postToMain(func() {
				c.model.ClearNewTaskForm() // 新任务草稿（当前 selected 仍是空）
				c.model.SelectSession(id)  // 切到刚建好的会话
				c.publish()
			})
			c.loadSession(ctx, api, id)
			c.markDirty()
			c.publish()
			return
		}
		if _, err := api.SendMessage(ctx, sel, text, level); err != nil {
			// 409（运行中）或失败：保留草稿，刷新快照，绝不盲重试。
			msg := friendlyError(err)
			c.postToMain(func() { c.model.SessionError.Set(msg) })
			c.markDirty()
			c.publish()
			return
		}
		c.postToMain(func() {
			c.model.SessionError.Set("")
			c.model.ClearDraft()
		})
		c.markDirty()
		c.publish()
	}()
}

// actionNewTask 清空选中：进入新任务面板（NewTaskKey 草稿继续保留）。
func (c *Controller) actionNewTask() {
	c.postToMain(func() {
		c.model.SelectSession("")
		c.mu.Lock()
		c.selected = ""
		c.gen.Next()
		c.mu.Unlock()
		c.detailSig = ""
		c.publish()
	})
}

// actionDeleteSession deletes a session via DELETE /api/sessions/:id.
// Only removes it from local state after server confirmation; failure keeps
// the session and displays an inline error.
func (c *Controller) actionDeleteSession(id string) {
	if id == "" {
		return
	}
	c.mu.Lock()
	api := c.api
	c.mu.Unlock()
	if api == nil {
		c.postToMain(func() { c.model.SessionError.Set("服务未连接，无法删除会话。") })
		return
	}
	go func() {
		ctx, cancel := c.reqCtx()
		defer cancel()
		if err := api.DeleteSession(ctx, id); err != nil {
			c.postToMain(func() { c.model.SessionError.Set("删除会话失败：" + friendlyError(err)) })
			c.markDirty()
			c.publish()
			return
		}
		c.mu.Lock()
		delete(c.sessions, id)
		delete(c.contexts, id)
		if c.selected == id {
			c.selected = ""
			c.gen.Next()
		}
		// Reflect deletion in local snapshot immediately after server 200.
		c.snap = c.snap.Apply(state.Event{Topic: "session." + id + ".deleted"}, nil)
		c.mu.Unlock()

		c.postToMain(func() {
			c.detailSig = ""
			c.model.ForgetSession(id)
		})
		c.markDirty()
		c.publish()
	}()
}

// actionRenameSession renames a session via PATCH /api/sessions/:id {title}.
func (c *Controller) actionRenameSession(id, title string) {
	title = strings.TrimSpace(title)
	if id == "" || title == "" {
		return
	}
	c.mu.Lock()
	api := c.api
	c.mu.Unlock()
	if api == nil {
		c.postToMain(func() { c.model.SessionError.Set("服务未连接，无法重命名会话。") })
		return
	}
	go func() {
		ctx, cancel := c.reqCtx()
		defer cancel()
		sess, err := api.RenameSession(ctx, id, title)
		if err != nil || sess == nil {
			c.postToMain(func() { c.model.SessionError.Set("重命名失败：" + friendlyError(err)) })
			c.markDirty()
			c.publish()
			return
		}
		c.mu.Lock()
		c.sessions[id] = sess
		if raw, merr := json.Marshal(sessionToStateSnapshot(sess).Summary); merr == nil {
			c.snap = c.snap.Apply(state.Event{Topic: "session." + id + ".updated", Payload: raw}, nil)
		}
		c.mu.Unlock()
		c.postToMain(func() {
			c.model.SessionError.Set("")
			c.model.SessionNotice.Set("已更新任务标题。")
		})
		c.markDirty()
		c.publish()
	}()
}

// actionStop 停止当前回合。回合 ID 来自快照；没有可确认的回合先刷新，
// 不盲发空 ID（DESKTOP_PROTOCOL §4）。
func (c *Controller) actionStop() {
	c.mu.Lock()
	api, sel := c.api, c.selected
	turn := c.snap.ActiveTurns[sel]
	if turn == "" && sel != "" {
		if s := c.sessions[sel]; s != nil && s.ActiveTurnID != nil {
			turn = *s.ActiveTurnID
		}
	}
	c.mu.Unlock()
	if api == nil || sel == "" {
		return
	}
	go func() {
		ctx, cancel := c.reqCtx()
		defer cancel()
		if turn == "" {
			sess, err := api.Session(ctx, sel)
			if err != nil || sess == nil {
				c.markDirty()
				return
			}
			if sess.ActiveTurnID == nil || *sess.ActiveTurnID == "" {
				// 没有在跑的回合：只刷新，不发 abort，并给出明确反馈。
				c.postToMain(func() { c.model.SessionNotice.Set("当前没有运行中的回合，已刷新最新状态。") })
				c.markDirty()
				c.publish()
				return
			}
			turn = *sess.ActiveTurnID
		}
		res, err := api.Abort(ctx, sel, turn)
		if err != nil {
			c.postToMain(func() { c.model.SessionError.Set("停止失败：" + friendlyError(err)) })
		} else if res != nil && !res.Aborted {
			c.postToMain(func() { c.model.SessionNotice.Set("当前回合已结束或未能停止，已刷新状态。") })
		} else {
			c.postToMain(func() { c.model.SessionNotice.Set("已发送停止请求，等待回合收敛…") })
		}
		c.markDirty()
		c.publish()
	}()
}

// actionAccept 验收当前会话；以返回的快照为准。
func (c *Controller) actionAccept() {
	c.mu.Lock()
	api, sel := c.api, c.selected
	c.mu.Unlock()
	if api == nil || sel == "" {
		return
	}
	go func() {
		ctx, cancel := c.reqCtx()
		defer cancel()
		sess, err := api.Accept(ctx, sel)
		if err != nil {
			c.postToMain(func() { c.model.SessionError.Set("验收未通过：" + friendlyError(err)) })
			c.markDirty()
			c.publish()
			return
		}
		if sess != nil {
			c.mu.Lock()
			c.sessions[sel] = sess
			if raw, merr := json.Marshal(sessionToStateSnapshot(sess).Summary); merr == nil {
				c.snap = c.snap.Apply(state.Event{Topic: "session." + sel + ".updated", Payload: raw}, nil)
			}
			c.mu.Unlock()
			c.postToMain(func() {
				c.model.SessionError.Set("")
				c.model.SessionNotice.Set("已按服务端返回状态更新验收结果。")
			})
		}
		c.markDirty()
		c.publish()
	}()
}

// actionApproval 裁决一条审批：请求 ID 去重，失败/409 的裁决绝不重放授权，
// 并同时刷新待办与审批审计（MYGO_NEXT_PROMPT §2.C）。
func (c *Controller) actionApproval(id string, d views.ApprovalDecision) {
	if id == "" {
		return
	}
	decision, scope := approvalWire(d)

	c.approvalMu.Lock()
	if st, seen := c.approvalState[id]; seen && st != "" {
		c.approvalMu.Unlock()
		return
	}
	c.approvalState[id] = "inflight"
	c.approvalMu.Unlock()

	c.mu.Lock()
	api := c.api
	c.mu.Unlock()
	if api == nil {
		c.approvalMu.Lock()
		delete(c.approvalState, id)
		c.approvalMu.Unlock()
		return
	}

	go func() {
		ctx, cancel := c.reqCtx()
		defer cancel()
		res, err := api.DecideApproval(ctx, id, decision, scope, "user")
		ok := err == nil && res != nil && res.OK
		c.approvalMu.Lock()
		if ok {
			c.approvalState[id] = "done"
		} else {
			// 409 或网络不确定：绝不重放授权，刷新待办与审计。
			c.approvalState[id] = "failed"
		}
		c.approvalMu.Unlock()
		if !ok {
			_, _ = api.ApprovalsAudit(ctx)
			c.postToMain(func() {
				c.model.SessionNotice.Set("审批未生效（可能已处理、过期或网络异常），已刷新待办与审计，未重放授权。")
			})
		}
		c.markDirty()
		c.publish()
	}()
}

// actionSelectSession 拉当前会话的最新快照（generation 保护过期响应）。
func (c *Controller) actionSelectSession(id string) {
	c.mu.Lock()
	c.selected = id
	c.gen.Next()
	api := c.api
	c.mu.Unlock()
	if api == nil || id == "" {
		return
	}
	go func() {
		ctx, cancel := c.reqCtx()
		defer cancel()
		c.loadSession(ctx, api, id)
		c.publish()
	}()
}

// actionRefresh 刷新；服务进程已死或启动失败时重新 launch。
func (c *Controller) actionRefresh() {
	c.mu.Lock()
	dead, phase, api := c.dead, c.phase, c.api
	c.mu.Unlock()
	if phase == PhaseError || dead || api == nil {
		c.Retry()
		return
	}
	go func() {
		ctx, cancel := c.reqCtx()
		defer cancel()
		c.reloadAll(ctx)
	}()
}

// actionToggleTheme 交给 cmd 里的 ui.Context 实现。
func (c *Controller) actionToggleTheme() {
	if c.opts.ToggleTheme != nil {
		c.opts.ToggleTheme()
	}
}

// actionOpenFile 是文件预览的占位：不实现预览。
func (c *Controller) actionOpenFile(id string) {
	if id == "" {
		return
	}
	c.opts.Notify("文件预览", "文件预览将在后续阶段接入；本次不打开 "+id+"。")
}

// newRequestID 生成一提交一份的 32 位小写十六进制请求标识。
func newRequestID() string {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		// 失败时退化为进程内计数，仍然满足 32 位小写 hex 的格式要求。
		return fmt.Sprintf("%032x", fallbackID.Add(1))
	}
	return hex.EncodeToString(buf)
}

var fallbackID atomic.Uint64

// DebugString describes the controller without leaking the access token.
func (c *Controller) DebugString() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return "app.Controller{phase:" + strconv.Itoa(int(c.phase)) + " conn:" + c.conn.Label() +
		" sessions:" + strconv.Itoa(len(c.snap.Sessions)) + "}"
}
