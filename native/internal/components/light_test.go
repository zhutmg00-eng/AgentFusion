package components

import (
	"image/color"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// 光效与界面质感（docs/product-update/04-light-polish.md）的组件层测试：
// 降级开关顺序、动效时长区间、环境光的绘制与缓存重建条件、输入盒聚焦光/键盘环、
// 发送按钮渐变与状态、状态点柔光、产物卡材质。色值层次表与对比度见 theme_test.go。

// px 取 (x, y) 的像素（scale 1 下 DIP = px）。
func px(t *testing.T, tt *ui.Tester, x, y int) color.RGBA {
	t.Helper()
	return tt.Image().RGBAAt(x, y)
}

// bluish 是像素的蓝倾向（B−R），用来对照「有没有叠上偏蓝的光」。
func bluish(c color.RGBA) int { return int(c.B) - int(c.R) }

// TestEffectsDegradationOrder：性能不足时依次关闭 大面积环境光 → 远层阴影 → 位移动画；
// 焦点环与状态文字（尺寸/描边令牌）不随档次变化；高对比关闭一切装饰光。
func TestEffectsDegradationOrder(t *testing.T) {
	want := []struct {
		level            EffectsLevel
		ambient, far, mv bool
	}{
		{EffectsFull, true, true, true},
		{EffectsNoAmbient, false, true, true},
		{EffectsNoFar, false, false, true},
		{EffectsNoMotion, false, false, false},
	}
	if len(EffectsLevels) != len(want) {
		t.Fatalf("EffectsLevels 应有 4 档，得到 %d", len(EffectsLevels))
	}
	for i, w := range want {
		if EffectsLevels[i] != w.level {
			t.Fatalf("降级顺序第 %d 档 = %v", i, EffectsLevels[i])
		}
		if got := w.level.AmbientLight(); got != w.ambient {
			t.Errorf("%v：环境光 = %v，应为 %v", w.level, got, w.ambient)
		}
		if got := w.level.FarShadow(); got != w.far {
			t.Errorf("%v：远层阴影 = %v，应为 %v", w.level, got, w.far)
		}
		if got := w.level.MotionPose(); got != w.mv {
			t.Errorf("%v：位移动画 = %v，应为 %v", w.level, got, w.mv)
		}
	}
	// 焦点环与状态文字在任何档次都保留：环宽与状态点直径是常量，不随档次读取。
	for _, th := range []*ui.Theme{FluentLight(), FluentDark()} {
		if th.FocusRingWidth != FocusRingWidth || FocusRingWidth != 2 {
			t.Errorf("键盘焦点环应为 2 DIP 实线，得到 %v", th.FocusRingWidth)
		}
	}
	if DotSize != 8 {
		t.Errorf("状态点直径应为 8 DIP，得到 %v", DotSize)
	}

	// 每一档下 Effects 的开关与档次一致；高对比叠加后装饰光全关、位移照旧。
	// 开关在 Effect 里读（信号与 Preferences 都是响应式），快照回测试断言。
	var e *Effects
	var snap struct{ ambient, far, mv, decor, hc bool }
	tt := ui.NewTester(func() {
		e = NewEffects(nil)
		ui.Effect(func() {
			snap.ambient, snap.far, snap.mv = e.AmbientLightOn(), e.FarShadowOn(), e.MotionPoseOn()
			snap.decor, snap.hc = e.DecorLightOn(), e.HighContrastOn()
		})
		ui.Text("x")
	}, 100, 100)
	defer tt.Close()
	tt.Frame()
	for _, w := range want {
		e.SetLevel(w.level)
		tt.Frame()
		if e.Level() != w.level {
			t.Fatalf("SetLevel(%v) 没有生效", w.level)
		}
		if snap.ambient != w.ambient {
			t.Errorf("%v AmbientLightOn = %v", w.level, snap.ambient)
		}
		if snap.far != w.far {
			t.Errorf("%v FarShadowOn = %v", w.level, snap.far)
		}
		if snap.mv != w.mv {
			t.Errorf("%v MotionPoseOn = %v", w.level, snap.mv)
		}
		if !snap.decor {
			t.Errorf("%v 装饰光（近层柔光/高光/状态点柔光）不应随性能降级关闭", w.level)
		}
	}
	// 高对比：装饰光、环境光、远影全关；位移动画档次不受影响（MyGo 的 ReduceMotion 另行处理）。
	e.SetLevel(EffectsFull)
	tt.SetPreferences(ui.Preferences{HighContrast: true})
	tt.Frame()
	if !snap.hc || snap.decor || snap.ambient || snap.far {
		t.Error("高对比应开启标志并关闭一切装饰光")
	}
	if !snap.mv {
		t.Error("高对比不改位移动画档次")
	}
}

// TestMotionDurationRanges：04-light-polish §03 的五组动效时长都落在文档区间内（第一版取下限），
// 过渡与属性包接线到这些常量。
func TestMotionDurationRanges(t *testing.T) {
	type rng struct {
		name     string
		got      time.Duration
		lo, hi   time.Duration
	}
	for _, r := range []rng{
		{"输入框聚焦", DurationFocus, 180 * time.Millisecond, 220 * time.Millisecond},
		{"发送按钮按压", DurationPress, 90 * time.Millisecond, 130 * time.Millisecond},
		{"开始/结束工作", DurationWorkState, 150 * time.Millisecond, 180 * time.Millisecond},
		{"新产物出现", DurationArtifact, 180 * time.Millisecond, 220 * time.Millisecond},
		{"打开预览", DurationPreview, 220 * time.Millisecond, 280 * time.Millisecond},
	} {
		if r.got < r.lo || r.got > r.hi {
			t.Errorf("%s时长 %v 不在 [%v, %v]", r.name, r.got, r.lo, r.hi)
		}
	}
	// 弹簧周期折算的感知时长（0.75×周期走完 95%）也要落在区间内。
	perceived := func(a ui.Animation) time.Duration {
		return time.Duration(float64(a.Spring.Duration) * 0.75)
	}
	if p := perceived(SpringPress); p < 90*time.Millisecond || p > 130*time.Millisecond {
		t.Errorf("按压弹簧感知时长 %v 不在 90–130 ms", p)
	}
	if p := perceived(SpringPreview); p < 220*time.Millisecond || p > 280*time.Millisecond {
		t.Errorf("预览弹簧感知时长 %v 不在 220–280 ms", p)
	}
	// 过渡接线：聚焦（描边与柔光同步，180 ms）、按压（颜色+阴影+缩放）、工作状态
	// （150 ms、负 ExitDuration = 完成/失败/停止立即取消运行光）、新产物（180 ms + 4 DIP）、预览。
	if TrFocusHalo.Animation.Duration != DurationFocus || !TrFocusHalo.Colors || !TrFocusHalo.Shadow {
		t.Errorf("TrFocusHalo 应为 %v 且描边与阴影同步", DurationFocus)
	}
	if TrPress.Animation.Spring.Duration != SpringPress.Spring.Duration || !TrPress.Pose || !TrPress.Shadow {
		t.Error("TrPress 应走 SpringPress 且含阴影与缩放")
	}
	if TrWorkState.Animation.Duration != DurationWorkState || TrWorkState.ExitDuration >= 0 {
		t.Error("TrWorkState 应为 150 ms 且离场立即")
	}
	if TrArtifact.Animation.Duration != DurationArtifact || !TrArtifact.Pose {
		t.Error("TrArtifact 应为 180 ms 且带位移")
	}
	if TrPreview.Animation.Spring.Duration != SpringPreview.Spring.Duration || !TrPreview.Pose {
		t.Error("TrPreview 应走 SpringPreview 且带位移")
	}
	if PressScale != 0.97 || AppearOffsetY != 4 {
		t.Errorf("按压 0.97 / 上移 4 DIP，得到 %v / %v", PressScale, AppearOffsetY)
	}
	if MotionArtifact != MotionAppear {
		t.Error("MotionArtifact 应与 MotionAppear 同规格（历史回放不重播由视图接线）")
	}
}

// ambientView 是空白新对话页的最小骨架：ZStack 底层放环境光（固定定位便于像素采样），
// 上面一段会「流式更新」的文字。glow 矩形：Left 100、Top 140、600×280（按 ContentWidth 缩放）。
func ambientView(stream *ui.Signal[string], cw *ui.Signal[float32]) {
	ui.ZStack().Style(s.Width(s.Fill), s.Height(s.Fill), s.Background(MicaColor)).Children(func() {
		glow := AmbientLight(AmbientLightOptions{ContentWidth: cw.Get})
		glow.Style(s.Position(s.Absolute), s.Top(140), s.Left(100))
		ui.Text(stream.Get).Style(MetaText, s.Position(s.Absolute), s.Top(500), s.Left(24), s.NoWrap(true))
	})
}

// TestAmbientLightPaintAndCache：环境光以输入区为中心画椭圆径向渐变（近缘透明），
// 明暗两套各有着色；降级第 1 档与高对比不画；窄窗口随内容区缩放；
// 缓存只在 尺寸/主题/缩放 变化时重建，流式文字更新不重画光源层；静止零帧。
func TestAmbientLightPaintAndCache(t *testing.T) {
	stream := ui.NewSignal("流式第一段")
	cw := ui.NewSignal(float32(760))
	tt := openKit(t, func() { ambientView(stream, cw) }, 800, 600)
	defer tt.Close()
	defer LightEffects.SetLevel(EffectsFull)
	settle(t, tt, "初始")

	cx, cy := 400, 280 // 椭圆中心（固定定位）
	ctrl := px(t, tt, 20, 560)
	center := px(t, tt, cx, cy)
	if bluish(center)-bluish(ctrl) < 2 {
		t.Errorf("浅色环境光中心应比背景偏蓝：中心 %v，对照 %v", center, ctrl)
	}
	// 近缘透明：椭圆四缘回到背景。
	for _, p := range [][2]int{{cx, 142}, {cx, 418}, {102, cy}, {698, cy}} {
		if e := px(t, tt, p[0], p[1]); absInt(bluish(e)-bluish(ctrl)) > 2 {
			t.Errorf("椭圆近缘 (%d,%d) 应透明：%v vs 对照 %v", p[0], p[1], e, ctrl)
		}
	}

	// 深色主题：中心偏蓝的提亮方向相反（#568FCA@6% 提亮）。
	tt.SetDark(true)
	settle(t, tt, "切深色")
	dctrl, dcenter := px(t, tt, 20, 560), px(t, tt, cx, cy)
	if int(dcenter.B)-int(dctrl.B) < 3 {
		t.Errorf("深色环境光中心应提亮偏蓝：中心 %v，对照 %v", dcenter, dctrl)
	}
	tt.SetDark(false)
	settle(t, tt, "回浅色")

	// 流式文字更新：只重画文字，光源层不重建（Stats().Layers 不增）。
	base := tt.Stats().Layers
	stream.Set("流式第二段，还在继续")
	tt.Advance(16 * time.Millisecond)
	if n := tt.Stats().Layers - base; n != 0 {
		t.Errorf("流式文字更新重画了 %d 层光源缓存，应为 0", n)
	}
	if !tt.HasText("流式第二段，还在继续") {
		t.Fatal("流式文字没有更新")
	}

	// 窄窗口：内容区变窄 → 椭圆等比缩小（宽 600→300，左缘固定 100 → 中心移到 250），
	// 旧右半不再着色，缓存重建。
	cw.Set(300)
	tt.Advance(16 * time.Millisecond)
	settle(t, tt, "窄窗口缩放")
	if n := tt.Stats().Layers - base; n < 1 {
		t.Error("内容区宽度变化应重建光源缓存")
	}
	if e := bluish(px(t, tt, 250, 210)) - bluish(px(t, tt, 20, 560)); e < 2 {
		t.Error("缩放后椭圆中心（250,210）仍应着色")
	}
	if e := bluish(px(t, tt, 560, cy)) - bluish(px(t, tt, 20, 560)); absInt(e) > 2 {
		t.Error("缩放后旧椭圆右缘不应再着色")
	}
	cw.Set(760)
	settle(t, tt, "恢复宽度")

	// 主题与缩放变化都重建缓存。
	before := tt.Stats().Layers
	tt.SetDark(true)
	tt.Advance(16 * time.Millisecond)
	if n := tt.Stats().Layers - before; n < 1 {
		t.Error("主题变化应重建光源缓存")
	}
	before = tt.Stats().Layers
	tt.SetScale(1.5)
	tt.Advance(16 * time.Millisecond)
	if n := tt.Stats().Layers - before; n < 1 {
		t.Error("缩放变化应重建光源缓存")
	}
	tt.SetScale(1)
	settle(t, tt, "回到 1×")

	// 降级第 1 档：大面积环境光关闭，中心回到背景。
	LightEffects.SetLevel(EffectsNoAmbient)
	tt.Advance(16 * time.Millisecond)
	settle(t, tt, "关闭环境光")
	if e := bluish(px(t, tt, cx, cy)) - bluish(px(t, tt, 20, 560)); absInt(e) > 2 {
		t.Error("降级第 1 档应关闭大面积环境光")
	}
	LightEffects.SetLevel(EffectsFull)
	settle(t, tt, "恢复全效")

	// 高对比：装饰光全关。
	tt.SetPreferences(ui.Preferences{HighContrast: true})
	settle(t, tt, "高对比")
	if e := bluish(px(t, tt, cx, cy)) - bluish(px(t, tt, 20, 560)); absInt(e) > 2 {
		t.Error("高对比应关闭环境光")
	}
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// TestInputFocusGlowAndRing：输入盒聚焦时描边加深 + 近/远柔光同步淡入（180 ms）；
// 键盘焦点画 2 DIP 实线环、点击聚焦只有柔光；鼠标离开但焦点仍在时保持；
// 失焦过渡回中性后静止（禁止闪动）；降级第 2 档远光消失、近光与环保留；高对比只留描边与环。
func TestInputFocusGlowAndRing(t *testing.T) {
	focusBox := func() {
		var ta *ui.TextAreaElement
		wrap := ui.Column().Style(
			RingSurface, s.Width(300), s.Shrink(0),
		).Children(func() {
			ui.Column().Style(
				InputSurface, s.Padding(SpaceM), s.Width(s.Fill),
			).Children(func() {
				ta = ui.TextArea(ui.NewSignal("")).Lines(1, 3)
				ta.Label("补充要求")
				ta.Style(s.Width(s.Fill))
			})
		})
		wrap.Style(InputFocusRing(ta))
	}
	tt := openKit(t, func() {
		ui.ZStack().Style(s.Width(s.Fill), s.Height(s.Fill), s.Background(MicaColor)).Children(focusBox)
	}, 600, 400)
	defer tt.Close()
	defer LightEffects.SetLevel(EffectsFull)

	// 聚焦期间输入光标会周期性闪烁，只断言过渡结束（Animating），不断言零帧；
	// 失焦后（光标消失）才用完整 settle。
	still := func(what string) {
		t.Helper()
		tt.Advance(600 * time.Millisecond)
		if tt.Animating() {
			t.Errorf("%s：600 ms 后仍在动画", what)
		}
	}

	ta, ok := tt.Find("补充要求")
	if !ok {
		t.Fatal("找不到输入框")
	}
	boxX, boxCY := int(ta.X)-SpaceM-1, int(ta.Y+ta.H/2) // 盒左缘（含 1 DIP 描边）、垂直中心
	ctrl := px(t, tt, boxX-80, boxCY)
	// glowAt 返回盒缘外一圈柔光的最大偏蓝量（实线环是纯强调色，不算柔光）。
	// ui-polish-2 起鼠标聚焦描边本身是浅蓝灰（R > 150），只扫描边外侧，免得把描边算成柔光。
	glowAt := func() int {
		best := 0
		for _, dy := range []int{-4, 0, 4} {
			for x := boxX - 12; x <= boxX-2; x++ {
				if c := px(t, tt, x, boxCY+dy); c.R > 150 {
					if d := bluish(c) - bluish(ctrl); d > best {
						best = d
					}
				}
			}
		}
		return best
	}
	// ringAt 在盒缘附近扫一小片（±12 DIP、三行）：2 DIP 实线环是纯强调色（R 低、B 高），
	// 柔光叠加不会达到；TextArea 自身边距随主题略有出入，扫描比单点采样稳。
	ringAt := func() (color.RGBA, bool) {
		for _, dy := range []int{-4, 0, 4} {
			for x := boxX - 12; x <= boxX+6; x++ {
				if c := px(t, tt, x, boxCY+dy); c.R < 120 && c.B > 140 {
					return c, true
				}
			}
		}
		return px(t, tt, boxX-2, boxCY), false
	}

	// 键盘聚焦：环 + 柔光一起出现，180 ms 内完成。
	if err := tt.Focus("补充要求"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(16 * time.Millisecond)
	if !tt.Animating() {
		t.Error("聚焦应有 180 ms 的描边与柔光过渡")
	}
	still("键盘聚焦")
	if ring, ok := ringAt(); !ok {
		t.Errorf("键盘焦点应是 2 DIP 强调色实线环，盒缘像素 %v", ring)
	}
	if glowAt() < 4 {
		t.Error("聚焦柔光应使盒缘偏蓝")
	}

	// 鼠标离开但焦点仍在：柔光保持（挂在 FocusWithin，不挂 Hover）。
	tt.MoveTo(ui.Point{X: 30, Y: 30})
	still("鼠标离开")
	if !tt.Focused("补充要求") {
		t.Fatal("焦点丢失")
	}
	if glowAt() < 4 {
		t.Error("鼠标离开但焦点仍在时，柔光应保持")
	}

	// 点击聚焦（非键盘）：只有柔光，没有实线环（R 通道仍接近背景，不变成强调色）。
	tt.SetFocused(false)
	settle(t, tt, "失焦")
	if err := tt.Click("补充要求"); err != nil {
		t.Fatal(err)
	}
	still("点击聚焦")
	if glowAt() < 4 {
		t.Error("点击聚焦后柔光应在")
	}
	if r, ok := ringAt(); ok {
		t.Errorf("点击聚焦不应画键盘实线环：%v", r)
	}

	// 降级第 2 档：远光关闭，近光与实线环保留。走真实的失焦→键盘聚焦流
	//（环的外包盒绑定虽支持原地模态翻转，真实焦点流更贴近用户操作）。
	LightEffects.SetLevel(EffectsNoFar)
	tt.SetFocused(false)
	settle(t, tt, "降级档失焦")
	if err := tt.Focus("补充要求"); err != nil {
		t.Fatal(err)
	}
	still("降级后键盘聚焦")
	nofar := glowAt()
	LightEffects.SetLevel(EffectsFull)
	still("回全效")
	if both := glowAt(); both < nofar+2 {
		t.Errorf("远光应叠加在近光上：全效 %d vs 无远光 %d", both, nofar)
	}
	if _, ok := ringAt(); !ok {
		t.Error("降级第 2 档焦点环应保留")
	}

	// 高对比：柔光全关、描边加深与环保留。
	tt.SetPreferences(ui.Preferences{HighContrast: true})
	still("高对比")
	if glowAt() > 3 {
		t.Error("高对比不应画聚焦柔光")
	}
	if _, ok := ringAt(); !ok {
		t.Error("高对比应保留可辨认的焦点环")
	}
	tt.SetPreferences(ui.Preferences{HighContrast: false})
	still("恢复对比")

	// 失焦：回到中性描边，过渡后静止（光标消失，可断言零帧、不闪动）。
	tt.SetFocused(false)
	tt.Advance(16 * time.Millisecond)
	if !tt.Animating() {
		t.Error("失焦应有回中性的过渡")
	}
	settle(t, tt, "失焦")
	if glowAt() > 3 {
		t.Error("失焦后盒缘应回中性")
	}
}

// TestSendButtonGradientAndStates：32 DIP 圆形；浅色渐变 #387FBE→#2D6CA8 自上而下、
// 顶部 1 DIP 高光、静止浅影；点击触发并静止；禁用移除高光与阴影。
func TestSendButtonGradientAndStates(t *testing.T) {
	clicked := ui.NewSignal(false)
	var send ui.Element
	tt := openKit(t, func() {
		send = RoundButton("发送", IconSend, true, func() { clicked.Set(true) })
	}, 200, 200)
	defer tt.Close()

	r, ok := tt.Find("发送")
	if !ok {
		t.Fatal("找不到发送按钮")
	}
	if r.W != SendButtonSize || r.H != SendButtonSize {
		t.Fatalf("发送按钮应为 %v DIP 圆形，得到 %v×%v", SendButtonSize, r.W, r.H)
	}
	cx, top, bot := int(r.X+r.W/2), int(r.Y)+1, int(r.Y+r.H)-2
	settle(t, tt, "初始")

	// 渐变：上半比下半亮（同一点列上比较，避开中间的箭头图标）。
	upper, lower := px(t, tt, cx, top+6), px(t, tt, cx, bot-6)
	if upper.B-lower.B < 8 || upper.R-lower.R < 5 {
		t.Errorf("渐变应自上而下变深：上 %v，下 %v", upper, lower)
	}
	// 顶部 1 DIP 高光：比渐变顶端明显更亮。
	gloss, gradTop := px(t, tt, cx, int(r.Y)), px(t, tt, cx, top+3)
	if gloss.R-gradTop.R < 20 {
		t.Errorf("顶部细高光应明显亮于渐变顶端：高光 %v，渐变 %v", gloss, gradTop)
	}
	// 静止浅影：按钮正下方比更远处略深。
	under, far := px(t, tt, cx, int(r.Y+r.H)+3), px(t, tt, cx, int(r.Y+r.H)+18)
	if under.R-far.R < 2 {
		t.Errorf("静止浅影应在按钮下方：%v vs %v", under, far)
	}

	// 点击触发；按压过渡在 130 ms 内静止。
	if err := tt.Click("发送"); err != nil {
		t.Fatal(err)
	}
	if !clicked.Peek() {
		t.Error("点击没有触发")
	}
	tt.Advance(DurationPress + 40*time.Millisecond)
	if tt.Animating() {
		t.Error("按压过渡应在按压时长内结束")
	}
	settle(t, tt, "点击后")

	// 按下时阴影变浅（结构性断言：按压影是静止影的一半透明度）。
	if sendPressShadow.Color == sendRestShadow.Color || sendPressShadow.Blur >= sendRestShadow.Blur {
		t.Errorf("按下阴影应比静止浅：%v vs %v", sendPressShadow, sendRestShadow)
	}

	// 禁用：移除高光与阴影，整体 28% 不透明。
	send.Disabled(func() bool { return true })
	settle(t, tt, "禁用")
	dGloss, dBody := px(t, tt, cx, int(r.Y)), px(t, tt, cx, top+6)
	if dGloss.R-dBody.R > 6 {
		t.Errorf("禁用态应移除顶部高光：顶 %v，身 %v", dGloss, dBody)
	}
	dUnder, dFar := px(t, tt, cx, int(r.Y+r.H)+3), px(t, tt, cx, int(r.Y+r.H)+18)
	if absInt(int(dUnder.R)-int(dFar.R)) > 2 {
		t.Errorf("禁用态应移除阴影：%v vs %v", dUnder, dFar)
	}
	enabled := gradTop
	if dBody.R-enabled.R < 40 {
		t.Errorf("禁用态应整体变淡（28%% 不透明）：禁用 %v，可用 %v", dBody, enabled)
	}
}

// TestStatusDotGlowAndWorkState：运行中状态点带 4 DIP 外侧柔光，其余状态没有；
// 开始工作 150 ms 淡入运行光，完成立即取消；长时间运行静止（无循环动画）。
func TestStatusDotGlowAndWorkState(t *testing.T) {
	tone := ui.NewSignal(TonePending)
	tt := openKit(t, func() {
		ui.ZStack().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			ui.Row().Style(HRow, s.Gap(QuietGap)).Children(func() {
				DynamicStatusDot(tone.Get, DotSize)
				ui.Text(func() string { return tone.Get().Name() }).Style(MetaText, s.NoWrap(true)).Label("状态")
			})
		})
	}, 300, 120)
	defer tt.Close()
	settle(t, tt, "初始")

	dotAt := func() (int, int) {
		r, ok := tt.Find("状态")
		if !ok {
			t.Fatal("找不到状态行")
		}
		return int(r.X) - QuietGap - DotSize/2, int(r.Y + r.H/2) // 圆点中心（文字左侧）
	}
	cx, cy := dotAt()
	ctrl := px(t, tt, 6, 6)
	edge := func() color.RGBA { return px(t, tt, cx, cy-DotSize/2-DotGlowSpread+2) } // 柔光环内

	// 未开始：没有柔光。
	if e := bluish(edge()) - bluish(ctrl); e > 2 {
		t.Errorf("未开始不应有柔光：%d", e)
	}
	// 开始工作：运行光 150 ms 淡入。
	tone.Set(ToneRunning)
	tt.Advance(16 * time.Millisecond)
	if !tt.Animating() {
		t.Error("开始工作应有 150 ms 的运行光淡入")
	}
	settle(t, tt, "运行光淡入")
	cx, cy = dotAt()
	if e := bluish(edge()) - bluish(ctrl); e < 2 {
		t.Errorf("运行中状态点应有外侧柔光：%d", e)
	}
	// 长时间运行：静止后不循环、零帧（settle 已断言），状态文字仍在。
	if !tt.HasText("运行中") {
		t.Error("状态文字应保留")
	}
	// 完成：立即取消运行光（离场无过渡），不残留蓝色。
	tone.Set(ToneDone)
	tt.Advance(16 * time.Millisecond)
	if tt.Animating() {
		t.Error("完成应立即取消运行光，不该有离场动画")
	}
	cx, cy = dotAt()
	if e := bluish(edge()) - bluish(ctrl); e > 2 {
		t.Errorf("完成后不应残留运行光：%d", e)
	}
	if !tt.HasText("完成") {
		t.Error("完成状态文字应立即切换")
	}
	settle(t, tt, "完成后")
}

// TestArtifactCardSurface：产物卡浅底分层 + 顶部 1 DIP 高光；悬停微抬（位移动画）并静止；
// 高对比换四周强描边、无高光；首次出现走 MotionArtifact（值在时长测试断言）。
func TestArtifactCardSurface(t *testing.T) {
	first := ui.NewSignal(false)
	tt := openKit(t, func() {
		ui.ZStack().Style(s.Width(s.Fill), s.Height(s.Fill), s.Background(MicaColor)).Children(func() {
			ui.Show(first.Get, func() {
				// 出现动画挂在外层（MotionArtifact），不与卡自身的 TrInteractive 抢同一条过渡。
				ui.Box().Style(MotionArtifact).Children(func() {
					ui.Column().Style(ArtifactCard, s.Padding(SpaceL), s.Width(220), s.Shrink(0)).Children(func() {
						BodyStrong("发布清单.md")
						ui.Text("18 项变更").Style(MetaText, s.NoWrap(true))
					})
				})
			})
		})
	}, 400, 300)
	defer tt.Close()
	settle(t, tt, "初始（未出现）") // 首屏挂载不触发 Enter，先静止再出现

	// 首次出现：淡入 + 上移 4 DIP，180 ms 内完成。
	first.Set(true)
	tt.Advance(16 * time.Millisecond)
	if !tt.Animating() {
		t.Error("新产物首次出现应有淡入与上移动画")
	}
	settle(t, tt, "产物出现")
	r, ok := tt.Find("发布清单.md")
	if !ok {
		t.Fatal("产物卡没有出现")
	}
	cardX, cardTopY := int(r.X)-SpaceL, int(r.Y)-SpaceL // 卡左上（含内边距）
	cx := cardX + 110

	// 浅底分层（WashColor）+ 顶部高光：顶缘比卡身亮（35% 白叠在 #F1F1F3 上 ≈ +5）。
	body, gloss := px(t, tt, cx, cardTopY+8), px(t, tt, cx, cardTopY)
	if gloss.R-body.R < 4 {
		t.Errorf("产物卡顶部应有 1 DIP 高光：顶 %v，身 %v", gloss, body)
	}
	if body.R > 246 {
		t.Errorf("产物卡应是浅底分层（Wash），得到 %v", body)
	}

	// 悬停：微抬 + 阴影（位移动画），之后静止。
	tt.MoveTo(ui.Point{X: float32(cx), Y: float32(cardTopY + 40)})
	tt.Advance(16 * time.Millisecond)
	if !tt.Animating() {
		t.Error("悬停应有微抬过渡")
	}
	settle(t, tt, "悬停")
	hover := px(t, tt, cx, cardTopY+8)
	if hover.R-body.R < 2 {
		t.Errorf("悬停应换悬停底色：%v vs %v", hover, body)
	}
	tt.MoveTo(ui.Point{X: 10, Y: 10})
	settle(t, tt, "移开")

	// 降级第 3 档：悬停只剩换色（无位移），仍可用、可静止。
	LightEffects.SetLevel(EffectsNoMotion)
	tt.MoveTo(ui.Point{X: float32(cx), Y: float32(cardTopY + 40)})
	tt.Advance(16 * time.Millisecond)
	settle(t, tt, "无位移档悬停")
	tt.MoveTo(ui.Point{X: 10, Y: 10})
	LightEffects.SetLevel(EffectsFull)
	settle(t, tt, "恢复")

	// 高对比：高光换成四周强描边（顶缘比卡身更灰更深，而不是更亮）。
	tt.SetPreferences(ui.Preferences{HighContrast: true})
	settle(t, tt, "高对比")
	hcGloss := px(t, tt, cx, cardTopY)
	hcBody := px(t, tt, cx, cardTopY+8)
	if hcGloss.R-hcBody.R > 0 {
		t.Errorf("高对比不应有顶部高光（应换强描边）：顶 %v，身 %v", hcGloss, hcBody)
	}
	tt.SetPreferences(ui.Preferences{HighContrast: false})
	settle(t, tt, "恢复对比")
}
