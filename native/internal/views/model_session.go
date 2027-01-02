// 视图模型 · 会话摘要 / 详情与连接状态。

package views

import (
	"slices"

	"agentfusion/native/internal/components"
)

// SessionSummary 是左栏最近会话列表的一项。
type SessionSummary struct {
	ID          string
	Title       string
	State       TaskState
	Approvals   int
	Questions   int
	PlanPending bool
	ProjectID   string
	ProjectName string
	Mode        string
	Model       string
	// ReadOnly 是服务端广播的当前只读范围（"" / "turn" / "session" / "preset"；
	// 01-natural-dialog.md §02「项目范围始终看得见」的透传，行尾标记的回显见集成 TODO）。
	ReadOnly string
	// ProjectUnavailable 是已绑定但不可用的项目目录路径（提示重新选择，不悄悄换目录）。
	ProjectUnavailable string
	// GoalLabel 是 Goal 验收进度摘要（如 "2/3" 或 "草稿"）。
	GoalLabel string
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
	ProjectID              string
	ProjectName            string
	Model                  string
	State                  TaskState
	Stopping               bool
	Blocks                 []Block
	Inputs                 []FileItem
	Deliverables           []FileItem
	Approvals              []Approval
	Usage                  ContextUsage
	UpdatedAt              string
	// ReadOnly / ProjectUnavailable 同 SessionSummary：服务端 summary 字段的透传。
	ReadOnly           string
	ProjectUnavailable string
	PlanMode, GoalMode bool
	PlanPending        bool
	// Asks 是模型 ask_user 挂起中的提问：审批条同一位置渲染「等用户回答」卡。
	Asks []Ask
	// AF03 / AF04: 本轮项目改动分组与 Goal 验收清单。
	TurnChanges   []TurnChangeGroup
	GoalChecklist *GoalChecklistView
	// Swarm 是本会话最新一次 /swarm 的看板（docs/SWARM.md）；没有时为 nil。
	Swarm *SwarmView
	// Truncated 为真表示断线后部分实时内容缺失：不要拼出伪造的完整回答。
	Truncated bool
}

// Ask 是一条挂起中的 ask_user 提问（06-interactive-paradigms.md §1）。
type Ask struct {
	ID        string
	Question  string
	Options   []string
	CreatedAt string
}

// Running 报告会话是否正在执行（运行中禁止重复提交）。
func (d *SessionDetail) Running() bool { return d != nil && d.State == StateRunning }

// StatusLabel 是会话头显示的状态文字：运行中且有审批待办时显示「等待审批」。
func (d *SessionDetail) StatusLabel() string {
	if d == nil {
		return ""
	}
	if d.State == StateRunning && len(d.Asks) > 0 {
		return "等待回答"
	}
	if d.PlanPending && d.State == StateReady {
		return "等待批准计划"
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
	n.TurnChanges = slices.Clone(d.TurnChanges)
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
