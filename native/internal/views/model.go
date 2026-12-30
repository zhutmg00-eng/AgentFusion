// Package views 是 AgentFusion 的原生工作台视图（MYGO_SCREENS §1–§2）。
//
// 依赖方向（DEV_CONVENTIONS §2.2）：视图 → 组件；视图只吃本文件里的纯 Go 数据模型与
// 信号，不 import internal/{host,client,state,protocol}，也不做网络、文件或进程 I/O。
// 所有更新方法都在主线程调用（事件处理器、ui.Context.Post 回投、入口的装配代码）。
package views

import (
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"
)

// Model 是工作台的纯数据模型与信号集合。
//
// 所有信号在主线程读写；更新方法都在主线程调用。视图只读取它们，绝不就地改写
// 切片（快照整体替换），这样 ui.List 才能按稳定键只重建变化的行。
type Model struct {
	jumpToMessage func(int) bool
	// Projects 是可选项目；ProjectID 是当前筛选（"" 表示全部项目）。
	Projects  *ui.Signal[[]Project]
	ProjectID *ui.Signal[string]
	// Sessions 是最近会话；Selected 是当前会话 ID（"" 表示没有选中，进入新任务面板）。
	Sessions *ui.Signal[[]SessionSummary]
	Selected *ui.Signal[string]
	// Detail 是当前会话的快照；没有选中或还没拉到时为 nil。
	Detail *ui.Signal[*SessionDetail]
	// Conn 是服务连接状态；ModelReady 为假表示模型未配置（可读历史，不能发起任务）。
	Conn       *ui.Signal[ConnectionState]
	ModelReady *ui.Signal[bool]
	// Draft 是输入框绑定的当前草稿文本；按会话保存的值在 Drafts 里。
	Draft  *ui.Signal[string]
	Drafts *Draft
	// 长粘贴独立于输入框，切换任务时和正文一起保存。
	Markdown       *ui.Signal[string]
	markdownDrafts *Draft
	// Effort 是本轮思考强度。
	Effort *ui.Signal[Effort]
	// ReadOnly 是当前目标（当前会话或新对话）在输入盒菜单中的只读选择（"" / "turn" / "session"）；
	// 按目标隔离在 readOnlyBy 中，避免把会话 A 的选择带入会话 B，也避免失败重试丢失选择。
	ReadOnly   *ui.Signal[string]
	readOnlyBy map[string]string
	// Inspector 是检查器标签页下标（ui.Tabs 要求 *ui.Signal[int]）；
	// InspectorOpen 是窄屏下检查器抽屉的开关。
	Inspector     *ui.Signal[int]
	InspectorOpen *ui.Signal[bool]
	// Live 是最后一条流式正文。
	Live *ui.Signal[Live]
	// Artifacts 是产物页的模型（首页分组 / 项目分页 / 筛选）；导航入口见 artifacts.go。
	Artifacts *ArtifactsModel
	// ArtifactPreview / ArtifactPreviewOpen 是产物预览对话框的模型（支持版本切换与来源会话跳转，BUG-04）。
	ArtifactPreview     *ui.Signal[*ArtifactPreviewState]
	ArtifactPreviewOpen *ui.Signal[bool]
	// Page 是中栏当前显示的页面：对话 / 审阅队列 / 产物（首页或某个项目）。
	Page *ui.Signal[Page]
	// Recap 是当前会话进入时拉到的回顾（nil = 没有可展示的回顾）；
	// RecapLoading 只在进入会话后的首次读取期间为真。
	Recap        *ui.Signal[*Recap]
	RecapLoading *ui.Signal[bool]
	// ReflectionCandidates 是待确认的复盘候选（设置开启复盘时由入口填入）。
	ReflectionCandidates *ui.Signal[[]ReflectionCandidate]
	// RecapDismissed 记录已经收起过的回顾 ID：同一份回顾切回会话时不重复展开。
	recapDismissed map[string]bool
	// projectUnavailableDismissed 是用户已收起的不可用项目目录路径（非阻塞提示，路径变了再出现）。
	// Signal 而非普通字段：横幅的 ui.Show 条件读它，收起后要立即重绘。
	projectUnavailableDismissed *ui.Signal[string]

	// New task form state (when Selected == ""). Prompt reuses Draft/NewTaskKey.
	Presets           *ui.Signal[[]PresetOption]
	NewTaskPreset     *ui.Signal[string]
	NewTaskProjectID  *ui.Signal[string]
	NewTaskTitle      *ui.Signal[string]
	NewTaskInputs     *ui.Signal[[]Attachment]
	NewTaskError      *ui.Signal[string]
	NewTaskSubmitting *ui.Signal[bool]

	// Settings v1 state. SettingsAPIKey is write-only: always blank on open,
	// cleared only after server confirmation, never populated from server.
	SettingsOpen        *ui.Signal[bool]
	SettingsSection     *ui.Signal[SettingsSection]
	Settings            *ui.Signal[SettingsState]
	SettingsAPIKey      *ui.Signal[string]
	SettingsProvider    *ui.Signal[string]
	SettingsGatewayURL  *ui.Signal[string]
	SettingsManualModel *ui.Signal[string]
	// Aux model settings form inputs (BUG-05)
	SettingsAuxModel                              *ui.Signal[string]
	SettingsAuxRecap                              *ui.Signal[bool]
	SettingsAuxReflection                         *ui.Signal[bool]
	SettingsAuxIdleMinutes                        *ui.Signal[string]
	SettingsAuxDisplayHours                       *ui.Signal[string]
	SettingsAuxMoneyLimit                         *ui.Signal[string]
	SettingsAuxPriceInput, SettingsAuxPriceOutput *ui.Signal[string]

	// Settings section inputs (pure user input; never populated from server state).
	SettingsMemorySearch      *ui.Signal[string] // memory search box
	SettingsMemoryDraft       *ui.Signal[string] // new memory entry textarea
	SettingsMemoryEditID      *ui.Signal[string] // memory entry being edited ("" = none)
	SettingsMemoryEditBody    *ui.Signal[string] // edit textarea
	SettingsMCPName           *ui.Signal[string] // add-MCP-server name input
	SettingsMCPCommand        *ui.Signal[string] // add-MCP-server command input
	SettingsMCPArgs           *ui.Signal[string] // add-MCP-server args input (space-separated)
	SettingsPluginDir         *ui.Signal[string] // install-plugin source dir input
	SettingsMemoryPinDraft    *ui.Signal[bool]   // new-entry pinned toggle
	SettingsAutomationConfirm *ui.Signal[bool]   // emergency-stop confirmation

	// Session action dialogs and inline feedback.
	SessionNotice         *ui.Signal[string]
	SessionError          *ui.Signal[string]
	DeleteConfirmOpen     *ui.Signal[bool]
	RenameDialogOpen      *ui.Signal[bool]
	RenameDraft           *ui.Signal[string]
	ApprovalAlwaysConfirm *ui.Signal[*Approval]
	ExitConfirmOpen       *ui.Signal[bool]

	// details 缓存各会话最近一次快照，切换会话时先显示缓存，再由调用方刷新。
	details map[string]*SessionDetail
}

// NewModel 创建空模型：没有会话、连接中、模型未就绪。
func NewModel() *Model {
	return newModelWithEffort(EffortMedium)
}

// NewModelWithEffort 创建初始思考强度为 e 的模型（用于载入偏好）。
// 和 NewModel 一样是纯构造：直接以初值建信号，不在视图体里写任何信号。
func NewModelWithEffort(e Effort) *Model {
	return newModelWithEffort(e)
}

func newModelWithEffort(e Effort) *Model {
	return &Model{
		Projects:                    ui.NewSignalFunc[[]Project](nil, slices.Equal[[]Project]),
		ProjectID:                   ui.NewSignal(""),
		Sessions:                    ui.NewSignalFunc[[]SessionSummary](nil, slices.Equal[[]SessionSummary]),
		Selected:                    ui.NewSignal(""),
		Detail:                      ui.NewSignal[*SessionDetail](nil),
		Conn:                        ui.NewSignal(ConnStarting),
		ModelReady:                  ui.NewSignal(false),
		Draft:                       ui.NewSignal(""),
		projectUnavailableDismissed: ui.NewSignal(""),
		Drafts:                      NewDraft(),
		Markdown:                    ui.NewSignal(""),
		markdownDrafts:              NewDraft(),
		Effort:                      ui.NewSignal(e),
		ReadOnly:                    ui.NewSignal(""),
		readOnlyBy:                  map[string]string{},
		Inspector:                   ui.NewSignal(int(InspectorFiles)),
		InspectorOpen:               ui.NewSignal(false),
		Live:                        ui.NewSignal(Live{}),
		Presets:                     ui.NewSignalFunc[[]PresetOption](defaultPresetOptions(), slices.Equal[[]PresetOption]),
		// BUG-12：新对话默认不隐式携带旧 preset（空串走服务端自然对话 promptless 路径）。
		NewTaskPreset:           ui.NewSignal(""),
		NewTaskProjectID:        ui.NewSignal(inheritProject),
		NewTaskTitle:            ui.NewSignal(""),
		NewTaskInputs:           ui.NewSignalFunc[[]Attachment](nil, slices.Equal[[]Attachment]),
		NewTaskError:            ui.NewSignal(""),
		NewTaskSubmitting:       ui.NewSignal(false),
		SettingsOpen:            ui.NewSignal(false),
		SettingsSection:         ui.NewSignal(SettingsModel),
		Settings:                ui.NewSignalFunc(SettingsState{ApprovalMode: "smart", AuxRecapEnabled: true, AuxIdleMinutes: 10, AuxDisplayHours: 72}, settingsStateEqual),
		SettingsAPIKey:          ui.NewSignal(""),
		SettingsProvider:        ui.NewSignal("custom"),
		SettingsGatewayURL:      ui.NewSignal(""),
		SettingsManualModel:     ui.NewSignal(""),
		SettingsAuxModel:        ui.NewSignal(""),
		SettingsAuxRecap:        ui.NewSignal(true),
		SettingsAuxReflection:   ui.NewSignal(false),
		SettingsAuxIdleMinutes:  ui.NewSignal("10"),
		SettingsAuxDisplayHours: ui.NewSignal("72"),
		SettingsAuxMoneyLimit:   ui.NewSignal(""),
		SettingsAuxPriceInput:   ui.NewSignal(""), SettingsAuxPriceOutput: ui.NewSignal(""),
		SettingsMemorySearch:      ui.NewSignal(""),
		SettingsMemoryDraft:       ui.NewSignal(""),
		SettingsMemoryEditID:      ui.NewSignal(""),
		SettingsMemoryEditBody:    ui.NewSignal(""),
		SettingsMCPName:           ui.NewSignal(""),
		SettingsMCPCommand:        ui.NewSignal(""),
		SettingsMCPArgs:           ui.NewSignal(""),
		SettingsPluginDir:         ui.NewSignal(""),
		SettingsMemoryPinDraft:    ui.NewSignal(false),
		SettingsAutomationConfirm: ui.NewSignal(false),
		SessionNotice:             ui.NewSignal(""),
		SessionError:              ui.NewSignal(""),
		DeleteConfirmOpen:         ui.NewSignal(false),
		RenameDialogOpen:          ui.NewSignal(false),
		RenameDraft:               ui.NewSignal(""),
		ApprovalAlwaysConfirm:     ui.NewSignal[*Approval](nil),
		ExitConfirmOpen:           ui.NewSignal(false),
		Artifacts:                 NewArtifactsModel(),
		ArtifactPreview:           ui.NewSignal[*ArtifactPreviewState](nil),
		ArtifactPreviewOpen:       ui.NewSignal(false),
		Page:                      ui.NewSignal(PageConversation),
		Recap:                     ui.NewSignal[*Recap](nil),
		RecapLoading:              ui.NewSignal(false),
		ReflectionCandidates:      ui.NewSignalFunc[[]ReflectionCandidate](nil, reflectionCandidatesEqual),
		recapDismissed:            map[string]bool{},
		details:                   map[string]*SessionDetail{},
	}
}

// SetProjects 换入项目列表。
func (m *Model) SetProjects(ps []Project) { m.Projects.Set(slices.Clone(ps)) }

// SelectProject 切换项目筛选（"" 表示全部项目）。筛选只影响列表显示，不重发请求。
func (m *Model) SelectProject(id string) { m.ProjectID.Set(id) }

// SetSessions 换入最近会话列表。
func (m *Model) SetSessions(ss []SessionSummary) { m.Sessions.Set(slices.Clone(ss)) }

// SetDetail 换入一个会话快照：缓存它，并在它是当前会话时显示出来。
func (m *Model) SetDetail(d *SessionDetail) {
	if d == nil {
		return
	}
	m.details[d.ID] = d
	if m.Selected.Peek() == d.ID {
		m.Detail.Set(d)
		m.syncReadOnlyFromServer(d)
	}
}

// syncReadOnlyFromServer 让当前会话输入盒的只读下拉与服务端生效策略保持一致：
// - 服务端为 "session" / "preset" 时下拉回显 "session"（上层更严格策略优先）；
// - 服务端关闭会话只读（""）时，仅在本地不是尚未提交的 "turn" 选择时收敛回 ""。
func (m *Model) syncReadOnlyFromServer(d *SessionDetail) {
	if d == nil {
		return
	}
	switch strings.TrimSpace(d.ReadOnly) {
	case "preset", "session":
		m.readOnlyBy[d.ID] = "session"
		if m.ReadOnly.Peek() != "session" {
			m.ReadOnly.Set("session")
		}
	case "turn":
		// 服务端正在执行本轮只读：保持当前选择，等回合完成后由服务端收敛。
	default:
		cur := m.ReadOnly.Peek()
		if cur == "session" {
			delete(m.readOnlyBy, d.ID)
			m.ReadOnly.Set("")
		}
	}
}

// SetReadOnlyScope 更新当前目标（当前会话或新对话）的只读选择，并按目标隔离存储。
func (m *Model) SetReadOnlyScope(wire string) {
	key := draftKey(m.Selected.Peek())
	clean := ReadOnlyScopeOf(wire).String()
	if clean == "" {
		delete(m.readOnlyBy, key)
	} else {
		m.readOnlyBy[key] = clean
	}
	if m.ReadOnly.Peek() != clean {
		m.ReadOnly.Set(clean)
	}
}

// ClearTurnReadOnly 在服务端确认受理一条「本轮只读」消息后清除该会话的一次性选择；
// 失败重试时不调用，因此重试不会丢失本轮只读。「会话只读」不受影响。
func (m *Model) ClearTurnReadOnly(sessionID string) {
	key := draftKey(sessionID)
	if m.readOnlyBy[key] == "turn" {
		delete(m.readOnlyBy, key)
	}
	if draftKey(m.Selected.Peek()) == key && m.ReadOnly.Peek() == "turn" {
		m.ReadOnly.Set("")
	}
}

// SetDetails 换入多个会话快照。
func (m *Model) SetDetails(ds ...*SessionDetail) {
	for _, d := range ds {
		m.SetDetail(d)
	}
}

// SelectSession 切换当前会话：保存当前草稿、换入目标会话的草稿，
// 并在模型已有目标快照时切换 Detail。返回是否真的切换了。
//
// 视图的点击直接调用它，再由 Actions.OnSelectSession 通知入口去拉最新快照；
// 切换本身不发请求、不清空任何草稿。
func (m *Model) SelectSession(id string) bool {
	cur := m.Selected.Peek()
	if cur == id {
		return false
	}
	m.Drafts.Set(draftKey(cur), m.Draft.Peek())
	m.markdownDrafts.Set(draftKey(cur), m.Markdown.Peek())
	if ro := m.ReadOnly.Peek(); ro == "" {
		delete(m.readOnlyBy, draftKey(cur))
	} else {
		m.readOnlyBy[draftKey(cur)] = ro
	}
	m.Selected.Set(id)
	m.Draft.Set(m.Drafts.Get(draftKey(id)))
	m.Markdown.Set(m.markdownDrafts.Get(draftKey(id)))
	nextRO := m.readOnlyBy[draftKey(id)]
	if id != "" {
		if d, ok := m.details[id]; ok && (d.ReadOnly == "session" || d.ReadOnly == "preset") {
			nextRO = "session"
			m.readOnlyBy[id] = "session"
		} else if nextRO == "session" {
			// 目标会话本地缓存过 session，但服务端详情尚未确认时以实际详情为准（切回来不误带）。
			if d, ok := m.details[id]; ok && d.ReadOnly == "" {
				nextRO = ""
				delete(m.readOnlyBy, id)
			}
		}
	}
	m.ReadOnly.Set(nextRO)
	m.SessionNotice.Set("")
	m.SessionError.Set("")
	m.DeleteConfirmOpen.Set(false)
	m.RenameDialogOpen.Set(false)
	// 回顾属于上一个会话：切换时先清掉，入口拉到新会话的回顾后再填入。
	m.Recap.Set(nil)
	m.RecapLoading.Set(false)
	if d, ok := m.details[id]; ok {
		m.Detail.Set(d)
	} else {
		m.Detail.Set(nil)
	}
	return true
}

// ForgetSession removes cached detail and draft for a deleted session.
func (m *Model) ForgetSession(id string) {
	delete(m.details, id)
	delete(m.readOnlyBy, id)
	m.Drafts.Clear(id)
	m.markdownDrafts.Clear(id)
	if m.Selected.Peek() == id {
		m.Selected.Set("")
		m.Detail.Set(nil)
		m.Draft.Set(m.Drafts.Get(NewTaskKey))
		m.Markdown.Set(m.markdownDrafts.Get(NewTaskKey))
		m.ReadOnly.Set(m.readOnlyBy[NewTaskKey])
	}
}

// SetPresets installs task mode presets fetched from GET /api/presets.
// BUG-12：不再把空的 NewTaskPreset 回填为默认旧 preset（如 "collaborate"），
// 确保新对话默认省略 preset 走自然对话 promptless 路径；仅当用户显式选了无效非空 preset 时清回空串。
func (m *Model) SetPresets(ps []PresetOption, defaultKey string) {
	_ = defaultKey
	if len(ps) > 0 {
		m.Presets.Set(slices.Clone(ps))
	}
	cur := m.NewTaskPreset.Peek()
	if cur == "" {
		return
	}
	for _, p := range ps {
		if p.Key == cur {
			return
		}
	}
	m.NewTaskPreset.Set("")
}

// AddAttachment validates and appends an attachment to the new-task form.
// On error it writes the message to NewTaskError and returns the error.
func (m *Model) AddAttachment(name string, data []byte) error {
	cur := m.NewTaskInputs.Peek()
	if len(cur) >= MaxAttachments {
		err := errTooManyAttachments
		m.NewTaskError.Set(err.Error())
		return err
	}
	att, err := ValidateAttachment(name, data)
	if err != nil {
		m.NewTaskError.Set(err.Error())
		return err
	}
	next := append(slices.Clone(cur), att)
	m.NewTaskInputs.Set(next)
	m.NewTaskError.Set("")
	return nil
}

// RemoveAttachment removes the attachment at idx from the new-task form.
func (m *Model) RemoveAttachment(idx int) {
	cur := m.NewTaskInputs.Peek()
	if idx < 0 || idx >= len(cur) {
		return
	}
	next := slices.Delete(slices.Clone(cur), idx, idx+1)
	m.NewTaskInputs.Set(next)
	m.NewTaskError.Set("")
}

// ClearNewTaskForm resets prompt, title, attachments and errors after a
// confirmed session creation.
func (m *Model) ClearNewTaskForm() {
	m.NewTaskProjectID.Set(inheritProject)
	m.Drafts.Clear(NewTaskKey)
	m.markdownDrafts.Clear(NewTaskKey)
	delete(m.readOnlyBy, NewTaskKey)
	if m.Selected.Peek() == "" {
		m.Draft.Set("")
		m.Markdown.Set("")
		m.ReadOnly.Set("")
	}
	m.NewTaskTitle.Set("")
	m.NewTaskInputs.Set(nil)
	m.NewTaskError.Set("")
	m.NewTaskSubmitting.Set(false)
}

// OpenSettings opens the Settings dialog on the requested section and resets
// the write-only API key field to blank.
func (m *Model) OpenSettings(sec SettingsSection) {
	m.SettingsAPIKey.Set("")
	m.SettingsMemoryEditID.Set("")
	m.SettingsSection.Set(sec)
	m.SettingsOpen.Set(true)
}

// CloseSettings closes the Settings dialog and clears any transient API key input.
func (m *Model) CloseSettings() {
	m.SettingsAPIKey.Set("")
	m.SettingsMemoryEditID.Set("")
	m.SettingsAutomationConfirm.Set(false)
	m.SettingsOpen.Set(false)
}

// SetSettings updates the authoritative settings snapshot. It never populates
// SettingsAPIKey (which is write-only).
func (m *Model) SetSettings(st SettingsState, syncForm bool) {
	m.Settings.Set(st)
	if syncForm {
		if st.Provider != "" {
			m.SettingsProvider.Set(st.Provider)
		}
		m.SettingsGatewayURL.Set(st.GatewayURL)
		m.SettingsAuxModel.Set(st.AuxModel)
		m.SettingsAuxRecap.Set(st.AuxRecapEnabled)
		m.SettingsAuxReflection.Set(st.AuxReflectionEnabled)
		if st.AuxIdleMinutes > 0 {
			m.SettingsAuxIdleMinutes.Set(itoa(st.AuxIdleMinutes))
		} else {
			m.SettingsAuxIdleMinutes.Set("10")
		}
		if st.AuxDisplayHours > 0 {
			m.SettingsAuxDisplayHours.Set(itoa(st.AuxDisplayHours))
		} else {
			m.SettingsAuxDisplayHours.Set("72")
		}
		m.SettingsAuxMoneyLimit.Set(st.AuxMoneyLimit)
		m.SettingsAuxPriceInput.Set(st.AuxPriceInput)
		m.SettingsAuxPriceOutput.Set(st.AuxPriceOutput)
	}
}

// draftKey 把会话 ID 映射成草稿键；空 ID 是新任务。
func draftKey(id string) string {
	if id == "" {
		return NewTaskKey
	}
	return id
}

// SetConn 更新连接状态。
func (m *Model) SetConn(c ConnectionState) { m.Conn.Set(c) }

// SetModelReady 更新模型是否已配置。
func (m *Model) SetModelReady(v bool) { m.ModelReady.Set(v) }

// SetDraft 写入当前草稿，并按当前会话保存（切会话再切回来不丢）。
func (m *Model) SetDraft(text string) {
	m.Draft.Set(text)
	m.Drafts.Set(draftKey(m.Selected.Peek()), text)
}

// ClearDraft 清空当前草稿。只在服务端受理成功之后调用。
func (m *Model) ClearDraft() {
	m.Draft.Set("")
	m.Markdown.Set("")
	m.Drafts.Clear(draftKey(m.Selected.Peek()))
	m.markdownDrafts.Clear(draftKey(m.Selected.Peek()))
}

// SetEffort 设置本轮思考强度。
func (m *Model) SetEffort(e Effort) { m.Effort.Set(e) }

// SetTab 切换检查器标签页。
func (m *Model) SetTab(t InspectorTab) { m.Inspector.Set(int(t)) }

// Tab 读取当前检查器标签页。
func (m *Model) Tab() InspectorTab { return InspectorTab(m.Inspector.Peek()) }

// SetInspectorOpen 开关窄屏检查器抽屉。
func (m *Model) SetInspectorOpen(open bool) { m.InspectorOpen.Set(open) }

// ToggleInspector 翻转窄屏检查器抽屉。
func (m *Model) ToggleInspector() { m.InspectorOpen.Set(!m.InspectorOpen.Peek()) }

// Current 返回当前会话快照的只读副本指针（不用于改写），没有会话时为 nil。
func (m *Model) Current() *SessionDetail { return m.Detail.Peek() }

// TrimmedDraft 是去掉首尾空白的当前草稿，用来判断能否提交。
// TrimmedDraft 返回去掉首尾空白的草稿。用 Get 而非 Peek：它会在渲染条件里被读取
// （回顾卡按「草稿是否为空」切换按钮组），需要建立对 Draft 的依赖追踪。
func (m *Model) TrimmedDraft() string { return strings.TrimSpace(m.Draft.Get()) }
