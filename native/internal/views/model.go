// Package views 是 AgentFusion 的原生工作台视图（MYGO_SCREENS §1–§2）。
//
// 依赖方向（DEV_CONVENTIONS §2.2）：视图 → 组件；视图只吃本文件里的纯 Go 数据模型与
// 信号，不 import internal/{host,client,state,protocol}，也不做网络、文件或进程 I/O。
// 所有更新方法都在主线程调用（事件处理器、ui.Context.Post 回投、入口的装配代码）。
package views

import (
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/components"
)

// Project 是一个可协作的项目。项目管理弹层（选目录、激活、解绑）在 W2 接线，
// 这里只呈现筛选与显示名。
type Project struct {
	ID   string
	Name string
	Path string
}

// TaskState 是会话（任务）的状态。
//
// 「等待审批」不单列成状态：它是任务上的提示（MYGO_SCREENS §1），服务端状态机里
// 没有对应的会话状态。运行中且有待裁决请求时，由 SessionDetail.StatusLabel 把文字
// 显示成「等待审批」，状态本身仍是 StateRunning。
type TaskState int

const (
	// StateRunning 是执行中（含等待审批）。
	StateRunning TaskState = iota
	// StateStopped 是用户停止，草稿与已有内容保留。
	StateStopped
	// StateNeedsAttention 是服务端拒绝、工具失败或回合中断等需要处理的情况。
	StateNeedsAttention
	// StateReady 是已有交付物，等待用户验收。
	StateReady
	// StateAccepted 是已验收，交付物保留。
	StateAccepted
	// StateIdle 是服务端 idle（01-natural-dialog.md §03）：成功的普通问答与多步执行
	// 完成后回到的中性状态——保留在最近会话、可直接继续输入，不进待验收。
	// 列表层无法区分它与用户主动停止（服务端同为 idle）；详情层由入口用最后回合
	// 是否中止把「已停止」区分出来。追加在枚举末尾，避免重排既有状态的值。
	StateIdle
)

// Label 是给用户看的状态文字。状态永远同时给出文字，颜色只是辅助。
func (s TaskState) Label() string {
	switch s {
	case StateRunning:
		return "执行中"
	case StateStopped:
		return "已停止"
	case StateNeedsAttention:
		return "需要处理"
	case StateReady:
		return "待验收"
	case StateAccepted:
		return "已验收"
	case StateIdle:
		return "可继续输入"
	default:
		return "未知状态"
	}
}

// Tone 是状态的六态语义（docs/DESIGN_TOKENS.md §状态语义）：
// 执行中=运行中（蓝），待验收=待验收（青），已验收=完成（绿），需要处理=失败（红），
// 已停止 / idle=未开始（灰虚线环）。「等待审批」不是独立状态，由 SessionDetail.StatusTone 叠加为琥珀。
func (s TaskState) Tone() components.Tone {
	switch s {
	case StateRunning:
		return components.ToneRunning
	case StateReady:
		return components.ToneReview
	case StateAccepted:
		return components.ToneDone
	case StateNeedsAttention:
		return components.ToneFailed
	default:
		return components.TonePending
	}
}

// BlockKind 是消息块种类：正文、思考、工具、子代理与审批分开建模（MYGO_SCREENS §3）。
type BlockKind int

const (
	// KindText 是用户要求或模型正文，完成态用 markdown.View 显示。
	KindText BlockKind = iota
	// KindThinking 是可收起的思考过程。
	KindThinking
	// KindTool 是一次工具调用：Title 是工具名，Target 是参数摘要。
	KindTool
	// KindSubagent 是一个子代理运行：Title 是子代理名，Model 是它的模型。
	KindSubagent
	// KindApproval 是历史里的审批记录，只读呈现，不提供任何操作按钮。
	KindApproval
)

// BlockStatus 是消息块的状态。
type BlockStatus int

const (
	// StatusPending 是已登记但还没开始。
	StatusPending BlockStatus = iota
	// StatusStreaming 是正在流式写入。
	StatusStreaming
	// StatusDone 是完成。
	StatusDone
	// StatusFailed 是失败或错误。
	StatusFailed
	// StatusStopped 是被停止或中断。
	StatusStopped
)

// Label 是给用户看的状态文字。
func (s BlockStatus) Label() string {
	switch s {
	case StatusPending:
		return "等待"
	case StatusStreaming:
		return "进行中"
	case StatusDone:
		return "已完成"
	case StatusFailed:
		return "失败"
	case StatusStopped:
		return "已停止"
	default:
		return "未知"
	}
}

// Tone 是块状态的六态语义：等待=未开始，进行中=运行中，已完成=完成，失败=失败，已停止=未开始。
func (s BlockStatus) Tone() components.Tone {
	switch s {
	case StatusStreaming:
		return components.ToneRunning
	case StatusDone:
		return components.ToneDone
	case StatusFailed:
		return components.ToneFailed
	default:
		return components.TonePending
	}
}

// Block 是一条消息块。ID 是稳定键（工具用 toolCallId，子代理用 run_id，正文用消息 ID），
// 视图按它给虚拟列表的行定键，流式正文按它拼接与封口。
type Block struct {
	// ParallelID 只由明确的 parallel 调用产生，在会话内唯一。RunID 用于匹配审批来源。
	ParallelID, RunID string
	ID                string
	Kind              BlockKind
	Status            BlockStatus
	Elapsed           time.Duration
	// Title 是工具名、子代理名或审批来源。
	Title string
	// Target 是工具参数摘要、目标文件或子代理任务。
	Target string
	// Body 是完成态正文：正文块的 Markdown，或思考/工具/子代理展开后的详情。
	// 流式正文不写在这里，见 Model.AppendChunk 与 Live。
	Body string
	// User 为真表示这是用户自己的要求（可选取复制的纯文本），假是模型正文（Markdown）。
	User bool
	// Model 是子代理或主代理使用的模型。
	Model string
	// Decision 是历史审批块的裁决结果（一次性允许 / 本会话 / 永久 / 拒绝）。
	Decision string
}

// ElapsedLabel 把耗时写成 18 ms / 1.2 s 这样的短标签。
func (b Block) ElapsedLabel() string { return elapsedLabel(b.Elapsed) }

// elapsedLabel 格式化耗时；0 表示耗时未知，不显示 0 ms。
func elapsedLabel(d time.Duration) string {
	if d <= 0 {
		return ""
	}
	if d < time.Second {
		return itoa(int(d/time.Millisecond)) + " ms"
	}
	tenths := int((d % time.Second) / (100 * time.Millisecond))
	return itoa(int(d/time.Second)) + "." + itoa(tenths) + " s"
}

// itoa 是给耗时与计数用的小整数转字符串，避免在视图里反复格式化。
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

// Approval 是一条待裁决的审批请求：来源、工具、原因、目标与可展开全文。
//
// 视图只把决定上抛（见 Actions.OnApproval），绝不在这里改写状态假装已经执行：
// 权限与生效以服务端的审计结果为准（MYGO_SCREENS §2）。
type Approval struct {
	ID       string
	Source   string // 主代理或子代理名
	Tool     string // 工具名
	Reason   string // 需要审批的原因
	Target   string // 目标文件或动作
	Detail   string // 可展开全文（参数摘要等）
	OnceOnly bool   // 前台接管等敏感操作只允许单次批准（MYGO_SCREENS §2）
	// Expires 是过期提示（服务给出的期限文字），为空表示没有期限提示。
	Expires string
}

// ApprovalDecision 是用户对一条审批请求的决定。
type ApprovalDecision int

const (
	// DecideApproveOnce 是只允许这一次。
	DecideApproveOnce ApprovalDecision = iota
	// DecideApproveSession 是本会话内允许。
	DecideApproveSession
	// DecideApproveAlways 是永久允许（正式版需要二次确认）。
	DecideApproveAlways
	// DecideDeny 是拒绝。
	DecideDeny
)

// FileRole 区分输入资料与交付物。检查器分两组列出，不混在一起。
type FileRole int

const (
	// FileInput 是输入资料。
	FileInput FileRole = iota
	// FileDeliverable 是交付物。
	FileDeliverable
)

// FileStatus 让「文件已移除」「损坏文件」与正常文件区分开。
type FileStatus int

const (
	// FileReady 是可预览的正常文件。
	FileReady FileStatus = iota
	// FileMissing 是文件已移除。
	FileMissing
	// FileBroken 是损坏文件。
	FileBroken
)

// Label 是给用户看的文件状态文字；FileReady 没有额外提示。
func (s FileStatus) Label() string {
	switch s {
	case FileMissing:
		return "已移除"
	case FileBroken:
		return "文件损坏"
	default:
		return ""
	}
}

// FileItem 是检查器列出的一个文件。
type FileItem struct {
	ID        string
	Name      string
	UpdatedAt string
	Role      FileRole
	Size      int64
	Status    FileStatus
}

// SizeLabel 是文件大小标签，未知大小返回空串（不显示成 0 B）。
func (f FileItem) SizeLabel() string {
	if f.Size <= 0 {
		return ""
	}
	switch {
	case f.Size < 1024:
		return itoa(int(f.Size)) + " B"
	case f.Size < 1024*1024:
		return itoa(int(f.Size/1024)) + " KB"
	default:
		return itoa(int(f.Size/(1024*1024))) + " MB"
	}
}

// ContextUsage 是上下文水位与用量。HasData 为假时不显示数字：
// 「尚无数据不显示为 0」（MYGO_SCREENS §2）。
type ContextUsage struct {
	HasData   bool
	Used      int // 已用 tokens
	Limit     int // 上下文上限
	Main      int // 主代理用量
	Sub       int // 子代理用量
	Compacted bool
}

// Percent 返回上下文占用的整数百分比；没有数据或上限未知时返回 -1。
func (u ContextUsage) Percent() int {
	if !u.HasData || u.Limit <= 0 {
		return -1
	}
	p := u.Used * 100 / u.Limit
	if p < 0 {
		p = 0
	}
	if p > 100 {
		p = 100
	}
	return p
}

// SessionSummary 是左栏最近会话列表的一项。
type SessionSummary struct {
	ID          string
	Title       string
	State       TaskState
	Approvals   int
	ProjectID   string
	ProjectName string
	Mode        string
	Model       string
	// ReadOnly 是服务端广播的当前只读范围（"" / "turn" / "session" / "preset"；
	// 01-natural-dialog.md §02「项目范围始终看得见」的透传，行尾标记的回显见集成 TODO）。
	ReadOnly string
	// ProjectUnavailable 是已绑定但不可用的项目目录路径（提示重新选择，不悄悄换目录）。
	ProjectUnavailable string
	// UpdatedAt 是已格式化的时间标签：模型不做时钟读取与格式化以外的 I/O。
	UpdatedAt string
}

// SessionDetail 是当前会话的快照。字段是纯数据：调用方换快照（新指针）而不是就地改它。
type SessionDetail struct {
	PendingArtifactID      string
	PendingArtifactVersion int
	ID                     string
	Title                  string
	Mode                   string
	ProjectName            string
	Model                  string
	State                  TaskState
	Blocks                 []Block
	Inputs                 []FileItem
	Deliverables           []FileItem
	Approvals              []Approval
	Usage                  ContextUsage
	UpdatedAt              string
	// ReadOnly / ProjectUnavailable 同 SessionSummary：服务端 summary 字段的透传。
	ReadOnly           string
	ProjectUnavailable string
	// Truncated 为真表示断线后部分实时内容缺失：不要拼出伪造的完整回答。
	Truncated bool
}

// Running 报告会话是否正在执行（运行中禁止重复提交）。
func (d *SessionDetail) Running() bool { return d != nil && d.State == StateRunning }

// StatusLabel 是会话头显示的状态文字：运行中且有审批待办时显示「等待审批」。
func (d *SessionDetail) StatusLabel() string {
	if d == nil {
		return ""
	}
	if d.State == StateRunning && len(d.Approvals) > 0 {
		return "等待审批"
	}
	return d.State.Label()
}

// StatusTone 是会话头状态的六态语义；运行中且有待审批时是「需要我」（琥珀），
// 与 StatusLabel 的「等待审批」同步，服务端状态本身仍是 StateRunning。
func (d *SessionDetail) StatusTone() components.Tone {
	if d == nil {
		return components.TonePending
	}
	if d.State == StateRunning && len(d.Approvals) > 0 {
		return components.ToneNeedsMe
	}
	return d.State.Tone()
}

// PendingApproval 返回第一条待裁决的请求。
func (d *SessionDetail) PendingApproval() (Approval, bool) {
	if d == nil || len(d.Approvals) == 0 {
		return Approval{}, false
	}
	return d.Approvals[0], true
}

// Files 返回某一分组的文件（输入资料或交付物）。
func (d *SessionDetail) Files(role FileRole) []FileItem {
	if d == nil {
		return nil
	}
	if role == FileInput {
		return d.Inputs
	}
	return d.Deliverables
}

// clone 复制一份快照供更新方法改写，保证 ui.Signal 看到的是新值。
func (d *SessionDetail) clone() *SessionDetail {
	if d == nil {
		return nil
	}
	n := *d
	n.Blocks = slices.Clone(d.Blocks)
	n.Inputs = slices.Clone(d.Inputs)
	n.Deliverables = slices.Clone(d.Deliverables)
	n.Approvals = slices.Clone(d.Approvals)
	return &n
}

// ConnectionState 是与私有服务（以及模型）的连接状态。健康检查的 200 不等于模型就绪，
// 所以另有 ModelReady。
type ConnectionState int

const (
	// ConnStarting 是正在连接服务。
	ConnStarting ConnectionState = iota
	// ConnOnline 是已连接。
	ConnOnline
	// ConnDegraded 是重连中：历史可读，部分实时内容可能缺失。
	ConnDegraded
	// ConnOffline 是服务不可达：禁写，提示重连，草稿保留。
	ConnOffline
)

// Label 是给用户看的连接状态文字。
func (c ConnectionState) Label() string {
	switch c {
	case ConnStarting:
		return "正在连接服务"
	case ConnOnline:
		return "已连接"
	case ConnDegraded:
		return "重连中，实时内容可能缺失"
	case ConnOffline:
		return "与服务断开连接"
	default:
		return "未知连接状态"
	}
}

// Tone 是连接状态的六态语义：已连接=完成，连接中/重连中=运行中，断开=失败。
func (c ConnectionState) Tone() components.Tone {
	switch c {
	case ConnOnline:
		return components.ToneDone
	case ConnStarting, ConnDegraded:
		return components.ToneRunning
	case ConnOffline:
		return components.ToneFailed
	default:
		return components.TonePending
	}
}

// Offline 报告当前是否不能读写服务（断线与连接中都不接受新操作）。
func (c ConnectionState) Offline() bool { return c == ConnOffline || c == ConnStarting }

// Effort 是本轮思考强度。
type Effort int

const (
	// EffortLow 是低。
	EffortLow Effort = iota
	// EffortMedium 是中。
	EffortMedium
	// EffortHigh 是高。
	EffortHigh
	// EffortDefault 是默认（省略 thinking_level，兼容不支持按轮调整思考强度的模型）。
	EffortDefault
)

// EffortLevels 是供分段与单选控件使用的全部档位。
var EffortLevels = []Effort{EffortDefault, EffortLow, EffortMedium, EffortHigh}

// String 是档位的显示文字。
func (e Effort) String() string {
	switch e {
	case EffortDefault:
		return "默认"
	case EffortLow:
		return "低"
	case EffortHigh:
		return "高"
	default:
		return "中"
	}
}

// Hint 是一句说明，提示这是本轮（本次提交）的思考强度。
func (e Effort) Hint() string {
	switch e {
	case EffortDefault:
		return "使用模型默认思考强度（兼容所有模型）"
	case EffortLow:
		return "本轮思考强度低，回答更快"
	case EffortHigh:
		return "本轮思考强度高，耗时更长"
	default:
		return "本轮思考强度中"
	}
}

// InspectorTab 是检查器的标签页：文件与上下文。
type InspectorTab int

const (
	// InspectorFiles 列出输入资料与交付物。
	InspectorFiles InspectorTab = iota
	// InspectorContext 显示上下文水位与用量。
	InspectorContext
)

// String 是标签页标题。
func (t InspectorTab) String() string {
	if t == InspectorContext {
		return "上下文"
	}
	return "文件"
}

// InspectorTabs 是全部标签页，按显示顺序。
var InspectorTabs = []InspectorTab{InspectorFiles, InspectorContext}

// Live 是最后一条流式正文的目标与文本。字段可比，因此用普通信号即可。
type Live struct {
	BlockID string
	Text    string
	Done    bool
}

// NewTaskKey 是新任务草稿在 Draft 里的键（新任务没有会话 ID）。
const NewTaskKey = "\x00new-task"

// Draft 按目标隔离草稿：键是会话 ID，新任务用 NewTaskKey。
// 只有调用方收到成功响应后才 Clear——视图与模型都不主动清空草稿。
type Draft struct{ by map[string]string }

// NewDraft 创建空的草稿表。
func NewDraft() *Draft { return &Draft{by: map[string]string{}} }

// Get 读取某个目标的草稿。
func (d *Draft) Get(key string) string {
	if d == nil {
		return ""
	}
	return d.by[key]
}

// Set 保存某个目标的草稿。
func (d *Draft) Set(key, text string) {
	if d == nil {
		return
	}
	if text == "" {
		delete(d.by, key)
		return
	}
	d.by[key] = text
}

// Clear 清掉某个目标的草稿（提交成功、或用户手动清空）。
func (d *Draft) Clear(key string) {
	if d == nil {
		return
	}
	delete(d.by, key)
}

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

// SetBlocks 整体替换当前会话的消息块（快照校准用）。
func (m *Model) SetBlocks(blocks []Block) {
	d := m.snapshot()
	if d == nil {
		return
	}
	d.Blocks = slices.Clone(blocks)
	m.publish(d)
}

// AppendChunk 把一段流式正文拼到 blockID 对应的正文块上。
//
// 语义：
//   - 目标块不存在时先登记为 KindText + StatusStreaming；
//   - 同一 blockID 连续拼接时只改 Live，不动块列表（因此虚拟列表的行不会重建，
//     markdown.Stream 也不会重新淡入）；
//   - 已封口（SealChunk、或块已被标成非流式状态）的块不再接受迟到增量，返回 false：
//     已结束的回合不能被后到的增量改写。
func (m *Model) AppendChunk(blockID, chunk string) bool {
	if blockID == "" || chunk == "" {
		return false
	}
	live := m.Live.Peek()
	if live.BlockID == blockID && !live.Done {
		m.Live.Set(Live{BlockID: blockID, Text: live.Text + chunk})
		return true
	}
	if m.sealed(blockID) {
		return false
	}
	m.ensureBlock(blockID, Block{ID: blockID, Kind: KindText, Status: StatusStreaming})
	m.Live.Set(Live{BlockID: blockID, Text: chunk})
	return true
}

// SealChunk 封口：把 Live 的文本写进正文块的 Body，块状态置为完成，
// Live 置为 Done。之后同一 blockID 的增量会被 AppendChunk 拒绝。
func (m *Model) SealChunk(blockID string) bool {
	live := m.Live.Peek()
	if live.BlockID != blockID || live.Done {
		return false
	}
	d := m.snapshot()
	if d == nil {
		return false
	}
	found := false
	for i := range d.Blocks {
		if d.Blocks[i].ID == blockID {
			d.Blocks[i].Body = live.Text
			d.Blocks[i].Status = StatusDone
			found = true
			break
		}
	}
	if !found {
		d.Blocks = append(d.Blocks, Block{ID: blockID, Kind: KindText, Status: StatusDone, Body: live.Text})
	}
	m.publish(d)
	m.Live.Set(Live{BlockID: blockID, Text: live.Text, Done: true})
	return true
}

// AbortChunk 结束一条流式正文但不写回完成态（停止或出错）：块保留已有文本并标成
// 停止/失败，之后的增量同样被拒绝。
func (m *Model) AbortChunk(blockID string, status BlockStatus) bool {
	live := m.Live.Peek()
	if live.BlockID != blockID || live.Done {
		return false
	}
	if status == StatusDone {
		status = StatusStopped
	}
	d := m.snapshot()
	if d == nil {
		return false
	}
	found := false
	for i := range d.Blocks {
		if d.Blocks[i].ID == blockID {
			d.Blocks[i].Body = live.Text
			d.Blocks[i].Status = status
			found = true
			break
		}
	}
	if !found {
		d.Blocks = append(d.Blocks, Block{ID: blockID, Kind: KindText, Status: status, Body: live.Text})
	}
	m.publish(d)
	m.Live.Set(Live{BlockID: blockID, Text: live.Text, Done: true})
	return true
}

// sealed 报告某个块是否已经封口（完成/失败/停止）：封口后不再接受增量。
func (m *Model) sealed(blockID string) bool {
	d := m.Detail.Peek()
	if d == nil {
		return false
	}
	for _, b := range d.Blocks {
		if b.ID == blockID {
			return b.Status != StatusPending && b.Status != StatusStreaming
		}
	}
	return false
}

// ensureBlock 在当前会话快照里登记一个块；已存在同名块时什么都不做。
func (m *Model) ensureBlock(blockID string, b Block) {
	d := m.snapshot()
	if d == nil {
		return
	}
	for _, have := range d.Blocks {
		if have.ID == blockID {
			return
		}
	}
	d.Blocks = append(d.Blocks, b)
	m.publish(d)
}

// snapshot 返回当前会话快照的副本（当前没有会话时返回 nil）。
func (m *Model) snapshot() *SessionDetail {
	if d := m.Detail.Peek(); d != nil {
		return d.clone()
	}
	id := m.Selected.Peek()
	if id == "" {
		return nil
	}
	if d, ok := m.details[id]; ok {
		return d.clone()
	}
	return &SessionDetail{ID: id}
}

// publish 把改好的快照放进缓存，并在它是当前会话时推给视图。
func (m *Model) publish(d *SessionDetail) {
	if d == nil {
		return
	}
	m.details[d.ID] = d
	if m.Selected.Peek() == d.ID {
		m.Detail.Set(d)
	}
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

// ---------- 页面导航（对话 / 审阅队列 / 产物） ----------

// Page 是中栏显示的页面。审阅队列沿用 review.go 自己的 open 信号（Lane C 的结构）；
// 产物页由 Page 表达，两者互斥。
type Page int

const (
	// PageConversation 是会话 / 新对话（默认）。
	PageConversation Page = iota
	// PageArtifacts 是产物首页（按项目分组）。
	PageArtifacts
	// PageArtifactsProject 是某个项目的全部成果。
	PageArtifactsProject
)

// OpenArtifacts 打开产物首页；ProjectID 清空、筛选清空。
func (m *Model) OpenArtifacts() {
	m.Artifacts.Filter.Set("")
	m.Artifacts.SetProject(nil)
	m.Page.Set(PageArtifacts)
}

// OpenArtifactsProject 打开某个项目的产物页（ProjectID 是项目 ID）。
func (m *Model) OpenArtifactsProject(projectID string) {
	m.Artifacts.Filter.Set("")
	m.Artifacts.projectID.Set(projectID)
	m.Page.Set(PageArtifactsProject)
}

// CloseArtifacts 回到对话（产物首页空态与项目页「返回产物」共用）。
func (m *Model) CloseArtifacts() { m.Page.Set(PageConversation) }

// OpenArtifactPreview 打开产物预览对话框并装入初始状态（BUG-04）。
func (m *Model) OpenArtifactPreview(st *ArtifactPreviewState) {
	m.ArtifactPreview.Set(st)
	m.ArtifactPreviewOpen.Set(st != nil)
}

// SetArtifactPreview 更新产物预览对话框内容（不改变开关状态，除非 st==nil）。
func (m *Model) SetArtifactPreview(st *ArtifactPreviewState) {
	m.ArtifactPreview.Set(st)
}

// CloseArtifactPreview 关闭产物预览对话框。
func (m *Model) CloseArtifactPreview() {
	m.ArtifactPreviewOpen.Set(false)
}

// ArtifactsOpen 报告当前是否在产物页（首页或项目页）。用 Get 而非 Peek：
// 它在 ui.Show 的条件里被读取，需要建立依赖追踪，Page 变化时中栏才会切换。
func (m *Model) ArtifactsOpen() bool {
	return m.Page.Get() != PageConversation
}

// ---------- 会话回顾 ----------

// JumpToMessage 定位回顾的真实来源，不在当前消息范围时返回 false。
func (m *Model) JumpToMessage(seq int) bool { return m.jumpToMessage != nil && m.jumpToMessage(seq) }

// SetRecap 安装当前会话的回顾（nil 表示没有）。切回同一会话时已收起过的回顾不再展开。
func (m *Model) SetRecap(r *Recap) {
	if r != nil && m.recapDismissed[r.ID] {
		r = nil
	}
	m.Recap.Set(r)
}

// DismissRecap 收起当前回顾并记住 ID：同一份回顾切回会话时不重复展开，
// 新的一份回顾（ID 不同）仍可展示。
func (m *Model) DismissRecap() {
	if r := m.Recap.Peek(); r != nil {
		m.recapDismissed[r.ID] = true
	}
	m.Recap.Set(nil)
}

// FillDraft 把回顾的「下一步」填入输入框：没有草稿时直接写入；已有草稿时
// 返回 false，由界面提供「追加 / 取消」，绝不自动发送。
func (m *Model) FillDraft(text string) bool {
	text = strings.TrimSpace(text)
	if text == "" {
		return false
	}
	if strings.TrimSpace(m.Draft.Peek()) != "" {
		return false
	}
	m.SetDraft(text)
	return true
}

// AppendDraft 把回顾的「下一步」追加到已有草稿后面（用户在「追加 / 取消」里选了追加）。
func (m *Model) AppendDraft(text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	cur := m.Draft.Peek()
	if strings.TrimSpace(cur) == "" {
		m.SetDraft(text)
		return
	}
	sep := "\n\n"
	if strings.HasSuffix(cur, "\n") {
		sep = ""
	}
	m.SetDraft(cur + sep + text)
}

// SetReflectionCandidates 换入待确认的复盘候选快照。
func (m *Model) SetReflectionCandidates(cs []ReflectionCandidate) {
	m.ReflectionCandidates.Set(slices.Clone(cs))
}

// ResolveReflectionCandidate 把一条候选从待确认列表里移除（确认或驳回后）。
func (m *Model) ResolveReflectionCandidate(id string) {
	cur := m.ReflectionCandidates.Peek()
	out := make([]ReflectionCandidate, 0, len(cur))
	for _, c := range cur {
		if c.ID != id {
			out = append(out, c)
		}
	}
	m.ReflectionCandidates.Set(out)
}

// DismissProjectUnavailable 收起「项目目录不可用」横幅：只记住当前这条路径，
// 路径变化（用户重新选择目录或切到别的项目）后横幅再次出现。
func (m *Model) DismissProjectUnavailable() {
	m.projectUnavailableDismissed.Set(strings.TrimSpace(field(m.Detail.Peek(), func(d *SessionDetail) string { return d.ProjectUnavailable })))
}
