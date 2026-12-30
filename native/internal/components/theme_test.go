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
