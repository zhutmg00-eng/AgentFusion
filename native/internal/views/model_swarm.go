// Model · Swarm 看板（docs/SWARM.md）：协调者与命名成员在一块只追加的看板上沟通，
// 界面展示看板消息流、成员名册与「谁点名了谁」的关系图（可回放）。

package views

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"
)

// SwarmStatus 是 swarm 的生命周期。
type SwarmStatus string

const (
	SwarmRunning SwarmStatus = "running"
	SwarmDone    SwarmStatus = "done"
	SwarmStopped SwarmStatus = "stopped"
	SwarmFailed  SwarmStatus = "failed"
)

// Label 是状态的灰字说法。
func (s SwarmStatus) Label() string {
	switch s {
	case SwarmRunning:
		return "进行中"
	case SwarmDone:
		return "已完成"
	case SwarmFailed:
		return "失败"
	default:
		return "已停止"
	}
}

// SwarmView 是界面用的看板快照。
type SwarmView struct {
	ID, Title, Objective string
	Status               SwarmStatus
	Summary, StopReason  string
	PostCount            int
	Isolated             bool          // 执行者各自在 git 工作副本里改动
	Drafts               bool          // 分稿模式：非 git 文件夹，按负责范围写入并备份
	Landing              *SwarmLanding // 集成结果的去向；nil 表示还没结束或没有隔离
	Members              []SwarmMember
	Posts                []SwarmPost
}

// SwarmLanding 是集成结果的去向：收尾时应用到项目（OK），或保存成补丁（应用失败 / 中途停止）。
type SwarmLanding struct {
	OK, Stopped    bool
	Files          int
	Added, Removed int
	PatchPath      string
	Drafts         bool // 分稿模式：直接写进项目，原文件已备份
	Restorable     bool
	Restored       bool
}

// Label 是一行灰字。
func (l *SwarmLanding) Label() string {
	if l == nil {
		return ""
	}
	stat := fmt.Sprintf("%d 个文件 +%d −%d", l.Files, l.Added, l.Removed)
	if l.Drafts {
		switch {
		case l.Restored:
			return fmt.Sprintf("已还原到 swarm 之前 · %d 个文件", l.Files)
		case l.Files == 0:
			return "项目文件没有被改动"
		default:
			return fmt.Sprintf("已写入项目 · %d 个文件，原文件已备份", l.Files)
		}
	}
	switch {
	case l.OK && l.Files == 0:
		return "没有改动，项目保持不变"
	case l.OK:
		return "已应用到项目 · " + stat
	case l.Stopped:
		return "已停止，项目未改动 · 已合入的 " + stat + " 保存为补丁"
	default:
		return "未能自动应用到项目 · " + stat + " 保存为补丁"
	}
}

// SwarmMember 是一名成员（协调者在最前）。
type SwarmMember struct {
	Name, Role, State string
	Brief, Model      string
	Owns              []string
	Activity          string
	Turns, LastSeq    int
	Workdir           string // 独立工作副本（执行者）或集成副本（验证者）
	Merges            int    // 已合入集成副本的次数
	DraftsDir         string // 分稿模式下的个人草稿区
}

// SwarmPost 是一条看板消息。Time 是本地「时:分」。
type SwarmPost struct {
	Seq      int
	From     string
	Kind     string
	Body     string
	Mentions []string
	ReplyTo  int
	Verdict  string
	Time     string
}

// SwarmEdge 是回放位置之前 From 点名 To 的次数。
type SwarmEdge struct {
	From, To string
	Count    int
	Latest   bool // 最后一条消息走的边（关系图里用强调色）
}

// Running 报告 swarm 是否还在进行。
func (v *SwarmView) Running() bool { return v != nil && v.Status == SwarmRunning }

// Member 按名字找成员。
func (v *SwarmView) Member(name string) (SwarmMember, bool) {
	if v != nil {
		for _, m := range v.Members {
			if m.Name == name {
				return m, true
			}
		}
	}
	return SwarmMember{}, false
}

// Working 是正在工作的成员数（不含协调者）。
func (v *SwarmView) Working() int {
	n := 0
	if v != nil {
		for _, m := range v.Members {
			if m.Role != "coordinator" && (m.State == "active" || m.State == "spawning") {
				n++
			}
		}
	}
	return n
}

// Workers 是成员数（不含协调者与已移除的成员）。
func (v *SwarmView) Workers() int {
	n := 0
	if v != nil {
		for _, m := range v.Members {
			if m.Role != "coordinator" && m.State != "killed" {
				n++
			}
		}
	}
	return n
}

// Edges 统计 seq ≤ upto（0 表示全部）的消息里谁点名了谁；最后一条消息的边标 Latest。
func (v *SwarmView) Edges(upto int) []SwarmEdge {
	if v == nil {
		return nil
	}
	idx := map[[2]string]int{}
	var out []SwarmEdge
	last := -1
	for i, p := range v.Posts {
		if upto > 0 && p.Seq > upto {
			break
		}
		if len(p.Mentions) > 0 {
			last = i
		}
		for _, to := range p.Mentions {
			k := [2]string{p.From, to}
			if j, ok := idx[k]; ok {
				out[j].Count++
				continue
			}
			idx[k] = len(out)
			out = append(out, SwarmEdge{From: p.From, To: to, Count: 1})
		}
	}
	if last >= 0 {
		p := v.Posts[last]
		for _, to := range p.Mentions {
			if j, ok := idx[[2]string{p.From, to}]; ok {
				out[j].Latest = true
			}
		}
	}
	return out
}

// PostAt 返回 seq ≤ upto 的最后一条消息（回放时显示「当前消息」）。
func (v *SwarmView) PostAt(upto int) (SwarmPost, bool) {
	if v == nil || len(v.Posts) == 0 {
		return SwarmPost{}, false
	}
	if upto <= 0 {
		return v.Posts[len(v.Posts)-1], true
	}
	for i := len(v.Posts) - 1; i >= 0; i-- {
		if v.Posts[i].Seq <= upto {
			return v.Posts[i], true
		}
	}
	return SwarmPost{}, false
}

// Concerns 报告消息是否与成员有关（发帖人或被点名）。
func (p SwarmPost) Concerns(name string) bool {
	if name == "" || p.From == name {
		return true
	}
	for _, m := range p.Mentions {
		if m == name {
			return true
		}
	}
	return false
}

// swarmPanel 是看板面板的界面状态：开关、标签、成员筛选与关系图回放位置。
type swarmPanel struct {
	open   *ui.Signal[bool]
	tab    *ui.Signal[int]
	filter *ui.Signal[string]
	replay *ui.Signal[int] // 0 = 实时
}

var swarmPanels = map[*Model]*swarmPanel{}

// swarmFor 返回 Model 的看板面板状态（按 Model 懒建，视图与测试共用一份）。
func swarmFor(m *Model) *swarmPanel {
	if p := swarmPanels[m]; p != nil {
		return p
	}
	p := &swarmPanel{open: ui.NewSignal(false), tab: ui.NewSignal(0), filter: ui.NewSignal(""), replay: ui.NewSignal(0)}
	swarmPanels[m] = p
	return p
}

// OpenSwarm 打开看板面板（可选择先筛选某个成员）。
func (m *Model) OpenSwarm(member string) {
	p := swarmFor(m)
	p.filter.Set(strings.TrimSpace(member))
	p.tab.Set(0)
	p.open.Set(true)
	m.InspectorOpen.Set(false) // 窄屏下两个抽屉不叠放
}

// CloseSwarm 关闭看板面板。
func (m *Model) CloseSwarm() { swarmFor(m).open.Set(false) }

// SwarmOpen 报告看板面板是否打开且当前会话有 swarm（读信号，可用在 ui.Show 条件里）。
func (m *Model) SwarmOpen() bool {
	d := m.Detail.Get()
	return swarmFor(m).open.Get() && d != nil && d.Swarm != nil
}
