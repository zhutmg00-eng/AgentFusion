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
	// Close releases the host side handles (pipes, job object) after a
	// graceful Shutdown. Optional: nil means Kill already releases everything.
	Close func() error
}

// Launcher starts the service (host.Launch in the real app).
type Launcher func(ctx context.Context) (*Service, error)

// API is the loopback client surface the controller uses. *client.Client
// satisfies it; tests point it at an httptest fake service.
type API interface {
	PreviewStream(context.Context, string, string, int) (io.ReadCloser, error)
	Health(ctx context.Context) (*client.Health, error)
	Presets(ctx context.Context) (*client.PresetsResponse, error)
	Projects(ctx context.Context) (*client.ProjectList, error)
	CreateProject(ctx context.Context, rootPath string) (*client.CreateProjectResult, error)
	AnswerAsk(ctx context.Context, sessionID, askID, text string) error
	ApprovePlan(ctx context.Context, sessionID string, binding client.ReviewBinding) (*client.SendMessageResult, error)
	Sessions(ctx context.Context, projectID string) (*client.SessionList, error)
	Session(ctx context.Context, id string) (*client.Session, error)
	FilePreview(ctx context.Context, sessionID, fileID string) (*client.FilePreview, error)
	Approvals(ctx context.Context) (*client.Approvals, error)
	ApprovalsAudit(ctx context.Context) ([]client.ApprovalAuditEntry, error)
	ApprovalMode(ctx context.Context) (*client.ApprovalModeResult, error)
	SetApprovalMode(ctx context.Context, mode string, reviewer ...string) (*client.ApprovalModeResult, error)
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
	SendMessage(ctx context.Context, sessionID, content, markdown, thinkingLevel string) (*client.SendMessageResult, error)
	SendMessageFull(ctx context.Context, sessionID string, opts client.SendMessageOptions) (*client.SendMessageResult, error)
	SearchReferences(ctx context.Context, projectID, sessionID, query string, limit int) (*client.ReferenceSearchResponse, error)
	ResolveReferences(ctx context.Context, projectID, sessionID string, refs []client.ReferenceInput) (*client.ReferenceResolveResponse, error)
	SessionChanges(ctx context.Context, sessionID string, limit int) (*client.SessionChangesResponse, error)
	TurnChangeDiff(ctx context.Context, sessionID, turnID, entryID, relPath string) (*client.TurnChangeDiffResponse, error)
	SessionGoal(ctx context.Context, sessionID string) (*client.SessionGoalResponse, error)
	RevalidateGoalCriterion(ctx context.Context, sessionID, criterionID, reason string) (*client.GoalChecklist, error)
	RestoreSwarm(ctx context.Context, sessionID string) error
	Steer(ctx context.Context, sessionID, turnID, content string) error
	Abort(ctx context.Context, sessionID, turnID string) (*client.AbortResult, error)
	Accept(ctx context.Context, sessionID string) (*client.Session, error)
	DecideApproval(ctx context.Context, id, decision, scope, by string) (*client.ApprovalDecisionResult, error)
	Events(ctx context.Context, lastEventID string) (*client.EventStream, error)

	// Settings sections: Subagents / Skills / Memory / Extensions / Automation.
	Agents(ctx context.Context) ([]client.SubagentProfile, error)
	Skills(ctx context.Context) ([]client.SkillInfo, error)
	SkillProposals(ctx context.Context) (*client.SkillProposalsResponse, error)
	ReviewSkillProposal(ctx context.Context, id, decision string) error
	AdoptSkillProposal(ctx context.Context, id string) error
	Memory(ctx context.Context) (*client.MemoryResponse, error)
	SearchMemory(ctx context.Context, query string) ([]client.MemoryEntry, error)
	AddMemory(ctx context.Context, content string, pinned bool) (*client.MemoryEntry, error)
	UpdateMemory(ctx context.Context, id string, content string, pinned bool) (*client.MemoryEntry, error)
	DeleteMemory(ctx context.Context, id string) error
	MCPStatus(ctx context.Context) (*client.MCPSnapshot, error)
	PluginStatus(ctx context.Context) (*client.PluginSnapshot, error)
	ReloadMCP(ctx context.Context) (*client.MCPSnapshot, error)
	ReloadPlugins(ctx context.Context) (*client.PluginSnapshot, error)
	AddMCPServer(ctx context.Context, name, command, args string) error
	RemoveMCPServer(ctx context.Context, name string) error
	SetMCPServerEnabled(ctx context.Context, name string, enable bool) error
	InstallPlugin(ctx context.Context, sourceDir string) error
	RemovePlugin(ctx context.Context, id string) error
	AutomationStatus(ctx context.Context) (*client.AutomationStatus, error)
	AutomationKill(ctx context.Context) (*client.AutomationStatus, error)
	AutomationResume(ctx context.Context) (*client.AutomationStatus, error)

	// Artifacts & Recap / Reflection (BUG-04, BUG-05).
	Artifacts(ctx context.Context) (*client.ArtifactsHome, error)
	ProjectArtifacts(ctx context.Context, projectID string, offset, limit int, q string) (*client.ArtifactsProjectPage, error)
	ArtifactVersions(ctx context.Context, artifactID string) (*client.ArtifactVersions, error)
	ArtifactPreview(ctx context.Context, artifactID string, version int) (*client.ArtifactPreview, error)
	ArtifactRaw(ctx context.Context, artifactID string, version int) ([]byte, error)
	ArtifactRemove(ctx context.Context, artifactID string) error
	ArtifactClaim(ctx context.Context, artifactID string, body client.ArtifactClaimBody) (*client.Artifact, error)
	SessionRecap(ctx context.Context, sessionID string) (*client.SessionRecap, error)
	SessionRecapManual(ctx context.Context, sessionID string) (*client.SessionRecap, error)
	AckRecapShown(ctx context.Context, sessionID, recapID string, shown bool) error
	ReflectionConfirm(ctx context.Context, id string) (*client.ReflectionCandidate, error)
	ReflectionDismiss(ctx context.Context, id string) (*client.ReflectionCandidate, error)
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
	// PickFiles opens an OS file picker to select input materials for a new task
	// (wired to mygo.Dialog.Open in cmd).
	PickFiles   func() ([]string, error)
	PickImages  func() ([]string, error)
	SavePreview func(string) (string, error)
	OpenPreview func(string) error
	// PickFolder opens an OS folder picker to register an existing local folder
	// as a project (mygo.Dialog.Open with Directory in cmd). It returns "" when
	// the user cancels, so a cancellation has no side effect.
	PickFolder func() (string, error)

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
	openedCopies   []string
	previewWorkers sync.WaitGroup
	previewCtx     context.Context
	stopPreviews   context.CancelFunc
	// Only the installed snapshot owns these child run summaries.
	currentRuns map[string]subrunView
	stopping    map[string]string
	opts        Options
	model       *views.Model
	act         views.Actions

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

	snap              state.Snapshot
	pending           map[string]*streamUpdate // per open block; protected by mu, sealed by a structural publish
	activities        map[string]*sessionActivity
	activityClockStop context.CancelFunc
	dedupe            *state.Dedupe
	gen               state.Generation
	recapGen          state.Generation
	artifactsGen      state.Generation
	artPreviewGen     state.Generation
	recapCancel       context.CancelFunc
	artifactsCancel   context.CancelFunc
	// 产物首页全量懒加载（mu 保护）：artHome 是当前代次已到达的首页分组（nil = 还没到），
	// artNeedAll 表示视图已请求全量，artAllStarted 防止同一代次重复逐项目读取。
	artHome            []views.ArtifactGroup
	artHomeBase        context.Context
	artNeedAll         bool
	artAllStarted      bool
	artPreviewCancel   context.CancelFunc
	artProjectID       string
	artProjectName     string
	artProjectTotal    int
	artProjectHasMore  bool
	artProjectItems    []views.ArtifactItem
	artPreviewVersions map[string][]views.ArtifactVersionItem
	sessions           map[string]fetchedSession
	contexts           map[string]*client.SessionContextReport
	approvalsRaw       map[string]client.Approval
	projects           []client.Project
	presets            []client.Preset
	defaultPreset      string
	// health is the latest /api/health answer (probeLoop / connect), reused
	// by the settings snapshot instead of a fourth parallel request.
	health *client.Health
	// freshInstall records the last loadSession install of the selected
	// session that is still authoritative; while it matches, the debounced
	// refresh skips refetching that session (see sessionFreshLocked).
	freshInstall freshInstall

	refreshMu  sync.Mutex
	dirty      bool
	refreshing bool
	timer      *time.Timer

	answering     sync.Map
	approvalMu    sync.Mutex
	approvalState map[string]string

	newTaskMu           sync.Mutex
	pendingNewTaskSig   string
	pendingNewTaskReqID string

	submitting atomic.Bool
	admission  *pendingAdmission // mu protected
	retry      chan struct{}

	// Main-thread only (touched inside Post callbacks).
	streamID  string
	pushed    string
	detailSig string
	detail    *views.SessionDetail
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
		sessions:      map[string]fetchedSession{},
		contexts:      map[string]*client.SessionContextReport{},
		approvalsRaw:  map[string]client.Approval{},
		approvalState: map[string]string{},
		activities:    map[string]*sessionActivity{},
		dedupe:        state.NewDedupe(0),
		retry:         make(chan struct{}, 1),
	}
	c.previewCtx, c.stopPreviews = context.WithCancel(context.Background())
	c.failure.DataRoot = opts.DataRoot
	c.act = c.buildActions()
	return c
}

// fetchedSession 是 c.sessions 里每个会话驻留的瘦身形态：只拷贝投影层实际
// 读取的字段（列表行的预设/模型、详情头的标题/状态/文件、退出保护的
// busy/state、停止按钮的 active 回合）。完整的 client.Session（含全部
// Messages 与 usage/subagents 等原始块）从不驻留——当前会话的消息全文装在
// state.Snapshot 里，切换会话时由 loadSession 重新拉取（GET /api/sessions/:id），
// 所以这里不保留也不会丢用户可见数据。
type fetchedSession struct {
	PendingReview                   *client.ReviewBinding
	Title                           string
	State                           string
	Error                           string
	Busy                            bool
	PresetLabel                     string
	Model                           string // "" = 服务端没有模型
	ProjectID                       string // "" = 未绑定项目
	ActiveTurnID                    string // "" = 没有在跑的回合
	PlanMode, GoalMode, PlanPending bool
	Asks                            []views.Ask
	UpdatedAt                       string
	// ReadOnly / ProjectUnavailable 是服务端 summary 的透传（01-natural-dialog.md
	// §02/§03）：当前只读范围与不可用的项目目录路径。
	ReadOnly           string
	ProjectUnavailable string
	Files              []client.File
	TurnChanges        []client.TurnChangeRecord
	GoalProgress       *client.GoalProgress
	GoalChecklist      *client.GoalChecklist
	Swarm              *client.Swarm
}

// slimSession 把一次会话响应（列表行或全量快照）投影成驻留形态。
func slimSession(s *client.Session) fetchedSession {
	out := fetchedSession{
		PendingReview:      s.PendingReview,
		Title:              s.Title,
		State:              s.State,
		Busy:               s.Busy,
		PresetLabel:        s.PresetLabel,
		PlanMode:           s.PlanMode,
		GoalMode:           s.GoalMode,
		PlanPending:        s.PlanPending,
		UpdatedAt:          s.UpdatedAt,
		ReadOnly:           readOnlyWireValue(s.ReadOnly),
		ProjectUnavailable: s.ProjectUnavailable,
		Asks:               asksView(s.PendingAsks),
		Files:              append([]client.File(nil), s.Files...),
		TurnChanges:        append([]client.TurnChangeRecord(nil), s.TurnChanges...),
		GoalProgress:       s.GoalProgress,
		GoalChecklist:      s.GoalChecklist,
		Swarm:              s.Swarm,
	}
	if s.Model != nil {
		out.Model = *s.Model
	}
	if s.ProjectID != nil {
		out.ProjectID = *s.ProjectID
	}
	if s.ActiveTurnID != nil {
		out.ActiveTurnID = *s.ActiveTurnID
	}
	if s.Error != nil {
		out.Error = strings.TrimSpace(*s.Error)
	}
	return out
}

// freshInstall 是「选中会话的权威快照已装进内存」的凭证：安装前的请求代次
// 与事件 mark，加上快照自身的 updated_at。三者仍与当前状态一致时，防抖刷新
// 可以跳过对该会话的重复 GET（loadSession 刚装好的数据就是权威数据）。
type freshInstall struct {
	id        string
	gen       uint64
	mark      uint64
	updatedAt string
}

// invalidateFreshInstall 撤销「已装好权威快照」的凭证：任何会改变服务端状态
// 的用户动作、流恢复、探活恢复之后，内存不再能证明自己仍是权威，下一次刷新
// 必须重拉选中会话。
func (c *Controller) invalidateFreshInstall() {
	c.mu.Lock()
	c.freshInstall = freshInstall{}
	c.mu.Unlock()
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
	actStop := c.activityClockStop
	c.activityClockStop = nil
	c.activities = nil
	c.cancelRecapLocked()
	c.cancelArtifactsLocked()
	c.cancelArtPreviewLocked()
	svc := c.svc
	c.svc, c.api = nil, nil
	c.dead = true
	copies := c.openedCopies
	c.openedCopies = nil
	c.conn = views.ConnOffline
	c.mu.Unlock()

	for _, path := range copies {
		removePreviewCopy(path)
	}
	if connStop != nil {
		connStop()
	}
	if actStop != nil {
		actStop()
	}
	if cancel != nil {
		cancel()
	}
	if c.stopPreviews != nil {
		c.stopPreviews()
	}
	c.previewWorkers.Wait()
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
// Both paths must release the host handles: after a graceful Shutdown the
// child has already exited, so Close only drops the pipes and the job object
// (its isExited guard never kills a live process); Kill closes them itself.
func (c *Controller) stopService(svc *Service) {
	if svc == nil {
		return
	}
	if svc.Shutdown != nil {
		if err := svc.Shutdown(); err == nil {
			if svc.Close != nil {
				_ = svc.Close()
			}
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
	c.health = h
	c.snap = state.Snapshot{}
	c.dedupe = state.NewDedupe(0)
	c.gen.Next() // invalidate requests from the previous service instance
	c.cancelRecapLocked()
	c.cancelArtifactsLocked()
	c.cancelArtPreviewLocked()
	c.artPreviewVersions = map[string][]views.ArtifactVersionItem{}
	c.sessions = map[string]fetchedSession{}
	c.contexts = map[string]*client.SessionContextReport{}
	c.stopping = map[string]string{}
	c.approvalsRaw = map[string]client.Approval{}
	c.approvalState = map[string]string{}
	c.freshInstall = freshInstall{}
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
	recovered := c.conn != views.ConnOnline
	if recovered {
		// A frame is proof of life: the stream is back. Events may have been
		// missed while it was down, so the next refresh must refetch.
		c.conn = views.ConnOnline
		c.freshInstall = freshInstall{}
	}
	var clearActSID string
	var clearActVal views.LiveActivity
	if sid, ok := activitySessionID(se.Topic); ok && !durable {
		act, show := c.applyActivityLocked(sid, se.Payload)
		c.mu.Unlock()
		if show {
			c.postToMain(func() {
				if c.model.Selected.Peek() == sid {
					c.model.SetLiveActivity(act)
				}
			})
		}
		if recovered {
			c.publish()
			c.markDirty()
		}
		return
	}
	if sid, ok := liveSessionID(se.Topic); ok && !durable {
		before := c.snap.Live
		var p state.TurnEventPayload
		if json.Unmarshal(se.Payload, &p) != nil {
			c.mu.Unlock()
			return
		}
		c.touchActivityLocked(sid)
		live, idx := c.snap.MergeTurn(sid, p)
		changed := sid == c.selected && !c.snap.TurnEnded(sid, p.TurnID) && c.progressLocked(sid, p)
		if idx >= 0 {
			c.snap.Live = live
		}
		if !recovered && !changed && (idx < 0 || sid != c.selected) {
			c.mu.Unlock()
			return
		}
		if !recovered && growingMainText(before, live, idx) {
			flush := c.queueTextLocked(live[idx])
			c.mu.Unlock()
			if flush != nil {
				c.postToMain(flush)
			}
			return
		}
		if !recovered && growingThinking(before, live, idx) {
			flush := c.queueThinkingLocked(live[idx])
			c.mu.Unlock()
			if flush != nil {
				c.postToMain(flush)
			}
			return
		}
	} else {
		c.snap = c.snap.Apply(se, c.dedupe)
		if rest, ok := strings.CutPrefix(se.Topic, "session."); ok {
			if dot := strings.LastIndexByte(rest, '.'); dot > 0 {
				sid, kind := rest[:dot], rest[dot+1:]
				switch kind {
				case "turn_completed", "deleted":
					if act, clear := c.clearActivityLocked(sid); clear {
						clearActSID, clearActVal = sid, act
					}
				case "state_changed":
					var st struct {
						State string `json:"state"`
					}
					if json.Unmarshal(se.Payload, &st) == nil && st.State != "" && st.State != "queued" && st.State != "running" {
						if act, clear := c.clearActivityLocked(sid); clear {
							clearActSID, clearActVal = sid, act
						}
					}
				}
			}
		}
	}
	c.mu.Unlock()

	if clearActSID != "" {
		sid, act := clearActSID, clearActVal
		c.postToMain(func() {
			if c.model.Selected.Peek() == sid {
				c.model.SetLiveActivity(act)
			}
		})
	}

	c.publish()
	if se.Topic == "harness.artifacts.updated" {
		c.refreshActiveArtifacts()
	}
	if durable {
		// 持久事件：防抖拉一次权威快照（sessions / 当前会话 / approvals）。
		c.markDirty()
	}
	if recovered {
		c.markDirty()
	}
}

type streamUpdate struct{ id, text string }

func liveSessionID(topic string) (string, bool) {
	rest, ok := strings.CutPrefix(topic, "session.")
	id, turn := strings.CutSuffix(rest, ".turn_event")
	return id, ok && turn && id != ""
}

// First text, thinking, tools and seals still need a full projection.
func growingMainText(before, live []state.LiveTurn, idx int) bool {
	if idx < 0 || idx >= len(before) || before[idx].Text == "" ||
		len(live[idx].Text) <= len(before[idx].Text) || live[idx].Key.RunID != "" {
		return false
	}
	for _, later := range live[idx+1:] {
		if later.Key.SessionID == live[idx].Key.SessionID && later.Key.RunID == "" {
			return false
		}
	}
	return true
}

// growingThinking reports a pure thinking delta: the main agent's turn
// appended to its thinking buffer and nothing structural moved (text, sealed
// segments and timeline are untouched), so the frame needs no projection.
func growingThinking(before, live []state.LiveTurn, idx int) bool {
	if idx < 0 || idx >= len(before) || before[idx].Thinking == "" ||
		len(live[idx].Thinking) <= len(before[idx].Thinking) || live[idx].Key.RunID != "" {
		return false
	}
	if live[idx].Text != before[idx].Text ||
		len(live[idx].Sealed) != len(before[idx].Sealed) ||
		len(live[idx].Timeline) != len(before[idx].Timeline) {
		return false
	}
	return true
}

// queueStreamLocked schedules at most one coalescing callback per open block
// (the streaming text block and the thinking block can be pending at the same
// time). A structural publish already includes the cumulative text and
// supersedes every queued callback.
func (c *Controller) queueStreamLocked(id, sid, text string, push func(string)) func() {
	if c.pending == nil {
		c.pending = map[string]*streamUpdate{}
	}
	if queued := c.pending[id]; queued != nil {
		queued.text = text
		return nil
	}
	update := &streamUpdate{id: id, text: text}
	c.pending[id] = update
	return func() {
		c.mu.Lock()
		if c.pending[id] != update {
			c.mu.Unlock()
			return
		}
		delete(c.pending, id)
		text := update.text
		c.mu.Unlock()
		push(text)
	}
}

// queueTextLocked rides the views Live channel: AppendChunk appends the delta
// without rebuilding any block list.
func (c *Controller) queueTextLocked(turn state.LiveTurn) func() {
	id, sid := openBlockID(turn), turn.Key.SessionID
	return c.queueStreamLocked(id, sid, turn.Text, func(text string) {
		if c.streamID == id && c.model.Selected.Peek() == sid {
			c.pushStream(id, text)
		}
	})
}

// queueThinkingLocked coalesces thinking deltas. views renders thinking from
// the block body (KindThinking blocks never ride the Live channel), so the
// flush patches one block of the last projection instead of rebuilding it.
func (c *Controller) queueThinkingLocked(turn state.LiveTurn) func() {
	id, sid := thinkingBlockID(turn), turn.Key.SessionID
	return c.queueStreamLocked(id, sid, turn.Thinking, func(text string) {
		c.patchThinking(id, sid, text)
	})
}

// patchThinking swaps the thinking body of the last projected detail without a
// full projection. It runs on the main thread only, after every projection
// queued before it, and a newer publish always supersedes it first (its slot
// was cleared), so the cached body is a prefix of text.
func (c *Controller) patchThinking(id, sid, text string) {
	if c.model.Selected.Peek() != sid || c.detail == nil || c.detail.ID != sid {
		return
	}
	at := -1
	for i := range c.detail.Blocks {
		if c.detail.Blocks[i].ID == id {
			at = i
			break
		}
	}
	if at < 0 {
		return
	}
	if body := c.detail.Blocks[at].Body; body == text || (body != "" && !strings.HasPrefix(text, body)) {
		// Already current, or a newer projection already carried more thinking.
		return
	}
	next := *c.detail
	next.Blocks = append(append([]views.Block(nil), c.detail.Blocks[:at]...), c.detail.Blocks[at:]...)
	next.Blocks[at].Body = text
	c.detail = &next
	c.detailSig = detailSignature(&next)
	c.model.SetDetail(&next)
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
				ready := modelReady(h)
				modelChanged := c.modelOK != ready
				c.modelOK = ready
				c.health = h
				if wasDown {
					// The service was unreachable: persistent events may have
					// been missed, so the repair refresh must refetch.
					c.freshInstall = freshInstall{}
				}
				c.mu.Unlock()
				failingSince = time.Time{}
				if wasDown {
					c.markDirty()
				}
				// 稳态（在线且模型就绪结论没变）不投影：SSE 事件自会驱动 UI。
				if wasDown || modelChanged {
					c.publish()
				}
				continue
			}
			if failingSince.IsZero() {
				failingSince = time.Now()
			}
			c.mu.Lock()
			before := c.conn
			switch {
			case time.Since(failingSince) >= c.opts.OfflineAfter:
				c.conn = views.ConnOffline
			case c.conn == views.ConnOnline:
				c.conn = views.ConnDegraded
			}
			moved := c.conn != before
			c.mu.Unlock()
			// 持续 Degraded（还没到 Offline 窗口）不重复投影。
			if moved {
				c.publish()
			}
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
// approvals, the projects and the account settings (default model + catalog,
// the new-task composer reads them), then publishes the merged view state.
// The six list requests are independent and go out in parallel (hand-rolled
// goroutines + WaitGroup: no golang.org/x/sync dependency); their results are
// installed in the original order so the selected session's authoritative
// snapshot still lands last, via loadSession below.
func (c *Controller) reloadAll(ctx context.Context) {
	c.mu.Lock()
	api := c.api
	sel := c.selected
	c.mu.Unlock()
	if api == nil {
		return
	}
	var (
		wg           sync.WaitGroup
		list         *client.SessionList
		listErr      error
		projectList  *client.ProjectList
		projectsErr  error
		settingsResp *client.Settings
		settingsErr  error
		modelsResp   *client.ModelsResponse
		modelsErr    error
		presetList   *client.PresetsResponse
		presetsErr   error
		approvalList *client.Approvals
		approvalsErr error
	)
	wg.Add(6)
	go func() { defer wg.Done(); list, listErr = api.Sessions(ctx, "") }()
	go func() { defer wg.Done(); projectList, projectsErr = api.Projects(ctx) }()
	go func() { defer wg.Done(); presetList, presetsErr = api.Presets(ctx) }()
	go func() { defer wg.Done(); approvalList, approvalsErr = api.Approvals(ctx) }()
	go func() { defer wg.Done(); settingsResp, settingsErr = api.Settings(ctx) }()
	go func() { defer wg.Done(); modelsResp, modelsErr = api.Models(ctx) }()
	wg.Wait()

	// sel 的列表行 updated_at：与已安装快照比较，谁新谁权威。
	selUpdatedAt := ""
	if listErr == nil && list != nil {
		summaries := make([]state.SessionSummary, 0, len(list.Sessions))
		c.mu.Lock()
		for i := range list.Sessions {
			s := &list.Sessions[i]
			sid := sessionIDOf(s)
			if sid == "" {
				continue
			}
			summaries = append(summaries, sessionToStateSnapshot(s).Summary)
			// 列表行没有文件详情。仅同步后台会话的待答和待批准信息，当前会话由详情请求更新。
			if cached, ok := c.sessions[sid]; !ok {
				c.sessions[sid] = slimSession(s)
			} else if sid != sel {
				cached.Asks = asksView(s.PendingAsks)
				cached.PlanPending = s.PlanPending
				cached.PendingReview = s.PendingReview
				c.sessions[sid] = cached
			}
			if sid == sel {
				selUpdatedAt = s.UpdatedAt
			}
		}
		active := ""
		if list.ActiveProjectID != nil {
			active = *list.ActiveProjectID
		}
		c.snap = c.snap.ApplySessions(summaries, active)
		c.mu.Unlock()
	}
	if projectsErr == nil && projectList != nil {
		c.mu.Lock()
		c.projects = projectList.Projects
		c.mu.Unlock()
	}
	// 账户设置（默认模型）与模型目录进 SettingsState：新对话工具条里的模型下拉
	// 要在打开设置前就有数据。失败保持原状——反馈条只留给主动操作，启动拉取静默。
	if settingsErr == nil && settingsResp != nil {
		c.updateSettingsState(func(st *views.SettingsState) {
			applyServerSettings(st, settingsResp)
		}, false)
	}
	if modelsErr == nil && modelsResp != nil {
		c.updateSettingsState(func(st *views.SettingsState) {
			applyServerModels(st, modelsResp)
		}, false)
	}
	if presetsErr == nil && presetList != nil && len(presetList.Presets) > 0 {
		c.mu.Lock()
		c.presets = presetList.Presets
		c.defaultPreset = presetList.DefaultPreset
		c.mu.Unlock()
		opts := viewPresets(presetList.Presets, presetList.DefaultPreset)
		defKey := presetList.DefaultPreset
		c.postToMain(func() { c.model.SetPresets(opts, defKey) })
	}
	if approvalsErr == nil && approvalList != nil {
		c.mu.Lock()
		pending := make([]state.Approval, 0, len(approvalList.Approvals))
		raw := make(map[string]client.Approval, len(approvalList.Approvals))
		for _, a := range approvalList.Approvals {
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
		// loadSession 刚安装过、且之后没有任何代次/mark/列表行变化的会话，
		// 内存里已经是权威数据，刷新不必重复拉取。
		c.mu.Lock()
		fresh := c.sessionFreshLocked(sel, selUpdatedAt)
		c.mu.Unlock()
		if !fresh {
			c.loadSession(ctx, api, sel)
		}
	}
	c.publish()
}

// sessionFreshLocked reports whether the selected session's authoritative
// snapshot is already installed and still current: the same request epoch (no
// newer load started), the same event mark (no persistent event for the
// session), a snapshot that knows its own updated_at, and a session list that
// carries no newer row for it. The caller holds c.mu.
func (c *Controller) sessionFreshLocked(id, listUpdatedAt string) bool {
	st := c.freshInstall
	if st.id == "" || st.id != id || c.snap.CurrentSessionID != id {
		return false
	}
	if c.gen.Stale(st.gen) || c.snap.Mark != st.mark {
		return false
	}
	// 装来的快照不知道自己的 updated_at 时无法证明谁更新，保守重拉。
	if st.updatedAt == "" {
		return false
	}
	// 服务端时间戳是 toISOString() 的 UTC 定长格式，字典序即时间序；
	// 列表里没有这一行（列表更旧）也算不比缓存新。
	return listUpdatedAt == "" || listUpdatedAt <= st.updatedAt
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
// request guard against a stale response overwriting newer state. The session
// snapshot and its context-usage report are independent and fetched in
// parallel.
func (c *Controller) loadSession(ctx context.Context, api API, id string) {
	if id == "" {
		return
	}
	c.mu.Lock()
	if c.selected != id {
		c.mu.Unlock()
		return
	}
	tok := c.snap.LoadToken(&c.gen)
	previousReport := c.contexts[id]
	c.mu.Unlock()

	var (
		wg      sync.WaitGroup
		sess    *client.Session
		sessErr error
		report  *client.SessionContextReport
	)
	wg.Add(2)
	go func() { defer wg.Done(); sess, sessErr = api.Session(ctx, id) }()
	go func() { defer wg.Done(); report, _ = api.SessionContext(ctx, id) }()
	wg.Wait()
	if sessErr != nil || sess == nil {
		return
	}

	c.mu.Lock()
	if c.selected != id || c.gen.Stale(tok.Gen) {
		c.mu.Unlock()
		return
	}
	if report != nil && c.contexts[id] == previousReport {
		c.contexts[id] = report
	}
	next, ok := c.snap.ApplyCurrentSnapshot(sessionToStateSnapshot(sess), tok, &c.gen)
	if ok {
		c.snap = next
		c.sessions[id] = slimSession(sess)
		c.installRunsLocked(id, sess.Subruns, c.sessions[id].ActiveTurnID)
		if !sess.Busy {
			delete(c.stopping, id)
		}
		// 记下「这份权威数据已安装」：代次/mark/列表行都没动过时，
		// 紧随其后的防抖刷新可以跳过对同一会话的重复拉取。
		c.freshInstall = freshInstall{id: id, gen: tok.Gen, mark: tok.Mark, updatedAt: sess.UpdatedAt}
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
	c.pending = nil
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
		if fetched, ok := c.sessions[s.SessionID]; ok {
			row.Mode = fetched.PresetLabel
			row.Questions = len(fetched.Asks)
			row.PlanPending = fetched.PlanPending
			row.Model = fetched.Model
			row.ReadOnly = fetched.ReadOnly
			row.ProjectUnavailable = fetched.ProjectUnavailable
			if fetched.GoalProgress != nil && fetched.GoalProgress.Total > 0 {
				if fetched.GoalProgress.PlanDraftOnly {
					row.GoalLabel = "草稿"
				} else {
					row.GoalLabel = fetched.GoalProgress.Label
				}
			}
		}
		out = append(out, row)
	}
	return out
}

// viewDetailLocked builds the snapshot of one session.
func (c *Controller) viewDetailLocked(id string) (*views.SessionDetail, string, string) {
	names := projectNameIndex(c.projects)
	fetched, hasFetched := c.sessions[id]
	detail := &views.SessionDetail{ID: id}

	var stateText string
	for _, s := range c.snap.Sessions {
		if s.SessionID == id {
			detail.Title = s.Title
			stateText = s.State
			if s.ProjectID != nil {
				detail.ProjectID = *s.ProjectID
				detail.ProjectName = names[*s.ProjectID]
			}
			break
		}
	}
	if hasFetched {
		if detail.Title == "" {
			detail.Title = fetched.Title
		}
		if stateText == "" {
			stateText = fetched.State
		}
		detail.Mode = fetched.PresetLabel
		detail.Model = fetched.Model
		detail.ReadOnly = fetched.ReadOnly
		detail.PlanMode, detail.GoalMode, detail.PlanPending = fetched.PlanMode, fetched.GoalMode, fetched.PlanPending
		detail.Asks = append([]views.Ask(nil), fetched.Asks...)
		if fetched.PendingReview != nil {
			detail.PendingArtifactID = fetched.PendingReview.ArtifactID
			detail.PendingArtifactVersion = fetched.PendingReview.Version
		}
		detail.ProjectUnavailable = fetched.ProjectUnavailable
		if detail.ProjectID == "" && fetched.ProjectID != "" {
			detail.ProjectID = fetched.ProjectID
		}
		if detail.ProjectName == "" && fetched.ProjectID != "" {
			detail.ProjectName = names[fetched.ProjectID]
		}
		detail.Inputs, detail.Deliverables = fileItems(fetched.Files)
		detail.TurnChanges = viewTurnChanges(fetched.TurnChanges)
		detail.GoalChecklist = viewGoalChecklist(fetched.GoalChecklist)
		detail.Swarm = viewSwarm(fetched.Swarm, time.Now())
		detail.UpdatedAt = timeLabel(fetched.UpdatedAt, time.Now())
	}
	detail.State = taskState(stateText)
	detail.Stopping = detail.Running() && c.stopping[id] != "" && c.stopping[id] == c.activeTurnLocked(id)

	// 消息块：只有当前会话的 state 消息属于这个会话。
	if c.snap.CurrentSessionID == id {
		runs := c.currentRuns
		for _, m := range c.snap.Messages {
			detail.Blocks = append(detail.Blocks, messageBlocksWithRuns(m, runs)...)
		}
		// 服务端把用户主动停止也记成 idle：最后回合被中止的是「已停止」，
		// 否则保持中性的可继续输入（01-natural-dialog.md §03）。
		if detail.State == views.StateIdle && lastTurnAborted(c.snap.Messages) {
			detail.State = views.StateStopped
		}
		if detail.State == views.StateNeedsAttention && hasFetched && fetched.Error != "" {
			hasErrBlock := false
			for i := len(detail.Blocks) - 1; i >= 0; i-- {
				if detail.Blocks[i].User {
					break
				}
				if detail.Blocks[i].Kind == views.KindText && detail.Blocks[i].Status == views.StatusFailed {
					hasErrBlock = true
					break
				}
			}
			if !hasErrBlock {
				detail.Blocks = append(detail.Blocks, views.Block{
					ID:     "session-err:" + id,
					Kind:   views.KindText,
					Status: views.StatusFailed,
					Body:   "（本回合未完成：" + fetched.Error + "）",
				})
			}
		}
	}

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
		for _, member := range rep.Members {
			if member.BotID == "main" && member.Model != "" {
				detail.Model = member.Model
			}
		}
	}

	// 子代理的输出只显示在对应的详情中。
	live := c.snap.LiveFor(id)
	streamIdx := -1
	for i := len(live) - 1; i >= 0; i-- {
		if live[i].Key.RunID == "" && (live[i].Text != "" || len(live[i].Sealed) > 0 || len(live[i].Timeline) > 0 || live[i].Thinking != "") {
			streamIdx = i
			break
		}
	}
	streamID, streamText := "", ""
	for i, turn := range live {
		blocks, id := liveBlocks(turn, i == streamIdx)
		if turn.Key.RunID != "" {
			blocks = childBlocks(blocks, c.currentRuns[turn.Key.RunID])
			id = ""
		}
		detail.Blocks = append(detail.Blocks, blocks...)
		if i == streamIdx {
			streamID, streamText = id, turn.Text
		}
	}
	detail.Blocks = withoutParallelParents(detail.Blocks)
	return detail, streamID, streamText
}

// applyView and pushStream update views.Model only on the main thread.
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
	// c.detail 始终指向最近一次投影，patchThinking 在它之上做单块替换。
	c.detail = ws.detail
	if sig := detailSignature(ws.detail); sig != c.detailSig {
		c.detailSig = sig
		if ws.detail != nil {
			m.SetDetail(ws.detail)
		}
	}
	if ws.detail == nil || !ws.detail.Running() {
		if cur := m.LiveActivity.Peek(); cur.Phase != "" && (ws.detail == nil || cur.SessionID == ws.detail.ID) {
			m.SetLiveActivity(views.LiveActivity{})
		}
	}
	// 3) 增量：只把还没推过的部分追加到流式正文块。
	c.pushStream(ws.streamID, ws.streamText)
}

func (c *Controller) pushStream(id, text string) {
	if id == "" {
		return
	}
	if !strings.HasPrefix(text, c.pushed) {
		// A delayed projection must not reset the offset and replay old text.
		return
	}
	if delta := text[len(c.pushed):]; delta != "" {
		if c.model.AppendChunk(id, delta) {
			c.pushed = text
		}
	}
}

// ---------- actions ----------

func (c *Controller) buildActions() views.Actions {
	return views.Actions{
		OnSubmit:                c.actionSubmit,
		OnSubmitFull:            c.actionSubmitFull,
		OnCreateTask:            c.actionCreateTask,
		OnPickAttachments:       c.actionPickAttachments,
		OnPickImages:            c.actionPickImages,
		OnAddImageFiles:         c.actionAddImageFiles,
		LoadSessionImageThumb:   c.loadSessionImageThumb,
		SearchReferences:        c.searchReferences,
		ResolveReference:        c.resolveReference,
		OnOpenDiff:              c.actionOpenDiff,
		OnRevalidateGoal:        c.actionRevalidateGoal,
		OnRestoreSwarm:          c.actionRestoreSwarm,
		OnStop:                  c.actionStop,
		OnCancelAdmission:       c.cancelAdmission,
		OnAccept:                c.actionAccept,
		OnDeleteSession:         c.actionDeleteSession,
		OnRenameSession:         c.actionRenameSession,
		OnApproval:              c.actionApproval,
		OnNewTask:               c.actionNewTask,
		OnSelectSession:         c.actionSelectSession,
		OnAddProject:            c.actionAddProject,
		OnAnswerAsk:             c.actionAnswerAsk,
		OnApprovePlan:           c.actionApprovePlan,
		OnRefresh:               c.actionRefresh,
		OnOpenSettings:          c.actionOpenSettings,
		OnOpenSettingsSection:   c.actionOpenSettingsSection,
		OnSaveConnection:        c.actionSaveConnection,
		OnSaveAuxSettings:       c.actionSaveAuxSettings,
		OnSelectModel:           c.actionSelectModel,
		OnRefreshModels:         c.actionRefreshModels,
		OnVerifyModel:           c.actionVerifyModel,
		OnSetApprovalMode:       c.actionSetApprovalMode,
		OnCheckUpdate:           c.actionCheckUpdate,
		OnToggleTheme:           c.actionToggleTheme,
		OnSelectSettingsSection: c.actionSelectSettingsSection,
		OnRefreshSubagents:      c.actionRefreshSubagents,
		OnRefreshSkills:         c.actionRefreshSkills,
		OnReviewSkillProposal:   c.actionReviewSkillProposal,
		OnAdoptSkillProposal:    c.actionAdoptSkillProposal,
		OnRefreshMemory:         c.actionRefreshMemory,
		OnSearchMemory:          c.actionSearchMemory,
		OnAddMemory:             c.actionAddMemory,
		OnUpdateMemory:          c.actionUpdateMemory,
		OnDeleteMemory:          c.actionDeleteMemory,
		OnRefreshExtensions:     c.actionRefreshExtensions,
		OnReloadMCP:             c.actionReloadMCP,
		OnReloadPlugins:         c.actionReloadPlugins,
		OnAddMCPServer:          c.actionAddMCPServer,
		OnRemoveMCPServer:       c.actionRemoveMCPServer,
		OnToggleMCPServer:       c.actionToggleMCPServer,
		OnInstallPlugin:         c.actionInstallPlugin,
		OnRemovePlugin:          c.actionRemovePlugin,
		OnRefreshAutomation:     c.actionRefreshAutomation,
		OnAutomationKill:        c.actionAutomationKill,
		OnAutomationResume:      c.actionAutomationResume,
		OnChangeEffort:          c.actionChangeEffort,
		LoadPreview:             c.loadPreview,
		LoadDocument:            c.loadDocument,
		ExportDocument:          c.exportDocument,
		OnOpenArtifacts:         c.actionOpenArtifacts,
		OnNeedAllArtifacts:      c.actionNeedAllArtifacts,
		OnOpenArtifactsProject:  c.actionOpenArtifactsProject,
		OnLoadMoreArtifacts:     c.actionLoadMoreArtifacts,
		OnOpenArtifact:          c.actionOpenArtifact,
		OnSelectArtifactVersion: c.actionSelectArtifactVersion,
		OnRemoveArtifact:        c.actionRemoveArtifact,
		LoadArtifactThumb:       c.loadArtifactThumb,
		LoadArtifactExcerpt:     c.loadArtifactExcerpt,
		PostToMain:              c.postToMain,
		OnRecapJump:             c.actionRecapJump,
		OnRecapJumpArtifact:     c.actionRecapJumpArtifact,
		OnReflectionConfirm:     c.actionReflectionConfirm,
		OnReflectionDismiss:     c.actionReflectionDismiss,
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
	if req.Prompt == "" && req.Markdown == "" && len(req.Inputs) == 0 && len(req.Images) == 0 && len(req.References) == 0 {
		return
	}
	if !c.submitting.CompareAndSwap(false, true) {
		return
	}
	// 即将改变服务端状态：内存快照不再自证权威，随后的刷新须重拉。
	c.invalidateFreshInstall()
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
	prompt := req.Prompt
	if req.SwarmMode {
		if prompt != "" {
			prompt = "/swarm " + prompt
		} else {
			prompt = "/swarm"
		}
	}
	payload := client.CreateSessionRequest{
		Prompt:        prompt,
		Markdown:      req.Markdown,
		Preset:        strings.TrimSpace(req.Preset),
		Title:         strings.TrimSpace(req.Title),
		ProjectID:     &client.ProjectRef{Value: strings.TrimSpace(req.ProjectID)},
		ThinkingLevel: thinkingLevel(req.Effort),
		RequestID:     reqID,
		Inputs:        inputs,
		Images:        toClientImages(req.Images),
		ImagePolicy:   req.ImagePolicy,
		Model:         strings.TrimSpace(req.Model),
		References:    toClientRefs(req.References),
		ConfirmStale:  req.ConfirmStale,
	}
	if req.PlanMode || req.GoalMode {
		payload.Settings = &client.CreateSessionSettings{PlanMode: req.PlanMode, GoalMode: req.GoalMode}
	}
	if req.PlanMode || req.Preset == "plan" {
		payload.ReadOnly = "turn"
	}

	go func() {
		defer c.submitting.Store(false)
		ctx, cancel := c.reqCtx()
		defer cancel()
		sess, err := withAdmission(c, ctx, api, "", "create:"+reqID, func(ctx context.Context) (*client.Session, error) { return api.CreateSession(ctx, payload) })
		if err != nil || sess == nil {
			if vc, ok := client.ParseVisionConflict(err); ok {
				choice := &views.VisionChoiceState{
					TargetModel:  vc.Model,
					VisionModels: viewVisionModels(vc.VisionModels),
					HasText:      req.Prompt != "" || req.Markdown != "" || len(req.References) > 0,
					IsNewTask:    true,
					NewTaskReq:   req,
				}
				c.postToMain(func() {
					c.model.NewTaskSubmitting.Set(false)
					c.model.VisionChoice.Set(choice)
				})
				return
			}
			if sc, ok := client.ParseStaleReferenceConflict(err); ok {
				notice := &views.StaleRefNotice{
					Message:    sc.Error,
					Items:      viewStaleItems(sc.StaleReferences),
					IsNewTask:  true,
					NewTaskReq: req,
				}
				c.postToMain(func() {
					c.model.NewTaskSubmitting.Set(false)
					c.model.StaleRefChoice.Set(notice)
				})
				return
			}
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
		c.sessions[id] = slimSession(sess)
		c.gen.Next()
		c.cancelRecapLocked()
		c.mu.Unlock()
		c.postToMain(func() {
			c.model.Recap.Set(nil)
			c.model.RecapLoading.Set(false)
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
	write(req.Markdown)
	write(req.Preset)
	write(fmt.Sprint(req.PlanMode))
	write(fmt.Sprint(req.GoalMode))
	write(fmt.Sprint(req.SwarmMode))
	write(req.ProjectID)
	write(req.Title)
	write(thinkingLevel(req.Effort))
	for _, att := range req.Inputs {
		write(att.Name)
		write(att.Content)
	}
	write(req.ImagePolicy)
	write(req.Model)
	write(fmt.Sprint(req.ConfirmStale))
	for _, img := range req.Images {
		write(img.SHA256)
		write(img.Name)
	}
	for _, rf := range req.References {
		write(rf.ID)
		write(rf.ContentHash)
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

// actionAddProject 打开系统文件夹选择框，把选中的本地文件夹注册为项目
// （POST /api/projects {root_path, activate}）。取消选择（空路径）没有任何副作用；
// 服务端对同一 root_path 幂等（200 + existed 复用已有项目，不重复添加）。
// 成功后把项目并入本地列表并发布，左栏筛选切到该项目（新对话随之「沿用当前项目」），
// 反馈条区分「已添加 / 已存在 / 嵌套」三种说明；失败把服务端的中文错误写进反馈条。
func (c *Controller) actionAddProject() {
	if c.opts.PickFolder == nil {
		return
	}
	c.mu.Lock()
	api := c.api
	c.mu.Unlock()
	go func() {
		folder, err := c.opts.PickFolder()
		if err != nil {
			c.postToMain(func() { c.model.SetWorkbenchError("打开文件夹选择器失败：" + friendlyError(err)) })
			return
		}
		if folder == "" {
			return // 用户取消：不产生任何副作用。
		}
		if api == nil {
			c.postToMain(func() { c.model.SetWorkbenchError("服务未连接，无法添加项目。") })
			return
		}
		ctx, cancel := c.reqCtx()
		defer cancel()
		res, err := api.CreateProject(ctx, folder)
		if err != nil || res == nil {
			c.postToMain(func() { c.model.SetWorkbenchError("添加项目失败：" + friendlyError(err)) })
			return
		}
		c.mu.Lock()
		others := make([]client.Project, 0, len(c.projects))
		replaced := false
		for _, p := range c.projects {
			if p.ID == res.Project.ID {
				replaced = true
				others = append(others, res.Project)
				continue
			}
			others = append(others, p)
		}
		if !replaced {
			others = append(others, res.Project)
		}
		c.projects = others
		note := projectPathNote(res.Project, others)
		c.mu.Unlock()

		var text string
		if res.Existed {
			text = "「" + res.Project.Name + "」已添加过，未重复添加，已切换到该项目。"
		} else {
			text = "已添加项目「" + res.Project.Name + "」，新对话会沿用当前项目。"
		}
		text += note
		c.postToMain(func() {
			c.model.SelectProject(res.Project.ID)
			c.model.SetWorkbenchNotice(text)
		})
		c.markDirty()
		c.publish()
	}()
}

// projectPathNote 报告新加入的文件夹与其他已注册项目的嵌套关系（父子目录），
// 供反馈条说明两个项目会同时保留、各自独立；没有嵌套返回空串。
// 同一路径（大小写或分隔符差异）不算嵌套，由服务端去重，这里跳过。
func projectPathNote(added client.Project, all []client.Project) string {
	key := func(p string) string {
		vol := strings.ToLower(filepath.VolumeName(p))
		rest := strings.TrimPrefix(p[len(filepath.VolumeName(p)):], `\`)
		rest = strings.TrimPrefix(rest, `/`)
		parts := strings.FieldsFunc(rest, func(r rune) bool { return r == '\\' || r == '/' })
		return vol + "|" + strings.Join(parts, "|")
	}
	addedKey := key(added.RootPath)
	if addedKey == "|" || addedKey == "" {
		return ""
	}
	for _, o := range all {
		if o.ID == added.ID {
			continue
		}
		oKey := key(o.RootPath)
		if oKey == "" || oKey == "|" || oKey == addedKey {
			continue
		}
		if strings.HasPrefix(addedKey, oKey+"|") {
			return "；它位于项目「" + o.Name + "」目录内，两个项目会同时保留、各自独立。"
		}
		if strings.HasPrefix(oKey, addedKey+"|") {
			return "；它的目录里已包含项目「" + o.Name + "」，两个项目会同时保留、各自独立。"
		}
	}
	return ""
}

// actionSubmit 沿用 Harness 的会话和预设权限。
func (c *Controller) actionSubmit(text, markdown string) {
	text = strings.TrimSpace(text)
	if text == "" && markdown == "" {
		return
	}
	d := c.model.Current()
	steering := d.Running()
	level := thinkingLevel(c.model.Effort.Peek())
	if !c.submitting.CompareAndSwap(false, true) {
		return
	}
	// 即将改变服务端状态：内存快照不再自证权威，随后的刷新须重拉。
	c.invalidateFreshInstall()

	c.mu.Lock()
	api, sel, offline := c.api, c.selected, c.conn.Offline()
	turn := c.activeTurnLocked(sel)
	c.mu.Unlock()
	if api == nil || offline || steering && (sel == "" || sel != d.ID) {
		c.submitting.Store(false)
		return
	}

	go func() {
		defer c.submitting.Store(false)
		ctx, cancel := c.reqCtx()
		defer cancel()
		if sel == "" {
			req := client.CreateSessionRequest{
				Prompt:        text,
				Markdown:      markdown,
				ThinkingLevel: level,
				RequestID:     newRequestID(),
			}
			sess, err := withAdmission(c, ctx, api, "", "create:"+req.RequestID, func(ctx context.Context) (*client.Session, error) { return api.CreateSession(ctx, req) })
			if err != nil || sess == nil {
				c.postToMain(func() { c.model.NewTaskError.Set(friendlyError(err)) })
				c.markDirty()
				c.publish()
				return
			}
			id := sessionIDOf(sess)
			c.mu.Lock()
			c.selected = id
			c.sessions[id] = slimSession(sess)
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
		if steering {
			var err error
			if turn == "" {
				err = errors.New("回合尚未就绪，请稍后再试")
			} else {
				err = api.Steer(ctx, sel, turn, strings.TrimSpace(text+"\n\n"+markdown))
			}
			c.postToMain(func() {
				if err == nil {
					c.model.ClearSentDraft(sel, text, markdown)
				}
				if c.model.Selected.Peek() != sel {
					return
				}
				if err != nil {
					c.model.SessionError.Set("插话未确认，已保留草稿。" + friendlyError(err))
				} else {
					c.model.SessionError.Set("")
				}
			})
			c.markDirty()
			return
		}
		res, err := withAdmission(c, ctx, api, sel, "send:"+sel, func(ctx context.Context) (*client.SendMessageResult, error) {
			return api.SendMessage(ctx, sel, text, markdown, level)
		})
		if err != nil {
			// 409（运行中）或失败：保留草稿，刷新快照，绝不盲重试。
			msg := friendlyError(err)
			c.postToMain(func() { c.model.SessionError.Set(msg) })
			c.markDirty()
			c.publish()
			return
		}
		if res != nil && res.Session != nil {
			c.mu.Lock()
			prev := c.sessions[sel]
			updated := slimSession(res.Session)
			if len(updated.Files) == 0 && len(prev.Files) > 0 {
				updated.Files = prev.Files
			}
			if updated.Swarm == nil {
				updated.Swarm = prev.Swarm
			}
			c.sessions[sel] = updated
			c.mu.Unlock()
		}
		c.postToMain(func() {
			c.model.SessionError.Set("")
			c.model.ClearSentDraft(sel, text, markdown)
		})
		c.markDirty()
		c.publish()
	}()
}

// actionNewTask 清空选中：进入新任务面板（NewTaskKey 草稿继续保留）。
func (c *Controller) actionNewTask() {
	c.postToMain(func() {
		c.model.SelectSession("")
		c.model.Recap.Set(nil)
		c.model.RecapLoading.Set(false)
		c.mu.Lock()
		c.selected = ""
		c.gen.Next()
		c.cancelRecapLocked()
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
	c.invalidateFreshInstall()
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
			c.cancelRecapLocked()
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
	c.invalidateFreshInstall()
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
		c.sessions[id] = slimSession(sess)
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

func (c *Controller) activeTurnLocked(sel string) string {
	turn := c.snap.ActiveTurns[sel]
	if turn == "" && sel != "" {
		turn = c.sessions[sel].ActiveTurnID
	}
	if c.snap.TurnEnded(sel, turn) {
		turn = ""
	}
	if turn == "" && sel != "" {
		// 流式 live 回合（同回合的 turn_id）也能定位正在跑的回合，
		// 避免只为拿 active 而全量拉一次会话快照。
		for _, live := range c.snap.Live {
			if live.Key.SessionID == sel && live.Key.TurnID != "" {
				turn = live.Key.TurnID
				break
			}
		}
	}
	return turn
}

func (c *Controller) actionStop() {
	c.mu.Lock()
	if p := c.admission; p != nil && p.target == c.selected {
		key := p.key
		c.mu.Unlock()
		c.cancelAdmission(key)
		return
	}
	c.mu.Unlock()
	c.invalidateFreshInstall()
	c.mu.Lock()
	api, sel := c.api, c.selected
	turn := c.activeTurnLocked(sel)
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
				c.postToMain(func() {
					if c.model.Selected.Peek() == sel && !c.model.Current().Running() {
						c.model.SessionNotice.Set("当前没有运行中的回合。")
					}
				})
				c.markDirty()
				c.publish()
				return
			}
			turn = *sess.ActiveTurnID
		}
		c.mu.Lock()
		if c.stopping == nil {
			c.stopping = make(map[string]string)
		}
		if c.stopping[sel] == turn {
			c.mu.Unlock()
			return
		}
		c.stopping[sel] = turn
		c.mu.Unlock()
		c.publish()
		res, err := api.Abort(ctx, sel, turn)
		if err != nil || res == nil || !res.Aborted {
			c.mu.Lock()
			if c.stopping[sel] == turn {
				delete(c.stopping, sel)
			}
			c.mu.Unlock()
			c.postToMain(func() {
				if c.model.Selected.Peek() != sel || !c.model.Current().Running() {
					return
				}
				if err != nil {
					c.model.SessionError.Set("停止失败：" + friendlyError(err))
				} else {
					c.model.SessionError.Set("回合已结束或停止未获确认，正在刷新状态。")
				}
			})
		}
		c.markDirty()
		c.publish()
	}()
}

// actionAccept 验收当前会话；以返回的快照为准。
func (c *Controller) actionAccept() {
	c.invalidateFreshInstall()
	c.mu.Lock()
	api, sel := c.api, c.selected
	c.mu.Unlock()
	if api == nil || sel == "" {
		return
	}
	artifactID, version := "", 0
	if d := c.model.Current(); d != nil && d.ID == sel {
		artifactID, version = d.PendingArtifactID, d.PendingArtifactVersion
	}
	go func() {
		ctx, cancel := c.reqCtx()
		defer cancel()
		var sess *client.Session
		var err error
		if artifactID != "" || version > 0 {
			if scoped, ok := api.(interface {
				AcceptVersion(context.Context, string, string, int) (*client.Session, error)
			}); ok && artifactID != "" && version > 0 {
				sess, err = scoped.AcceptVersion(ctx, sel, artifactID, version)
			} else {
				err = errors.New("缺少完整的版本绑定，请刷新后重新审阅")
			}
		} else {
			sess, err = api.Accept(ctx, sel)
		}
		if err != nil {
			c.postToMain(func() { c.model.SessionError.Set("验收未通过：" + friendlyError(err)) })
			c.markDirty()
			c.publish()
			return
		}
		if sess != nil {
			c.mu.Lock()
			c.sessions[sel] = slimSession(sess)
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

// actionAnswerAsk 回答一条挂起的 ask_user 提问（06-interactive-paradigms.md §1）。
// 答案注入挂起回合；成功后清掉回答草稿并让刷新带走已解决的提问卡。
func (c *Controller) actionAnswerAsk(askID, text string) {
	askID = strings.TrimSpace(askID)
	if askID == "" {
		return
	}
	c.invalidateFreshInstall()
	c.mu.Lock()
	api, sel := c.api, c.selected
	c.mu.Unlock()
	d := c.model.Current()
	if api == nil || sel == "" || d == nil || d.ID != sel || strings.TrimSpace(text) == "" {
		return
	}
	if _, exists := c.answering.LoadOrStore(askID, true); exists {
		return
	}
	go func() {
		defer c.answering.Delete(askID)
		ctx, cancel := c.reqCtx()
		defer cancel()
		err := api.AnswerAsk(ctx, sel, askID, text)
		c.postToMain(func() {
			if c.model.Selected.Peek() != sel {
				return
			}
			if err != nil {
				c.model.SessionError.Set("回答未送达：" + friendlyError(err))
			} else {
				c.model.SessionError.Set("")
			}
		})
		c.markDirty()
		c.publish()
	}()
}

// actionApprovePlan 只提交当前展示的正式计划版本。
func (c *Controller) actionApprovePlan() {
	c.invalidateFreshInstall()
	c.mu.Lock()
	api, sel := c.api, c.selected
	offline := c.conn.Offline()
	turn := c.activeTurnLocked(sel)
	c.mu.Unlock()
	if api == nil || sel == "" || offline {
		c.postToMain(func() { c.model.SessionError.Set("服务未连接，无法批准计划。") })
		return
	}
	d := c.model.Current()
	if d == nil || d.ID != sel || !d.PlanPending || d.State != views.StateReady {
		return
	}
	binding := client.ReviewBinding{ArtifactID: d.PendingArtifactID, Version: d.PendingArtifactVersion}
	if turn != "" {
		c.postToMain(func() { c.model.SessionError.Set("回合仍在执行，等它结束后再批准。") })
		return
	}
	if !c.submitting.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer c.submitting.Store(false)
		ctx, cancel := c.reqCtx()
		defer cancel()
		res, err := withAdmission(c, ctx, api, sel, "send:"+sel, func(ctx context.Context) (*client.SendMessageResult, error) {
			return api.ApprovePlan(ctx, sel, binding)
		})
		c.postToMain(func() {
			if c.model.Selected.Peek() != sel {
				return
			}
			if err != nil || res == nil {
				c.model.SessionError.Set("批准未送达：" + friendlyError(err))
			} else {
				c.model.SessionError.Set("")
			}
		})
		c.markDirty()
		c.publish()
	}()
}

// actionApproval 裁决一条审批：请求 ID 去重，失败/409 的裁决绝不重放授权，
// 并同时刷新待办与审批审计。
func (c *Controller) actionApproval(id string, d views.ApprovalDecision) {
	if id == "" {
		return
	}
	c.invalidateFreshInstall()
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

// actionSelectSession 拉当前会话的最新快照与回顾（分别用 gen / recapGen 保护过期响应；
// 会话回顾只在真实打开会话时拉取，后台刷新绝不触发，且成功展示后才 ack）。
func (c *Controller) actionSelectSession(id string) {
	c.mu.Lock()
	c.selected = id
	c.gen.Next()
	c.cancelRecapLocked()
	openGen := c.recapGen.Current()
	api := c.api
	base := c.runCtx
	if base == nil {
		base = context.Background()
	}
	var recapCtx context.Context
	var recapCancel context.CancelFunc
	if api != nil && id != "" {
		recapCtx, recapCancel = context.WithTimeout(base, c.opts.RequestTimeout)
		c.recapCancel = recapCancel
	}
	act := c.currentActivityLocked(id)
	c.mu.Unlock()

	c.postToMain(func() {
		c.model.Recap.Set(nil)
		c.model.RecapLoading.Set(api != nil && id != "")
		c.model.SetLiveActivity(act)
	})
	if api == nil || id == "" {
		return
	}
	go func() {
		ctx, cancel := c.reqCtx()
		defer cancel()
		c.loadSession(ctx, api, id)
		c.publish()
	}()
	go c.loadSessionRecap(recapCtx, recapCancel, api, id, openGen)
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
	// 手动刷新代表用户明确要求最新数据：不跳过刚安装过的会话。
	c.invalidateFreshInstall()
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

// loadPreview runs off the UI thread. Closing the view cancels the request.
func (c *Controller) loadPreview(ctx context.Context, sessionID, fileID string) views.Preview {
	c.mu.Lock()
	api := c.api
	c.mu.Unlock()
	if api == nil {
		return views.Preview{Notice: "服务未连接，暂时无法预览"}
	}
	ctx, cancel := context.WithTimeout(ctx, c.opts.RequestTimeout)
	defer cancel()
	p, err := api.FilePreview(ctx, sessionID, fileID)
	switch {
	case errors.Is(err, client.ErrNotFound):
		return views.Preview{Notice: "文件不存在或已移除"}
	case err != nil:
		return views.Preview{Notice: "暂时无法读取文件"}
	case p.Binary:
		if p.Name == "" {
			return views.Preview{Notice: "此文件格式暂不支持文本预览"}
		}
		return views.Preview{File: &views.DocumentFile{Session: sessionID, ID: fileID, Name: p.Name, Size: p.Size}}
	case p.Truncated:
		return views.Preview{Text: p.Content, Notice: "文件较大，仅显示部分内容"}
	case p.Content == "":
		return views.Preview{Notice: "文件为空"}
	default:
		return views.Preview{Text: p.Content}
	}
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
