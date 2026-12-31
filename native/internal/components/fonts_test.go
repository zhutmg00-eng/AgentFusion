package components

import (
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
)

// TestRegisterFontsBundled：随包字体全部能注册，注册后三个族出现在 FontFamilies 里且标为 Registered；
// 重复调用不再注册（#4224 没有注销接口）。
func TestRegisterFontsBundled(t *testing.T) {
	if err := RegisterFonts(); err != nil {
		t.Fatalf("RegisterFonts: %v", err)
	}
	if err := RegisterFonts(); err != nil {
		t.Fatalf("第二次 RegisterFonts 应返回同一结果: %v", err)
	}
	got := map[string]ui.FontFamily{}
	for _, f := range ui.FontFamilies() {
		got[strings.ToLower(f.Name)] = f
	}
	for _, fam := range []string{FamilyInter, FamilyCJK, FamilyMono} {
		f, ok := got[strings.ToLower(fam)]
		if !ok || !f.Registered {
			t.Errorf("族 %q 未注册（%+v）", fam, f)
		}
	}
	if f := got[strings.ToLower(FamilyMono)]; !f.Monospaced {
		t.Errorf("JetBrains Mono NL 应是等宽族")
	}
}

// TestFontStacksConcrete：字体栈只写具体族名（DEV_CONVENTIONS §2.3），拉丁在前、中文随后、系统字体兜底。
func TestFontStacksConcrete(t *testing.T) {
	for name, stack := range map[string]string{"FontUI": FontUI, "FontLatin": FontLatin, "FontMono": FontMono} {
		parts := strings.Split(stack, ",")
		for _, p := range parts {
			p = strings.TrimSpace(p)
			switch strings.ToLower(p) {
			case "", "monospace", "system-ui", "sans-serif", "serif":
				t.Errorf("%s 含泛型族 %q：%q", name, p, stack)
			}
		}
	}
	if !strings.HasPrefix(FontUI, FamilyInter+", "+FamilyCJK) {
		t.Errorf("FontUI 应是 Inter 在前、Fusion Sans SC 随后：%q", FontUI)
	}
	if !strings.HasPrefix(FontMono, FamilyMono+", Consolas") {
		t.Errorf("FontMono 首选与第一回退都应是等宽字：%q", FontMono)
	}
	if FluentLight().Font != FontUI || FluentDark().Font != FontUI {
		t.Errorf("主题字体应是 FontUI")
	}
}
