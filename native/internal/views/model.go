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
	// AF01 / AF02: 按会话隔离的图片草稿与 `@` 材料引用草稿。
	DraftImages    *ui.Signal[[]DraftImage]
	draftImages    map[string][]DraftImage
	DraftRefs      *ui.Signal[[]DraftReference]
	draftRefs      map[string][]DraftReference
	ImageLightbox  *ui.Signal[*ImageLightbox]
	VisionChoice   *ui.Signal[*VisionChoiceState]
	StaleRefChoice *ui.Signal[*StaleRefNotice]
	DiffPreview    *ui.Signal[*DiffPreviewState]
	// Effort 是本轮思考强度。
	Effort *ui.Signal[Effort]
	// Inspector 是检查器标签页下标（ui.Tabs 要求 *ui.Signal[int]）；
	// InspectorOpen 是窄屏下检查器抽屉的开关。
	Inspector     *ui.Signal[int]
	InspectorOpen *ui.Signal[bool]
	// Live 是最后一条流式正文；LiveThinking 是当前流式思考块（独立信号，避免每吐字重建列表行）；
	// LiveActivity 是当前运行回合的实时阶段与耗时。
	Live         *ui.Signal[Live]
	LiveThinking *ui.Signal[Live]
	LiveActivity *ui.Signal[LiveActivity]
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
	// Local UI attempt ID only (never a server capability).
	AdmissionAttempt *ui.Signal[string]
	AdmissionTarget  *ui.Signal[string]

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
	SettingsReviewer                              *ui.Signal[string]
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

	// 工作台就地反馈（中栏顶部，非阻塞）：覆盖不是会话表单自身的操作结果——
	// 添加项目（已添加 / 已存在 / 嵌套说明）、新对话里切换默认模型的失败原因等。
	// 空串都不显示；与 SessionNotice/SessionError 同一套反馈条。
	WorkbenchNotice *ui.Signal[string]
	WorkbenchError  *ui.Signal[string]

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
		DraftImages:                 ui.NewSignalFunc[[]DraftImage](nil, draftImagesEqual),
		draftImages:                 map[string][]DraftImage{},
		DraftRefs:                   ui.NewSignalFunc[[]DraftReference](nil, slices.Equal[[]DraftReference]),
		draftRefs:                   map[string][]DraftReference{},
		ImageLightbox:               ui.NewSignal[*ImageLightbox](nil),
		VisionChoice:                ui.NewSignal[*VisionChoiceState](nil),
		StaleRefChoice:              ui.NewSignal[*StaleRefNotice](nil),
		DiffPreview:                 ui.NewSignal[*DiffPreviewState](nil),
		Effort:                      ui.NewSignal(e),
		Inspector:                   ui.NewSignal(int(InspectorFiles)),
		InspectorOpen:               ui.NewSignal(false),
		Live:                        ui.NewSignal(Live{}),
		LiveThinking:                ui.NewSignal(Live{}),
		LiveActivity:                ui.NewSignal(LiveActivity{}),
		Presets:                     ui.NewSignalFunc[[]PresetOption](defaultPresetOptions(), slices.Equal[[]PresetOption]),
		// BUG-12：新对话默认不隐式携带旧 preset（空串走服务端自然对话 promptless 路径）。
		NewTaskPreset:     ui.NewSignal(""),
		NewTaskProjectID:  ui.NewSignal(inheritProject),
		NewTaskTitle:      ui.NewSignal(""),
		NewTaskInputs:     ui.NewSignalFunc[[]Attachment](nil, slices.Equal[[]Attachment]),
		NewTaskError:      ui.NewSignal(""),
		NewTaskSubmitting: ui.NewSignal(false),
		AdmissionAttempt:  ui.NewSignal(""), AdmissionTarget: ui.NewSignal(""),
		SettingsOpen:            ui.NewSignal(false),
		SettingsSection:         ui.NewSignal(SettingsModel),
		Settings:                ui.NewSignalFunc(SettingsState{ApprovalMode: "assist", AuxRecapEnabled: true, AuxIdleMinutes: 10, AuxDisplayHours: 72}, settingsStateEqual),
		SettingsAPIKey:          ui.NewSignal(""),
		SettingsProvider:        ui.NewSignal("custom"),
		SettingsGatewayURL:      ui.NewSignal(""),
		SettingsManualModel:     ui.NewSignal(""),
		SettingsAuxModel:        ui.NewSignal(""),
		SettingsReviewer:        ui.NewSignal(""),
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
		WorkbenchNotice:           ui.NewSignal(""),
		WorkbenchError:            ui.NewSignal(""),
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

// SetWorkbenchNotice 设置工作台操作的中性反馈（空串隐藏反馈条），并清掉失败提示。
func (m *Model) SetWorkbenchNotice(text string) {
	m.WorkbenchError.Set("")
	m.WorkbenchNotice.Set(text)
}

// SetWorkbenchError 设置工作台操作的失败原因（空串隐藏反馈条），并清掉中性反馈。
func (m *Model) SetWorkbenchError(text string) {
	m.WorkbenchNotice.Set("")
	m.WorkbenchError.Set(text)
}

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
		m.syncLiveThinking(d)
	}
}

// SetLiveThinking 更新流式思考块的实时文本信号（只在主线程调用）。
func (m *Model) SetLiveThinking(blockID, text string) {
	cur := m.LiveThinking.Peek()
	if cur.BlockID == blockID && cur.Text == text && !cur.Done {
		return
	}
	m.LiveThinking.Set(Live{BlockID: blockID, Text: text})
}

// SetLiveActivity 更新当前运行回合的实时阶段与耗时信号（只在主线程调用）。
func (m *Model) SetLiveActivity(a LiveActivity) {
	if m.LiveActivity.Peek() == a {
		return
	}
	m.LiveActivity.Set(a)
}

func (m *Model) syncLiveThinking(d *SessionDetail) {
	if d != nil {
		for i := len(d.Blocks) - 1; i >= 0; i-- {
			b := d.Blocks[i]
			if b.Kind == KindThinking && b.Status == StatusStreaming {
				m.SetLiveThinking(b.ID, b.Body)
				return
			}
		}
	}
	if cur := m.LiveThinking.Peek(); cur.BlockID != "" || cur.Text != "" || !cur.Done {
		m.LiveThinking.Set(Live{Done: true})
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
	m.draftImages[draftKey(cur)] = slices.Clone(m.DraftImages.Peek())
	m.draftRefs[draftKey(cur)] = slices.Clone(m.DraftRefs.Peek())
	m.Selected.Set(id)
	m.Draft.Set(m.Drafts.Get(draftKey(id)))
	m.Markdown.Set(m.markdownDrafts.Get(draftKey(id)))
	m.DraftImages.Set(slices.Clone(m.draftImages[draftKey(id)]))
	m.DraftRefs.Set(slices.Clone(m.draftRefs[draftKey(id)]))
	m.VisionChoice.Set(nil)
	m.StaleRefChoice.Set(nil)
	m.DiffPreview.Set(nil)
	m.SessionNotice.Set("")
	m.SessionError.Set("")
	m.DeleteConfirmOpen.Set(false)
	m.RenameDialogOpen.Set(false)
	// 回顾属于上一个会话：切换时先清掉，入口拉到新会话的回顾后再填入。
	m.Recap.Set(nil)
	m.RecapLoading.Set(false)
	if d, ok := m.details[id]; ok {
		m.Detail.Set(d)
		m.syncLiveThinking(d)
	} else {
		m.Detail.Set(nil)
		m.syncLiveThinking(nil)
	}
	if cur := m.LiveActivity.Peek(); cur.SessionID != id {
		m.LiveActivity.Set(LiveActivity{})
	}
	return true
}

// ForgetSession removes cached detail and draft for a deleted session.
func (m *Model) ForgetSession(id string) {
	delete(m.details, id)
	m.Drafts.Clear(id)
	m.markdownDrafts.Clear(id)
	delete(m.draftImages, id)
	delete(m.draftRefs, id)
	if m.Selected.Peek() == id {
		m.Selected.Set("")
		m.Detail.Set(nil)
		m.syncLiveThinking(nil)
		m.LiveActivity.Set(LiveActivity{})
		m.Draft.Set(m.Drafts.Get(NewTaskKey))
		m.Markdown.Set(m.markdownDrafts.Get(NewTaskKey))
		m.DraftImages.Set(slices.Clone(m.draftImages[NewTaskKey]))
		m.DraftRefs.Set(slices.Clone(m.draftRefs[NewTaskKey]))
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
	delete(m.draftImages, NewTaskKey)
	delete(m.draftRefs, NewTaskKey)
	if m.Selected.Peek() == "" {
		m.Draft.Set("")
		m.Markdown.Set("")
		m.DraftImages.Set(nil)
		m.DraftRefs.Set(nil)
	}
	m.NewTaskTitle.Set("")
	m.NewTaskInputs.Set(nil)
	m.NewTaskError.Set("")
	m.NewTaskSubmitting.Set(false)
	m.VisionChoice.Set(nil)
	m.StaleRefChoice.Set(nil)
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
		m.SettingsReviewer.Set(st.ApprovalReviewerSetting)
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
	key := draftKey(m.Selected.Peek())
	m.Draft.Set("")
	m.Markdown.Set("")
	m.DraftImages.Set(nil)
	m.DraftRefs.Set(nil)
	m.Drafts.Clear(key)
	m.markdownDrafts.Clear(key)
	delete(m.draftImages, key)
	delete(m.draftRefs, key)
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
