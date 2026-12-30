package components

import (
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func openKit(t *testing.T, view func(), w, h float32) *ui.Tester {
	t.Helper()
	return ui.NewTester(func() {
		ApplyFluent(ui.Current(), false)
		view()
	}, w, h)
}

// settle 推进到所有过渡静止，并确认静止后不再请求帧。
func settle(t *testing.T, tt *ui.Tester, what string) {
	t.Helper()
	tt.Advance(600 * time.Millisecond)
	if tt.Animating() {
		t.Errorf("%s：600 ms 后仍在动画", what)
	}
	before := tt.Stats().Frames
	tt.Advance(time.Second)
	if n := tt.Stats().Frames - before; n != 0 {
		t.Errorf("%s：静止后又画了 %d 帧", what, n)
	}
}

func TestIconsParse(t *testing.T) {
	names := IconNames()
	if len(names) < 40 {
		t.Fatalf("图标太少: %d", len(names))
	}
	for _, n := range names {
		if IconSVG(n) == nil {
			t.Errorf("图标 %q 解析失败", n)
		}
	}
	if IconSVG("不存在") != IconSVG(IconInfo) {
		t.Error("未知图标应回退为信息图标")
	}
}

// TestButtonsAndMotion：三型按钮 + 危险按钮可访问、可点；悬停/按下触发短过渡，静止后停帧；
// 减少动效下同样很快静止。
func TestButtonsAndMotion(t *testing.T) {
	clicks := map[string]int{}
	on := func(n string) func() { return func() { clicks[n]++ } }
	tt := openKit(t, func() {
		ui.Row().Style(HRow).Children(func() {
			AccentButton("开始任务", on("accent"))
			Button("取消", on("standard"))
			SubtleButton("设置", on("subtle"))
			DangerButton("确认永久允许", on("danger"))
			IconButton("更多", IconMore, on("icon"))
			ButtonOf(ButtonAccent, "发送", IconSend, on("send"))
		})
	}, 900, 120)
	defer tt.Close()
	for _, n := range []string{"开始任务", "取消", "设置", "确认永久允许", "更多", "发送"} {
		if _, ok := tt.AccessByRole(ui.RoleButton, n); !ok {
			t.Errorf("缺少按钮 %q", n)
		}
		if err := tt.Click(n); err != nil {
			t.Errorf("点击 %q: %v", n, err)
		}
	}
	if len(clicks) != 6 {
		t.Errorf("点击没有全部触发: %v", clicks)
	}
	settle(t, tt, "点击后")

	r, ok := tt.Find("开始任务")
	if !ok {
		t.Fatal("找不到主按钮")
	}
	tt.MoveTo(ui.Point{X: r.X + r.W/2, Y: r.Y + r.H/2})
	tt.Advance(16 * time.Millisecond)
	if !tt.Animating() {
		t.Error("悬停应有颜色过渡")
	}
	settle(t, tt, "悬停")

	tt.SetReduceMotion(true)
	tt.MoveTo(ui.Point{X: 5, Y: 110})
	tt.Advance(16 * time.Millisecond)
	settle(t, tt, "减少动效下离开")
	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("未跟踪的读取: %v", u)
	}
}

// TestExpander：卡片式与行内式都由 label 命名、展开时才创建内容、收起后在离场时长内移除；
// 箭头旋转与高度收放都会静止。
func TestExpander(t *testing.T) {
	cardOpen, inlineOpen := ui.NewSignal(false), ui.NewSignal(false)
	tt := openKit(t, func() {
		ui.Column().Children(func() {
			Expander(cardOpen, "高级选项", func() { Caption("2 项") }, func() { BodyText("卡片内容") })
			InlineExpander(inlineOpen, "运行 go test", func() { Status("已完成", ToneDone) }, func() { BodyText("行内内容") })
		})
	}, 600, 400)
	defer tt.Close()
	for _, c := range []struct {
		label, body string
		open        *ui.Signal[bool]
	}{{"高级选项", "卡片内容", cardOpen}, {"运行 go test", "行内内容", inlineOpen}} {
		if tt.HasText(c.body) {
			t.Fatalf("%s 默认不应展开", c.label)
		}
		if _, ok := tt.AccessByRole(ui.RoleDisclosure, c.label); !ok {
			t.Errorf("%s 不是展开控件", c.label)
		}
		if err := tt.Click(c.label); err != nil {
			t.Fatal(err)
		}
		tt.Advance(16 * time.Millisecond)
		if !c.open.Peek() || !tt.HasText(c.body) {
			t.Fatalf("%s 展开后没有内容", c.label)
		}
		if !tt.Animating() {
			t.Errorf("%s 展开应有过渡", c.label)
		}
		settle(t, tt, c.label+" 展开")
		if err := tt.Click(c.label); err != nil {
			t.Fatal(err)
		}
		tt.Advance(DurationExit + 60*time.Millisecond)
		if tt.HasText(c.body) {
			t.Errorf("%s 收起后内容仍在", c.label)
		}
		settle(t, tt, c.label+" 收起")
	}
	tt.SetReduceMotion(true)
	cardOpen.Set(true)
	tt.Advance(16 * time.Millisecond)
	if !tt.HasText("卡片内容") {
		t.Error("减少动效下展开应立即可见")
	}
	settle(t, tt, "减少动效展开")
}

// TestInfoBarAndBadges：InfoBar 出现淡入、消失淡出；计数徽标跟随信号；状态胶囊颜色过渡后静止。
func TestInfoBarAndBadges(t *testing.T) {
	show := ui.NewSignal(false)
	count := ui.NewSignal(1)
	tone := ui.NewSignal(ToneRunning)
	tt := openKit(t, func() {
		ui.Column().Style(s.Gap(SpaceS), s.Padding(SpaceM)).Children(func() {
			ui.Show(show.Get, func() {
				InfoBar(ToneNeedsMe, "需要审批 · 1 项", InfoBarParts{
					Message: func() { InfoMessage("将更新 docs/发布清单.md") },
					Actions: func() { AccentButton("允许一次", func() {}) },
				})
			})
			InfoBar(TonePending, "尚未配置模型", InfoBarParts{Inline: true, Actions: func() { Button("打开设置", func() {}) }})
			CountBadge(count.Get, ToneNeedsMe, true)
			DynamicStatusBadge(func() string { return tone.Get().Name() }, tone.Get)
			StatusBadge("待验收", ToneReview)
			Badge("当前默认", ToneDone)
			Tag("本地")
			ProgressBar(func() float64 { return 0.4 }, ToneRunning, "上传进度")
		})
	}, 700, 500)
	defer tt.Close()
	settle(t, tt, "初始")
	show.Set(true)
	tt.Advance(16 * time.Millisecond)
	if !tt.HasText("需要审批 · 1 项") || !tt.Animating() {
		t.Error("InfoBar 出现应带淡入")
	}
	settle(t, tt, "InfoBar 出现")
	show.Set(false)
	tt.Advance(DurationExit + 60*time.Millisecond)
	if tt.HasText("需要审批 · 1 项") {
		t.Error("InfoBar 离场后仍在")
	}
	count.Set(12)
	tt.Advance(16 * time.Millisecond)
	if !tt.HasText("12") {
		t.Errorf("计数没有更新: %q", tt.Texts())
	}
	tone.Set(ToneDone)
	tt.Advance(16 * time.Millisecond)
	if !tt.HasText("完成") || !tt.Animating() {
		t.Error("状态切换应换文字并有颜色过渡")
	}
	settle(t, tt, "状态切换")
	if _, ok := tt.AccessByRole(ui.RoleProgress, "上传进度"); !ok {
		t.Error("进度条缺可访问名")
	}
}

// TestSegmentedAndSelector：分段控件与 SelectorBar 是单选组，点击切换，选中块滑动后静止。
func TestSegmentedAndSelector(t *testing.T) {
	seg, bar := ui.NewSignal(0), ui.NewSignal(0)
	tt := openKit(t, func() {
		ui.Column().Children(func() {
			Segmented(seg, "思考强度", "默认", "低", "中", "高")
			SelectorBar(bar, "设置分区", "模型连接", "审批", "关于")
		})
	}, 600, 200)
	defer tt.Close()
	if _, ok := tt.AccessByRole(ui.RoleRadioGroup, "思考强度"); !ok {
		t.Error("分段控件应是单选组")
	}
	if err := tt.Click("高"); err != nil {
		t.Fatal(err)
	}
	if seg.Peek() != 3 {
		t.Errorf("分段选中 = %d", seg.Peek())
	}
	settle(t, tt, "分段滑动")
	if err := tt.Click("关于"); err != nil {
		t.Fatal(err)
	}
	if bar.Peek() != 2 {
		t.Errorf("SelectorBar 选中 = %d", bar.Peek())
	}
	settle(t, tt, "SelectorBar 滑动")
}

// TestDrawerAndHiddenWindow：抽屉滑入/滑出；窗口隐藏时即使有过渡也不画帧。
func TestDrawerAndHiddenWindow(t *testing.T) {
	open := ui.NewSignal(false)
	tt := openKit(t, func() {
		ui.ZStack().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			BodyText("主内容")
			Drawer(open.Get, DrawerOptions{Width: 300, Smoke: true, OnDismiss: func() { open.Set(false) }, Label: "检查器抽屉"}, func() {
				BodyText("抽屉内容")
			})
		})
	}, 900, 500)
	defer tt.Close()
	open.Set(true)
	tt.Advance(16 * time.Millisecond)
	if !tt.HasText("抽屉内容") || !tt.Animating() {
		t.Error("抽屉应滑入")
	}
	settle(t, tt, "抽屉打开")
	tt.ClickAt(ui.Point{X: 100, Y: 250}) // 点遮罩关闭
	tt.Advance(DurationExit + 80*time.Millisecond)
	if open.Peek() || tt.HasText("抽屉内容") {
		t.Error("点遮罩应关闭抽屉")
	}
	settle(t, tt, "抽屉关闭")

	// 对照：可见时打开抽屉，弹簧会连续请求十几帧。
	open.Set(true)
	before := tt.Stats().Frames
	tt.Advance(time.Second)
	visible := tt.Stats().Frames - before
	open.Set(false)
	settle(t, tt, "对照关闭")

	// 隐藏时同样的变化只做信号落地的 1–2 帧，不逐帧推进动画。
	tt.SetWindowHidden(true)
	open.Set(true)
	before = tt.Stats().Frames
	tt.Advance(time.Second)
	hidden := tt.Stats().Frames - before
	if hidden > 2 || hidden >= visible {
		t.Errorf("窗口隐藏时画了 %d 帧（可见时 %d 帧）", hidden, visible)
	}
	t.Logf("抽屉动画帧数：可见 %d，隐藏 %d", visible, hidden)
}
