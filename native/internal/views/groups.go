package views

import (
	"slices"
	"strings"

	"agentfusion/native/internal/components"
)

// TaskGroup 是左栏的四个分组（MYGO_SCREENS §1 + mission-fluent 设计）：
// 分组完全由客户端从 SessionSummary 推出来，不需要新的服务端字段。
type TaskGroup int

const (
	// GroupNeedsMe 是「需要我处理」：有待审批（琥珀）或失败/中断（红）的任务。
	GroupNeedsMe TaskGroup = iota
	// GroupRunning 是「运行中」：执行中且没有待审批。
	GroupRunning
	// GroupReview 是「待验收」：已有交付物，等用户验收；也是审阅队列的来源与顺序。
	GroupReview
	// GroupDone 是「已完成」：已验收与用户主动停止的任务。
	GroupDone
)

// TaskGroups 是全部分组，按显示顺序。
var TaskGroups = []TaskGroup{GroupNeedsMe, GroupRunning, GroupReview, GroupDone}

// Title 是分组标题。
func (g TaskGroup) Title() string {
	switch g {
	case GroupNeedsMe:
		return "需要我处理"
	case GroupRunning:
		return "运行中"
	case GroupReview:
		return "待验收"
	default:
		return "已完成"
	}
}

// Tone 是分组标题旁的六态形状：需要我=琥珀菱形、运行中=蓝、待验收=青、已完成=绿。
func (g TaskGroup) Tone() components.Tone {
	switch g {
	case GroupNeedsMe:
		return components.ToneNeedsMe
	case GroupRunning:
		return components.ToneRunning
	case GroupReview:
		return components.ToneReview
	default:
		return components.ToneDone
	}
}

// GroupOf 把一条会话归入分组。
//
//   - 有待审批（无论状态）或需要处理（失败/中断）→ 需要我处理；
//   - 执行中 → 运行中；待验收 → 待验收；
//   - 已验收、已停止 → 已完成（已停止是用户主动结束，不是等用户处理的异常；形状仍是灰色虚线环）。
func GroupOf(item SessionSummary) TaskGroup {
	if item.Questions > 0 || item.Approvals > 0 || item.State == StateNeedsAttention {
		return GroupNeedsMe
	}
	switch item.State {
	case StateRunning:
		return GroupRunning
	case StateReady:
		return GroupReview
	default:
		return GroupDone
	}
}

// GroupSessions 把会话按 TaskGroups 顺序分成四组，组内保持输入顺序（服务端给的最近顺序）。
// 纯函数：不读信号、不改输入。
func GroupSessions(ss []SessionSummary) [4][]SessionSummary {
	var out [4][]SessionSummary
	for _, item := range ss {
		g := GroupOf(item)
		out[g] = append(out[g], item)
	}
	return out
}

// RowTone 是任务行左侧的状态形状：待审批是琥珀（审批优先于失败，因为它会阻塞运行），
// 需要处理是红，其余跟随任务状态。
func RowTone(item SessionSummary) components.Tone {
	if item.Questions > 0 || item.Approvals > 0 {
		return components.ToneNeedsMe
	}
	return item.State.Tone()
}

// RowNote 是任务行第二行的状态说明（状态永远有文字，颜色只是辅助）。
func RowNote(item SessionSummary) string {
	if item.Questions > 0 {
		return "等待回答 · " + itoa(item.Questions) + " 项"
	}
	if item.PlanPending {
		return "等待批准计划"
	}
	if item.Approvals > 0 {
		return "等待审批 · " + itoa(item.Approvals) + " 项"
	}
	return item.State.Label()
}

// RowTrailingNote 是会话行尾的**唯一**优先状态（01-natural-dialog.md §03）。
// 顺序：待审批或补充信息 > 异常 > 运行中 > 未读 > 时间；当前项解决后自动显示下一项
// （纯函数：每次求值都取当前最高优先级）。全部不命中返回空串（行尾不显示）。
//
// unread 由调用方传入（左栏尚未接未读计数，接线见集成 TODO；传 false 即只有前四项）。
func RowTrailingNote(item SessionSummary, unread bool) string {
	switch {
	case item.Questions > 0:
		return "待回答 " + itoa(item.Questions)
	case item.PlanPending:
		return "待批准计划"
	case item.Approvals > 0:
		return "待审批 " + itoa(item.Approvals)
	case item.State == StateNeedsAttention:
		return item.State.Label() // 需要处理（异常）
	case item.State == StateRunning:
		return "运行中"
	case unread:
		return "未读"
	case item.UpdatedAt != "":
		return item.UpdatedAt
	default:
		return ""
	}
}

// ReviewQueue 是审阅队列：待验收分组里的会话，按左栏顺序。
func ReviewQueue(ss []SessionSummary) []SessionSummary {
	return GroupSessions(ss)[GroupReview]
}

// InboxSessions 是新任务页「等你处理」的条目：需要我处理（待审批在前、失败/中断在后）+ 待验收；
// 运行中与已完成不进。组内保持左栏顺序。纯函数：不读信号、不改输入。
func InboxSessions(ss []SessionSummary) []SessionSummary {
	g := GroupSessions(ss)
	out := make([]SessionSummary, 0, len(g[GroupNeedsMe])+len(g[GroupReview]))
	for _, item := range g[GroupNeedsMe] {
		if item.Questions > 0 || item.Approvals > 0 {
			out = append(out, item)
		}
	}
	for _, item := range g[GroupNeedsMe] {
		if item.Questions == 0 && item.Approvals == 0 {
			out = append(out, item)
		}
	}
	return append(out, g[GroupReview]...)
}

// FilterSessions 是左栏的可见会话：先按项目筛选（pid 为空表示全部项目），再按标题搜索
// （不区分大小写、按子串匹配；query 只含空白时不过滤）。纯函数：不读信号、不改输入。
func FilterSessions(ss []SessionSummary, pid, query string) []SessionSummary {
	q := strings.ToLower(strings.TrimSpace(query))
	if pid == "" && q == "" {
		return ss
	}
	out := make([]SessionSummary, 0, len(ss))
	for _, item := range ss {
		if pid != "" && item.ProjectID != pid {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(item.Title), q) {
			continue
		}
		out = append(out, item)
	}
	return out
}

// ProjectGroup 是左栏「按项目」的一个分组。Key 是项目 ID（未绑定项目的会话 Key 为空）。
type ProjectGroup struct {
	Key      string
	Name     string
	Sessions []SessionSummary
}

// GroupByProject 把会话按项目分组：顺序跟项目列表一致，列表里没有的项目按首次出现排在后面，
// 未绑定项目的会话最后一组「未绑定项目」；没有会话的项目不出分组。组内保持输入顺序。
func GroupByProject(ss []SessionSummary, projects []Project) []ProjectGroup {
	idx := map[string]int{}
	var out []ProjectGroup
	add := func(key, name string) {
		if _, ok := idx[key]; ok {
			return
		}
		idx[key] = len(out)
		out = append(out, ProjectGroup{Key: key, Name: name})
	}
	present := map[string]bool{}
	for _, item := range ss {
		present[item.ProjectID] = true
	}
	for _, p := range projects {
		if present[p.ID] && p.ID != "" {
			add(p.ID, p.Name)
		}
	}
	for _, item := range ss {
		if item.ProjectID != "" {
			name := item.ProjectName
			if name == "" {
				name = item.ProjectID
			}
			add(item.ProjectID, name)
		}
	}
	if present[""] {
		add("", "未绑定项目")
	}
	for _, item := range ss {
		i := idx[item.ProjectID]
		out[i].Sessions = append(out[i].Sessions, item)
	}
	return out
}

func projectGroupsEqual(a, b []ProjectGroup) bool {
	return slices.EqualFunc(a, b, func(x, y ProjectGroup) bool {
		return x.Key == y.Key && x.Name == y.Name && slices.Equal(x.Sessions, y.Sessions)
	})
}
