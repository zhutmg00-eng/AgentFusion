package views

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestViewsUseColorTokens：视图只引用 components 的颜色令牌（DESIGN_TOKENS 开头「视图代码不写 hex」）。
// 扫描本包非测试源码，出现 s.Hex / s.RGB / s.RGBA / color.RGBA 字面量或 "#RRGGBB" 形式的色值都算违规。
func TestViewsUseColorTokens(t *testing.T) {
	re := regexp.MustCompile(`s\.Hex\(|s\.RGBA?\(|color\.N?RGBA\{|"#[0-9A-Fa-f]{6}([0-9A-Fa-f]{2})?"`)
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range files {
		if strings.HasSuffix(p, "_test.go") {
			continue
		}
		src, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(src), "\n") {
			code := line
			if j := strings.Index(code, "//"); j >= 0 {
				code = code[:j]
			}
			if re.MatchString(code) {
				t.Errorf("%s:%d 视图里写了色值字面量，应改用 components 令牌：%s", p, i+1, strings.TrimSpace(line))
			}
		}
	}
}

// TestViewsTypeTokens：视图的排版只走 components 字阶令牌（DESIGN_TOKENS §13）。
// 违规：s.Bold（标题最高 Semibold）、数字字面量的字号 / 行高 / 字距 / 固定行高、s.Font 写字符串族名
// （字体栈只用 components.FontUI / FontLatin / FontMono）。
func TestViewsTypeTokens(t *testing.T) {
	re := regexp.MustCompile(`s\.Bold\b|s\.(FontSize|LineHeight|LetterSpacing|FixedLineHeight)\(\s*[-0-9.]|s\.Font\(\s*"|FontWeight\(\s*[0-9]`)
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range files {
		if strings.HasSuffix(p, "_test.go") {
			continue
		}
		src, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(src), "\n") {
			code := line
			if j := strings.Index(code, "//"); j >= 0 {
				code = code[:j]
			}
			if re.MatchString(code) {
				t.Errorf("%s:%d 视图里写了排版魔法数或 Bold，应改用 components 字阶令牌：%s", p, i+1, strings.TrimSpace(line))
			}
		}
	}
}
