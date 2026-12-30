package views

import (
	"slices"
	"testing"
	"time"

	"agentfusion/native/internal/components"
)

func blk(id string, k BlockKind, st BlockStatus, title string, ms int) Block {
	return Block{ID: id, Kind: k, Status: st, Title: title, Elapsed: time.Duration(ms) * time.Millisecond}
}

func userText(id string) Block {
	return Block{ID: id, Kind: KindText, User: true, Status: StatusDone, Body: "要求"}
}
func mainText(id string, st BlockStatus) Block {
	return Block{ID: id, Kind: KindText, Status: st, Body: "结论"}
}

func TestStepVerb(t *testing.T) {
	cases := []struct {
		b    Block
		want string
	}{
		{blk("a", KindTool, StatusDone, "读取 docs/MYGO_SCREENS.md", 0), "读取"},
		{blk("a", KindTool, StatusDone, "read_file", 0), "读取"},
		{blk("a", KindTool, StatusDone, "grep -n Phase", 0), "搜索"},
		{blk("a", KindTool, StatusDone, "运行 python check_release.py", 0), "运行"},
		{blk("a", KindTool, StatusDone, "写入 settings.go", 0), "写入"},
		{blk("a", KindTool, StatusDone, "apply_patch", 0), "写入"},
		{blk("a", KindTool, StatusDone, "mcp.weather", 0), "调用"},
		{blk("a", KindThinking, StatusDone, "", 0), "思考"},
		{blk("a", KindSubagent, StatusDone, "worker", 0), "委派"},
		{blk("a", KindApproval, StatusDone, "主代理", 0), "审批"},
		{mainText("a", StatusDone), ""},
	}
	for _, c := range cases {
		if got := StepVerb(c.b); got != c.want {
			t.Errorf("StepVerb(%q) = %q, want %q", c.b.Title, got, c.want)
		}
	}
}

// phaseOf 返回每个块所在阶段（便于表驱动断言）。
func phaseOf(ph []Phase, n int) []PhaseID {
	out := make([]PhaseID, n)
	for _, p := range ph {
		for _, i := range p.Blocks {
			out[i] = p.ID
		}
	}
	return out
}

func tones(ph []Phase) []components.Tone {
	out := make([]components.Tone, len(ph))
	for i, p := range ph {
		out[i] = p.Tone
	}
	return out
}

func TestPhases(t *testing.T) {
	const (
		P  = components.TonePending
		R  = components.ToneRunning
		D  = components.ToneDone
		F  = components.ToneFailed
		RV = components.ToneReview
	)
	full := []Block{
		userText("u"),
		blk("r1", KindTool, StatusDone, "读取 a.md", 18),
		blk("th", KindThinking, StatusDone, "", 1200),
		mainText("c1", StatusDone),
		blk("r2", KindTool, StatusDone, "读取 settings.go", 30),
		blk("w", KindTool, StatusDone, "写入 catalog.go", 60),
		mainText("c2", StatusDone),
		blk("s1", KindSubagent, StatusDone, "explore", 0),
		blk("s2", KindSubagent, StatusStreaming, "worker", 0),
		mainText("c3", StatusStreaming),
	}
	cases := []struct {
		name      string
		blocks    []Block
		state     TaskState
		truncated bool
		where     []PhaseID
		tones     []components.Tone
		current   PhaseID // -1 表示没有当前阶段
		meta      map[PhaseID]string
		skipped   []PhaseID
	}{
		{
			name: "空会话运行中停在理解", blocks: nil, state: StateRunning,
			where: []PhaseID{}, tones: []components.Tone{R, P, P, P, P, P}, current: PhaseUnderstand,
			meta: map[PhaseID]string{PhaseUnderstand: "进行中", PhaseExecute: ""},
		},
		{
			name: "结论后的读取进入执行，委派中有子代理未返回", blocks: full, state: StateRunning,
			where: []PhaseID{0, 0, 0, 0, 1, 1, 1, 2, 2, 2},
			tones: []components.Tone{D, D, R, P, P, P}, current: PhaseDelegate,
			meta: map[PhaseID]string{PhaseUnderstand: "1.2 s", PhaseDelegate: "1/2 返回"},
		},
		{
			name: "子代理都返回后的正文进入汇总",
			blocks: []Block{
				userText("u"), blk("t", KindTool, StatusDone, "运行 go test", 4200),
				blk("s", KindSubagent, StatusDone, "审查", 0), mainText("m", StatusDone),
			},
			state: StateRunning, where: []PhaseID{0, 1, 2, 3},
			tones: []components.Tone{D, D, D, R, P, P}, current: PhaseSummarize,
			meta: map[PhaseID]string{PhaseExecute: "4.2 s", PhaseDelegate: "1 步", PhaseSummarize: "进行中"},
		},
		{
			name:   "没有委派时跳过委派，待验收",
			blocks: []Block{userText("u"), blk("t", KindTool, StatusDone, "写入 a.md", 0), mainText("m", StatusDone)},
			state:  StateReady, where: []PhaseID{0, 1, 1},
			tones: []components.Tone{D, D, P, P, D, RV}, current: PhaseAccept,
			meta:    map[PhaseID]string{PhaseUnderstand: "完成", PhaseDelegate: "跳过", PhaseDeliver: "已交付", PhaseAccept: "等你确认"},
			skipped: []PhaseID{PhaseDelegate, PhaseSummarize},
		},
		{
			name:   "已验收全部完成",
			blocks: []Block{userText("u"), blk("th", KindThinking, StatusDone, "", 0), mainText("m", StatusDone)},
			state:  StateAccepted, where: []PhaseID{0, 0, 0},
			tones: []components.Tone{D, P, P, P, D, D}, current: -1,
			meta: map[PhaseID]string{PhaseUnderstand: "1 步", PhaseAccept: "已验收"},
		},
		{
			name:   "需要处理时当前阶段失败",
			blocks: []Block{userText("u"), blk("t", KindTool, StatusFailed, "运行 build", 0)},
			state:  StateNeedsAttention, where: []PhaseID{0, 1},
			tones: []components.Tone{D, F, P, P, P, P}, current: PhaseExecute,
			meta: map[PhaseID]string{PhaseExecute: "失败"},
		},
		{
			name:   "已停止",
			blocks: []Block{userText("u"), blk("t", KindTool, StatusStopped, "运行 build", 0)},
			state:  StateStopped, where: []PhaseID{0, 1},
			tones: []components.Tone{D, P, P, P, P, P}, current: PhaseExecute,
			meta: map[PhaseID]string{PhaseExecute: "已停止"},
		},
		{
			name:   "断线标可能缺失，不补画",
			blocks: []Block{userText("u"), blk("t", KindTool, StatusDone, "运行 build", 0)},
			state:  StateRunning, truncated: true, where: []PhaseID{0, 1},
			tones: []components.Tone{D, R, P, P, P, P}, current: PhaseExecute,
			meta: map[PhaseID]string{PhaseExecute: "进行中 · 可能缺失", PhaseUnderstand: "完成"},
		},
		{
			name: "汇总后的工具留在汇总",
			blocks: []Block{
				blk("s", KindSubagent, StatusDone, "a", 0), mainText("m", StatusDone),
				blk("t", KindTool, StatusDone, "读取 x", 0),
			},
			state: StateRunning, where: []PhaseID{2, 3, 3},
			tones: []components.Tone{P, P, D, R, P, P}, current: PhaseSummarize,
			skipped: []PhaseID{PhaseUnderstand, PhaseExecute},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ph := Phases(c.blocks, c.state, c.truncated)
			if len(ph) != 6 {
				t.Fatalf("应返回 6 个阶段，得到 %d", len(ph))
			}
			for i, p := range ph {
				if p.Name != PhaseNames[i] || p.ID != PhaseID(i) {
					t.Fatalf("阶段 %d 名称/序号不对: %+v", i, p)
				}
			}
			if got := phaseOf(ph, len(c.blocks)); !slices.Equal(got, c.where) {
				t.Errorf("块所在阶段 = %v, want %v", got, c.where)
			}
			if got := tones(ph); !slices.Equal(got, c.tones) {
				t.Errorf("阶段状态 = %v, want %v", got, c.tones)
			}
			cur := PhaseID(-1)
			for _, p := range ph {
				if p.Current {
					if cur != -1 {
						t.Errorf("出现多个当前阶段")
					}
					cur = p.ID
				}
			}
			if cur != c.current {
				t.Errorf("当前阶段 = %d, want %d", cur, c.current)
			}
			for id, want := range c.meta {
				if ph[id].Meta != want {
					t.Errorf("阶段 %s 说明 = %q, want %q", id.Name(), ph[id].Meta, want)
				}
			}
			for _, id := range c.skipped {
				if !ph[id].Skipped {
					t.Errorf("阶段 %s 应为跳过", id.Name())
				}
			}
			missing := 0
			for _, p := range ph {
				if p.MaybeMissing {
					missing++
				}
			}
			if c.truncated != (missing == 1) {
				t.Errorf("truncated=%v 时可能缺失的阶段数 = %d", c.truncated, missing)
			}
		})
	}
}

func TestPhaseDigestAndApprovals(t *testing.T) {
	blocks := []Block{
		userText("u"),
		blk("r1", KindTool, StatusDone, "读取 a", 0),
		blk("r2", KindTool, StatusDone, "读取 b", 0),
		blk("th", KindThinking, StatusDone, "", 0),
		mainText("c", StatusDone),
		blk("w", KindTool, StatusStreaming, "写入 c", 0),
	}
	ph := Phases(blocks, StateRunning, false)
	if ph[0].Steps != 3 || ph[0].Digest != "读取 2 · 思考 1" {
		t.Errorf("理解阶段步骤/摘要 = %d %q", ph[0].Steps, ph[0].Digest)
	}
	if !ph[0].Equal(ph[0]) || ph[0].Equal(ph[1]) {
		t.Error("Equal 判断不对")
	}
	got := WithApprovals(ph, 1, StateRunning)
	if got[1].Tone != components.ToneNeedsMe || got[1].Meta != "等待审批" {
		t.Errorf("审批叠加 = %v %q", got[1].Tone, got[1].Meta)
	}
	if ph[1].Tone != components.ToneRunning {
		t.Error("WithApprovals 不应改写入参")
	}
	if WithApprovals(ph, 1, StateReady)[1].Tone != components.ToneRunning {
		t.Error("非运行中不叠加审批")
	}
	if l := got[1].Label(); l != "阶段 2 执行：需要我 · 等待审批" {
		t.Errorf("可访问名 = %q", l)
	}
	if DetailPhases(nil) != nil {
		t.Error("nil 快照应返回 nil")
	}
}
