// 视图模型 · 任务与块：项目、任务状态、消息块、审批。

package views

import (
	"time"

	"agentfusion/native/internal/components"
)

// Project 是一个可协作的项目。添加现有项目（系统文件夹选择 → POST /api/projects）
// 由 Actions.OnAddProject 上抛给入口，反馈写入 Model.WorkbenchNotice / WorkbenchError；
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
	Trace             *WorkerLog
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
	// AF01 / AF02: 用户消息附带的持久图片与显式材料引用。
	Images     []MessageImage
	References []MessageReference
	// TurnMeta 是这条助手消息所在回合的元信息（服务端持久的回合耗时），只挂在该回合
	// 最后一块上；没有数据时为零值，时间轴不画耗时。
	TurnMeta TurnMeta
}

// TurnMeta 是一个回合结束后才有的元信息。字段都来自服务端快照，不在前端估算。
type TurnMeta struct {
	// Elapsed 是整回合耗时（消息 meta.ms）；0 表示未知。
	Elapsed time.Duration
}

// Equal 比较两个 Block 是否完全一致（含切片字段 Images 与 References）。
func (b Block) Equal(o Block) bool {
	if b.ParallelID != o.ParallelID || b.RunID != o.RunID || b.Trace != o.Trace ||
		b.ID != o.ID || b.Kind != o.Kind || b.Status != o.Status || b.Elapsed != o.Elapsed ||
		b.Title != o.Title || b.Target != o.Target || b.Body != o.Body ||
		b.User != o.User || b.Model != o.Model || b.Decision != o.Decision || b.TurnMeta != o.TurnMeta {
		return false
	}
	if len(b.Images) != len(o.Images) || len(b.References) != len(o.References) {
		return false
	}
	for i := range b.Images {
		if b.Images[i] != o.Images[i] {
			return false
		}
	}
	for i := range b.References {
		if b.References[i] != o.References[i] {
			return false
		}
	}
	return true
}

// TurnDurationLabel 是回合耗时的中文短写：「8 秒」「5 分 49 秒」「1 小时 5 分」；0 返回空。
// 与步骤耗时（18 ms / 1.2 s）不同：回合是人感知的时长，取整到秒。
func TurnDurationLabel(d time.Duration) string {
	if d <= 0 {
		return ""
	}
	sec := int((d + time.Second/2) / time.Second)
	if sec < 1 {
		sec = 1
	}
	switch {
	case sec < 60:
		return itoa(sec) + " 秒"
	case sec < 3600:
		if sec%60 == 0 {
			return itoa(sec/60) + " 分"
		}
		return itoa(sec/60) + " 分 " + itoa(sec%60) + " 秒"
	default:
		h, m := sec/3600, sec%3600/60
		if m == 0 {
			return itoa(h) + " 小时"
		}
		return itoa(h) + " 小时 " + itoa(m) + " 分"
	}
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
