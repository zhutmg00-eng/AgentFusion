package views

import (
	"strings"
	"time"

	"agentfusion/native/internal/components"
)

// 阶段投影（demos/mission-fluent README · PR5）：把服务端现有的块序列归并成六个阶段
// 理解 → 执行 → 委派 → 汇总 → 交付 → 验收。阶段不是服务端新状态，而是客户端按块的种类与
// 顺序推出来的只读视图；以后服务端若给出显式阶段事件，只需改 Phases，视图不用动。
//
// 归并规则（单调，阶段只前进不后退）：
//   - 读取 / 搜索类工具与思考属于「理解」；运行、写入与其他工具把阶段推进到「执行」；
//     子代理把阶段推进到「委派」。
//   - 主代理正文是当前阶段的结论；结论之后的下一个步骤至少进入下一阶段（理解/执行内）。
//   - 委派阶段里，所有子代理都已返回后出现的主代理正文进入「汇总」。
//   - 「交付」「验收」由任务状态决定：待验收 = 交付完成、验收等你确认；已验收 = 全部完成。
//   - 断线（Truncated）时最后一个有内容的阶段标「可能缺失」，不补画任何步骤。

// PhaseID 是六个阶段的序号。
type PhaseID int

const (
	PhaseUnderstand PhaseID = iota // 理解
	PhaseExecute                   // 执行
	PhaseDelegate                  // 委派
	PhaseSummarize                 // 汇总
	PhaseDeliver                   // 交付
	PhaseAccept                    // 验收
	phaseCount
)

// PhaseNames 按顺序列出六个阶段名。
var PhaseNames = [phaseCount]string{"理解", "执行", "委派", "汇总", "交付", "验收"}

// Name 是阶段名。
func (p PhaseID) Name() string {
	if p < 0 || p >= phaseCount {
		return ""
	}
	return PhaseNames[p]
}

// Phase 是一个阶段的投影结果。
type Phase struct {
	ID   PhaseID
	Name string
	Tone components.Tone
	// Current 是当前阶段（步进条上高亮、时间轴里展开）。
	Current bool
	// Skipped 是任务已越过、但没有任何块落在其中的阶段（例如没有委派子代理）。
	Skipped bool
	// MaybeMissing 是断线后可能缺失实时内容的阶段。
	MaybeMissing bool
	// Elapsed 是阶段内各块耗时之和（块没有时间戳，只能累加耗时）。
	Elapsed time.Duration
	// Steps 是阶段内的步骤数（思考、工具、子代理、审批记录；不含正文）。
	Steps int
	// Digest 是步骤摘要，例如「读取 2 · 思考 1」。
	Digest string
	// Subagents / SubagentsDone 是阶段内子代理总数与已返回数。
	Subagents, SubagentsDone int
	// Blocks 是落在本阶段的块下标（按原顺序）。
	Blocks []int
	// Meta 是步进条与阶段头上的一行说明（用时、进度或状态文字）。
	Meta string
}

// Equal 让 memo 与列表行按值比较阶段。
func (p Phase) Equal(o Phase) bool {
	if p.ID != o.ID || p.Name != o.Name || p.Tone != o.Tone || p.Current != o.Current ||
		p.Skipped != o.Skipped || p.MaybeMissing != o.MaybeMissing || p.Elapsed != o.Elapsed ||
		p.Steps != o.Steps || p.Digest != o.Digest || p.Subagents != o.Subagents ||
		p.SubagentsDone != o.SubagentsDone || p.Meta != o.Meta || len(p.Blocks) != len(o.Blocks) {
		return false
	}
	for i := range p.Blocks {
		if p.Blocks[i] != o.Blocks[i] {
			return false
		}
	}
	return true
}

// Label 是阶段的可访问名：「阶段 3 委派：需要我 · 1/3 返回」。
func (p Phase) Label() string {
	state := p.Tone.Name()
	if p.Skipped {
		state = "跳过"
	}
	out := "阶段 " + itoa(int(p.ID)+1) + " " + p.Name + "：" + state
	if p.Meta != "" && p.Meta != state {
		out += " · " + p.Meta
	}
	return out
}

func phasesEqual(a, b []Phase) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !a[i].Equal(b[i]) {
			return false
		}
	}
	return true
}

// StepVerb 把一个步骤块归成动词：读取 / 搜索 / 运行 / 写入 / 调用 / 思考 / 委派 / 审批。
// 正文块返回空串。
func StepVerb(b Block) string {
	switch b.Kind {
	case KindThinking:
		return "思考"
	case KindSubagent:
		return "委派"
	case KindApproval:
		return "审批"
	case KindTool:
		return toolVerb(b.Title)
	}
	return ""
}

var verbKeywords = []struct {
	verb string
	keys []string
}{
	{"委派", []string{"swarm_add_worker", "subagent"}},
	{"读取", []string{"读取", "查看", "打开", "read", "cat ", "view", "open", "board_read", "swarm_wait", "swarm_start"}},
	{"搜索", []string{"搜索", "检索", "查找", "search", "grep", "find", "glob", "list", "ls"}},
	{"写入", []string{"写入", "修改", "编辑", "创建", "保存", "删除", "write", "edit", "patch", "create", "save", "apply", "board_post"}},
	{"运行", []string{"运行", "执行", "测试", "run", "exec", "powershell", "bash", "shell", "test", "python", "go ", "npm"}},
}

func toolVerb(title string) string {
	t := strings.ToLower(strings.TrimSpace(title))
	for _, v := range verbKeywords {
		for _, k := range v.keys {
			if strings.HasPrefix(t, k) {
				return v.verb
			}
		}
	}
	for _, v := range verbKeywords {
		for _, k := range v.keys {
			if len(k) >= 4 && strings.Contains(t, k) {
				return v.verb
			}
		}
	}
	return "调用"
}

// stepFloor 是一个步骤至少属于的阶段。
func stepFloor(b Block) PhaseID {
	switch StepVerb(b) {
	case "委派":
		return PhaseDelegate
	case "运行", "写入", "调用":
		return PhaseExecute
	default:
		return PhaseUnderstand
	}
}

// digestOrder 是摘要里动词的顺序。
var digestOrder = []string{"读取", "搜索", "运行", "写入", "调用", "思考", "委派", "审批"}

// StepDigest 写出「读取 2 · 思考 1」这样的步骤摘要。
func StepDigest(blocks []Block, idx []int) string {
	n := map[string]int{}
	for _, i := range idx {
		if v := StepVerb(blocks[i]); v != "" {
			n[v]++
		}
	}
	var parts []string
	for _, v := range digestOrder {
		if n[v] > 0 {
			parts = append(parts, v+" "+itoa(n[v]))
		}
	}
	return strings.Join(parts, " · ")
}

// Phases 把块序列归并成六个阶段（总是返回 6 项，按顺序）。
func Phases(blocks []Block, state TaskState, truncated bool) []Phase {
	ph := make([]Phase, phaseCount)
	for i := range ph {
		ph[i] = Phase{ID: PhaseID(i), Name: PhaseNames[i], Tone: components.TonePending}
	}

	cur := PhaseUnderstand
	closed := false // 当前阶段已有主代理结论：下一个步骤进入下一阶段
	running := 0    // 委派阶段尚未返回的子代理
	for i, b := range blocks {
		if b.Kind == KindText {
			if !b.User {
				if cur == PhaseDelegate && running == 0 && ph[PhaseDelegate].Subagents > 0 {
					cur = PhaseSummarize
				}
				if cur < PhaseDelegate {
					closed = true
				}
			}
			ph[cur].Blocks = append(ph[cur].Blocks, i)
			continue
		}
		target := max(cur, stepFloor(b))
		if closed && target == cur && cur < PhaseDelegate {
			target = cur + 1
		}
		if target > PhaseDelegate && cur <= PhaseDelegate {
			target = PhaseDelegate
		}
		cur = target
		closed = false
		p := &ph[cur]
		p.Blocks = append(p.Blocks, i)
		p.Steps++
		p.Elapsed += b.Elapsed
		if b.Kind == KindSubagent {
			p.Subagents++
			if b.Status == StatusDone {
				p.SubagentsDone++
			} else if b.Status == StatusPending || b.Status == StatusStreaming {
				running++
			}
		}
	}
	for i := range ph {
		ph[i].Digest = StepDigest(blocks, ph[i].Blocks)
	}

	// 各阶段的状态：当前阶段之前的都已完成（没有块的记为跳过）。
	last := cur // 最后一个有内容的阶段
	markPassed := func(upto PhaseID) {
		for i := PhaseUnderstand; i < upto; i++ {
			if len(ph[i].Blocks) == 0 {
				ph[i].Skipped = true
				ph[i].Tone = components.TonePending
			} else {
				ph[i].Tone = components.ToneDone
			}
		}
	}
	switch state {
	case StateReady:
		markPassed(PhaseDeliver)
		ph[PhaseDeliver].Tone = components.ToneDone
		ph[PhaseDeliver].Skipped = false
		ph[PhaseAccept].Tone = components.ToneReview
		ph[PhaseAccept].Current = true
	case StateAccepted:
		markPassed(PhaseDeliver)
		ph[PhaseDeliver].Tone = components.ToneDone
		ph[PhaseAccept].Tone = components.ToneDone
	default:
		markPassed(cur)
		ph[cur].Current = true
		switch state {
		case StateRunning:
			ph[cur].Tone = components.ToneRunning
		case StateNeedsAttention:
			ph[cur].Tone = components.ToneFailed
		default: // 已停止
			ph[cur].Tone = components.TonePending
		}
	}
	if truncated {
		ph[last].MaybeMissing = true
	}
	for i := range ph {
		ph[i].Meta = phaseMeta(ph[i], state)
	}
	return ph
}

// WithApprovals 在当前阶段叠加「需要我」：运行中且有待裁决请求时，当前阶段画琥珀。
func WithApprovals(ph []Phase, pending int, state TaskState) []Phase {
	if pending == 0 || state != StateRunning {
		return ph
	}
	out := append([]Phase(nil), ph...)
	for i := range out {
		if out[i].Current {
			out[i].Tone = components.ToneNeedsMe
			out[i].Meta = phaseMeta(out[i], state)
		}
	}
	return out
}

// DetailPhases 是会话快照的阶段投影（含审批叠加）。
func DetailPhases(d *SessionDetail) []Phase {
	if d == nil {
		return nil
	}
	return WithApprovals(Phases(d.Blocks, d.State, d.Truncated), len(d.Approvals), d.State)
}

func phaseMeta(p Phase, state TaskState) string {
	meta := ""
	switch {
	case p.Skipped:
		meta = "跳过"
	case p.ID == PhaseDeliver && (state == StateReady || state == StateAccepted):
		meta = "已交付"
	case p.ID == PhaseAccept && state == StateReady:
		meta = "等你确认"
	case p.ID == PhaseAccept && state == StateAccepted:
		meta = "已验收"
	case p.Current && p.Tone == components.ToneNeedsMe:
		meta = "等待审批"
	case p.Current && p.Tone == components.ToneFailed:
		meta = "失败"
	case p.Current && state == StateStopped:
		meta = "已停止"
	case p.Current && state == StateIdle:
		meta = "可继续输入"
	case p.Current && p.ID == PhaseDelegate && p.Subagents > 0:
		meta = itoa(p.SubagentsDone) + "/" + itoa(p.Subagents) + " 返回"
	case p.Current:
		meta = "进行中"
	case p.Tone == components.ToneDone:
		if lbl := elapsedLabel(p.Elapsed); lbl != "" {
			meta = lbl
		} else if p.Steps > 0 {
			meta = itoa(p.Steps) + " 步"
		} else {
			meta = "完成"
		}
	}
	if p.MaybeMissing {
		if meta == "" {
			return "可能缺失"
		}
		return meta + " · 可能缺失"
	}
	return meta
}
