package components

import (
	"fmt"
	"math"
	"strconv"
	"testing"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// hexRGB 解析 #rrggbb / #rrggbbaa（忽略 alpha）。
func hexRGB(t *testing.T, h string) [3]float64 {
	t.Helper()
	if len(h) != 7 && len(h) != 9 {
		t.Fatalf("bad hex %q", h)
	}
	var out [3]float64
	for i := range 3 {
		v, err := strconv.ParseUint(h[1+2*i:3+2*i], 16, 8)
		if err != nil {
			t.Fatal(err)
		}
		out[i] = float64(v) / 255
	}
	return out
}

func luminance(c [3]float64) float64 {
	lin := func(v float64) float64 {
		if v <= 0.03928 {
			return v / 12.92
		}
		return math.Pow((v+0.055)/1.055, 2.4)
	}
	return 0.2126*lin(c[0]) + 0.7152*lin(c[1]) + 0.0722*lin(c[2])
}

func contrast(t *testing.T, fg, bg string) float64 {
	a, b := luminance(hexRGB(t, fg)), luminance(hexRGB(t, bg))
	if a < b {
		a, b = b, a
	}
	return (a + 0.05) / (b + 0.05)
}

// TestToneTextContrast：六态的状态文字在各自浅底上满足 WCAG AA 正文 4.5:1（明暗两套）。
func TestToneTextContrast(t *testing.T) {
	for _, tc := range []struct {
		name string
		p    palette
	}{{"light", light}, {"dark", dark}} {
		pairs := map[Tone][2]string{
			TonePending: {tc.p.Text2, tc.p.NeutralSoft},
			ToneNeedsMe: {tc.p.Amber, tc.p.AmberSoft},
			ToneReview:  {tc.p.Teal, tc.p.TealSoft},
			ToneDone:    {tc.p.Green, tc.p.GreenSoft},
			ToneFailed:  {tc.p.Red, tc.p.RedSoft},
		}
		for tone, fb := range pairs {
			if r := contrast(t, fb[0], fb[1]); r < 4.5 {
				t.Errorf("%s %s: 对比度 %.2f < 4.5", tc.name, tone.Name(), r)
			}
		}
		// 运行中文字要在叠加了强调色的实际底色上仍可读。
		theme := tc.p.theme(tc.name == "dark")
		soft := theme.Resolve(AccentSoftColor)
		for _, bg := range []string{tc.p.Layer, tc.p.Card, tc.p.Mica} {
			mixed := s.Hex(bg).Mix(theme.Accent, float32(soft.A)/255)
			if r := contrast(t, tc.p.AccentText, fmt.Sprintf("#%02X%02X%02X", mixed.R, mixed.G, mixed.B)); r < 4.5 {
				t.Errorf("%s 运行中文字对比度 %.2f", tc.name, r)
			}
		}
		for _, fill := range []string{tc.p.AccentHover, tc.p.AccentPressed} {
			if r := contrast(t, tc.p.AccentOn, fill); r < 4.5 {
				t.Errorf("%s 主按钮文字对比度 %.2f", tc.name, r)
			}
		}
		// 正文、次要、弱文字在 Layer 与 Card 上。
		for _, fg := range []string{tc.p.Text, tc.p.Text2, tc.p.Text3} {
			for _, bg := range []string{tc.p.Layer, tc.p.Card, tc.p.Mica} {
				if r := contrast(t, fg, bg); r < 4.5 {
					t.Errorf("%s 文字 %s on %s 对比度 %.2f", tc.name, fg, bg, r)
				}
			}
		}
	}
	// 克制版：元信息灰与强调文字在浅分组底、选中行上也满足 4.5:1；状态小圆点在面上 ≥ 3:1（非文字图形）。
	for _, tc := range []struct {
		name string
		p    palette
	}{{"light", light}, {"dark", dark}} {
		for _, bg := range []string{tc.p.Wash, tc.p.NavSelected, tc.p.Mica, tc.p.Layer} {
			for _, fg := range []string{tc.p.Text3, tc.p.AccentText} {
				if bg == tc.p.NavSelected && fg == tc.p.AccentText {
					continue
				}
				if r := contrast(t, fg, bg); r < 4.5 {
					t.Errorf("%s %s on %s 对比度 %.2f < 4.5", tc.name, fg, bg, r)
				}
			}
		}
		for _, dot := range []string{tc.p.DotRunning, tc.p.DotNeedsMe, tc.p.DotReview, tc.p.DotDone, tc.p.DotFailed} {
			for _, bg := range []string{tc.p.Layer, tc.p.Mica, tc.p.NavSelected} {
				if r := contrast(t, dot, bg); r < 3 {
					t.Errorf("%s 小圆点 %s on %s 对比度 %.2f", tc.name, dot, bg, r)
				}
			}
		}
	}
	// 主按钮：强调色上的文字。
	if r := contrast(t, light.AccentOn, accentLight); r < 4.5 {
		t.Errorf("浅色主按钮对比度 %.2f", r)
	}
	if r := contrast(t, dark.AccentOn, accentDark); r < 4.5 {
		t.Errorf("深色主按钮对比度 %.2f", r)
	}
}

// TestSixTones：六态的名字、主色、浅底两两不同，琥珀只给「需要我」。
func TestSixTones(t *testing.T) {
	if len(Tones) != 6 {
		t.Fatalf("Tone 应为 6 态，得到 %d", len(Tones))
	}
	names := map[string]bool{}
	for _, tone := range Tones {
		if names[tone.Name()] {
			t.Errorf("重复的状态名 %q", tone.Name())
		}
		names[tone.Name()] = true
	}
	th := FluentLight()
	seen := map[string]Tone{}
	for _, tone := range Tones {
		c := th.Resolve(ToneColor(tone))
		key := fmt.Sprintf("%v", c)
		if prev, ok := seen[key]; ok {
			t.Errorf("%s 与 %s 同色 %s", tone.Name(), prev.Name(), key)
		}
		seen[key] = tone
	}
	if th.Resolve(ToneColor(ToneRunning)) != th.Resolve(AccentColor) {
		t.Error("运行中必须是强调色")
	}
}

func TestFluentSystemPreferences(t *testing.T) {
	var got *ui.Theme
	tt := ui.NewTester(func() {
		c := ui.Current()
		ApplyFluent(c, true)
		ui.Effect(func() { got = c.Theme() })
	}, 240, 120)
	defer tt.Close()
	tt.SetPreferences(ui.Preferences{Accent: s.Hex("#FF0088"), TextScale: 1.25, HighContrast: true})
	for _, dark := range []bool{false, true} {
		tt.SetDark(dark)
		tt.Frame()
		base := FluentLight()
		if dark {
			base = FluentDark()
		}
		if got.Accent != base.Accent || got.FontSize != base.FontSize*1.25 || got.Border == base.Border {
			t.Errorf("dark=%v 需保留主色并跟随系统高对比度与文字缩放", dark)
		}
	}
}

// TestFluentThemeTokens：主题用圆角令牌与蓝灰色，ApplyFluent 可在视图里装主题与切换明暗。
func TestFluentThemeTokens(t *testing.T) {
	l, d := FluentThemes()
	if l.Dark || !d.Dark {
		t.Fatal("明暗标志错误")
	}
	if l.Radius != RadiusControl || d.Radius != RadiusControl {
		t.Errorf("Theme.Radius = %v，应为 RadiusControl", l.Radius)
	}
	if l.Font != FontUI {
		t.Errorf("Theme.Font = %q", l.Font)
	}
	var themer *Themer
	tt := ui.NewTester(func() {
		themer = ApplyFluent(ui.Current(), false)
		ui.Text("x")
	}, 200, 100)
	defer tt.Close()
	tt.Frame()
	themer.SetDark(true)
	tt.Frame()
	if themer.Mode() != ThemeDark {
		t.Error("SetDark 没有生效")
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("未跟踪的读取: %v", u)
	}
}

// hexA 折算 #rrggbbaa 里 alpha 通道的百分比。
func hexA(t *testing.T, h string) float64 {
	t.Helper()
	if len(h) != 9 {
		t.Fatalf("应为 #rrggbbaa: %q", h)
	}
	v, err := strconv.ParseUint(h[7:9], 16, 8)
	if err != nil {
		t.Fatal(err)
	}
	return float64(v) / 255
}

// TestLightHierarchyTokens：04-light-polish §02 的两套主题层次表逐项落地——窗口与内容层、
// 正文与次要信息、强调色（沿用 ui-restraint 的冷中性灰与 Alma 蓝），加上本 lane 新增的光效叠加层：
// 环境光源（浅 5% / 深 6%，区间下限）、聚焦近/远光（浅 10%/5%、深 13%/7%）、发送按钮渐变与
// 箭头色、顶部细高光。层次表只允许在这里集中改值。
func TestLightHierarchyTokens(t *testing.T) {
	for _, tc := range []struct {
		name   string
		p      palette
		accent string
		ambA   float64 // 环境光不透明度
		nearA  float64 // 聚焦近光
		farA   float64 // 聚焦远光
	}{{
		name: "light", p: light, accent: accentLight,
		ambA: 0.05, nearA: 0.10, farA: 0.05,
	}, {
		name: "dark", p: dark, accent: accentDark,
		ambA: 0.06, nearA: 0.13, farA: 0.07,
	}} {
		p := tc.p
		// 窗口与内容层。
		if got := map[string]string{"Mica": p.Mica, "Layer": p.Layer, "Card": p.Card}["Mica"]; len(got) == 0 {
			t.Fatal("空色值")
		}
		want := map[string][2]string{
			"light": {"#F4F4F6", "#FFFFFF"},
			"dark":  {"#1C1C1F", "#242427"},
		}[tc.name]
		if p.Mica != want[0] || p.Layer != want[1] {
			t.Errorf("%s 窗口/内容层 = %s / %s，应为 %s / %s", tc.name, p.Mica, p.Layer, want[0], want[1])
		}
		// 正文与次要信息（次要 = 元信息灰 Text3）。
		text := map[string][2]string{
			"light": {"#1F1F22", "#68686D"},
			"dark":  {"#EDEDF0", "#9A9AA0"},
		}[tc.name]
		if p.Text != text[0] || p.Text3 != text[1] {
			t.Errorf("%s 正文/次要 = %s / %s，应为 %s / %s", tc.name, p.Text, p.Text3, text[0], text[1])
		}
		// 强调色。
		if p.theme(tc.name == "dark").Accent != s.Hex(tc.accent) {
			t.Errorf("%s 强调色 != %s", tc.name, tc.accent)
		}
		// 环境光源：浅 #82B8E8、深 #568FCA，不透明度按区间下限。
		ambHex := p.Ambient[:7]
		ambWant := map[string]string{"light": "#82B8E8", "dark": "#568FCA"}[tc.name]
		if ambHex != ambWant {
			t.Errorf("%s 环境光色 = %s，应为 %s", tc.name, ambHex, ambWant)
		}
		if a := hexA(t, p.Ambient); abs64(a-tc.ambA) > 0.006 {
			t.Errorf("%s 环境光不透明度 = %.1f%%，应为 %.0f%%", tc.name, a*100, tc.ambA*100)
		}
		// 聚焦近/远光：强调色叠加，浅 10%/5%、深 13%/7%。
		for _, g := range []struct {
			what string
			hex  string
			want float64
		}{{"近光", p.GlowNear, tc.nearA}, {"远光", p.GlowFar, tc.farA}} {
			if got := g.hex[:7]; got != tc.accent {
				t.Errorf("%s 聚焦%s色 = %s，应为强调色 %s", tc.name, g.what, got, tc.accent)
			}
			if a := hexA(t, g.hex); abs64(a-g.want) > 0.006 {
				t.Errorf("%s 聚焦%s不透明度 = %.1f%%，应为 %.0f%%", tc.name, g.what, a*100, g.want*100)
			}
		}
		// 发送按钮渐变与箭头。
		send := map[string][3]string{
			"light": {"#387FBE", "#2D6CA8", "#FFFFFF"},
			"dark":  {"#84BFF1", "#5CA3E3", "#0E1A26"},
		}[tc.name]
		if p.SendTop != send[0] || p.SendBottom != send[1] || p.SendIcon != send[2] {
			t.Errorf("%s 发送按钮 = %s→%s / 箭头 %s，应为 %s→%s / %s",
				tc.name, p.SendTop, p.SendBottom, p.SendIcon, send[0], send[1], send[2])
		}
		// 顶部细高光：白色叠加，深色档淡一档。
		if got := p.Gloss[:7]; got != "#FFFFFF" {
			t.Errorf("%s 高光色 = %s，应为白色", tc.name, got)
		}
	}
	// 渐变令牌的两端与角度（自上而下）。
	if SendGradient.From != SendButtonTopColor || SendGradient.To != SendButtonBottomColor || SendGradient.Angle != 180 {
		t.Errorf("SendGradient = %v→%v / %v°", SendGradient.From, SendGradient.To, SendGradient.Angle)
	}
	// 悬停档比常态亮（向白靠 7%），方向不变。
	if SendGradientHover.Angle != 180 {
		t.Errorf("SendGradientHover 角度 = %v", SendGradientHover.Angle)
	}
}

func abs64(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}

// TestLightContrast：04-light-polish §03 的对比度验收——渐变上的图标按最弱位置复测
// （≥ 3:1）；环境光叠在窗口底上后正文仍 ≥ 4.5:1（按区间上限复测更严格）。
func TestLightContrast(t *testing.T) {
	for _, pair := range [][2]string{
		{"#FFFFFF", "#387FBE"}, {"#FFFFFF", "#2D6CA8"},
		{accentLight, light.Layer}, {accentDark, dark.Layer},
	} {
		if r := contrast(t, pair[0], pair[1]); r < 3 {
			t.Errorf("箭头或焦点边界 %s 在 %s 上对比度 %.2f < 3", pair[0], pair[1], r)
		}
	}
	// ui-polish-2：鼠标聚焦的输入盒描边改为低对比细边（不再是常驻深色框）。可辨认的焦点
	// 边界由键盘环（主色，上面已校验 ≥ 3:1）承担；鼠标聚焦边只需比静止发丝线可见地深一点。
	for _, p := range []palette{light, dark} {
		edge, rest := contrast(t, p.InputEdge, p.Layer), contrast(t, p.Hairline, p.Layer)
		if edge >= 3 || edge <= rest {
			t.Errorf("鼠标聚焦描边 %s 对比度 %.2f 应介于发丝线 %.2f 与 3 之间", p.InputEdge, edge, rest)
		}
		if rest > 1.6 {
			t.Errorf("发丝线 %s 在内容层上对比度 %.2f 过高，会读成框", p.Hairline, rest)
		}
	}
	for _, bg := range []string{"#84BFF1", "#5CA3E3"} {
		if r := contrast(t, "#0E1A26", bg); r < 3 {
			t.Errorf("深色箭头在 %s 上对比度 %.2f < 3", bg, r)
		}
	}
	// 环境光按区间上限（浅 8% / 深 10%）叠加在窗口底后，正文与次要文字仍 ≥ 4.5:1。
	for _, tc := range []struct {
		name                 string
		p                    palette
		ambient, text, text3 string
	}{{"light", light, "#82B8E8", "#1F1F22", "#68686D"}, {"dark", dark, "#568FCA", "#EDEDF0", "#9A9AA0"}} {
		for _, a := range []float64{0.05, 0.08, 0.06, 0.10} {
			if tc.name == "light" && a > 0.08 {
				continue
			}
			if tc.name == "dark" && a < 0.06 {
				continue
			}
			mixHex := func(fg string) string {
				bg := hexRGB(t, tc.p.Mica)
				c := hexRGB(t, fg)
				var out [3]byte
				for i := range 3 {
					out[i] = byte(float64(bg[i])*255*(1-a) + float64(c[i])*255*a)
				}
				return fmt.Sprintf("#%02X%02X%02X", out[0], out[1], out[2])
			}
			over := mixHex(tc.ambient)
			for _, fg := range []string{tc.text, tc.text3} {
				if r := contrast(t, fg, over); r < 4.5 {
					t.Errorf("%s 环境光 %.0f%% 上正文 %s 对比度 %.2f < 4.5", tc.name, a*100, fg, r)
				}
			}
		}
	}
}

// TestFailedTextContrast：列表里「异常 / 失败」的柔和红字（ui-polish-2 第 2 轮默认）在左栏、内容层、
// 浅底与选中行上都 ≥ 4.5:1；醒目危险按钮的红描边在内容层上可辨（≥ 2:1，主线索仍是红字与文案）。
func TestFailedTextContrast(t *testing.T) {
	for _, tc := range []struct {
		name string
		p    palette
	}{{"light", light}, {"dark", dark}} {
		for _, bg := range []string{tc.p.Layer, tc.p.Mica, tc.p.Wash, tc.p.NavSelected} {
			if r := contrast(t, tc.p.FailedText, bg); r < 4.5 {
				t.Errorf("%s FailedText %s 在 %s 上 %.2f < 4.5", tc.name, tc.p.FailedText, bg, r)
			}
		}
		if r := contrast(t, tc.p.DangerEdge, tc.p.Card); r < 2 {
			t.Errorf("%s DangerEdge %s 在卡片上 %.2f < 2", tc.name, tc.p.DangerEdge, r)
		}
	}
}
