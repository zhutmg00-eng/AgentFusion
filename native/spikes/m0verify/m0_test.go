// Package m0verify holds reproducible M0 risk-verification spikes for W3
// (fonts + 100 deltas/sec Chinese stream, IME composition Enter guard,
// 100/125/150/200% zoom layout check, and ui/syntax coverage vs web/js/ui.js).
// None of this package is imported by production code.
package m0verify

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/syntax"

	"agentfusion/native/internal/components"
	"agentfusion/native/internal/views"
)

var registerFontsOnce sync.Once
var registerFontsErr error
var registeredFontSizes [3]int

func registerPrototypeFonts(t *testing.T) {
	t.Helper()
	registerFontsOnce.Do(func() {
		wd, err := os.Getwd()
		if err != nil {
			registerFontsErr = err
			return
		}
		fontsDir := filepath.Clean(filepath.Join(wd, "..", "..", "..", "docs", "mygo-prototype", "fonts"))
		specs := []struct {
			file   string
			family string
		}{
			{"fusion-sans-sc-regular.ttf", "Fusion Sans SC"},
			{"fusion-sans-sc-semibold.ttf", "Fusion Sans SC"},
			{"ibm-plex-sans-latin.ttf", "IBM Plex Sans"},
		}
		for i, sp := range specs {
			data, rerr := os.ReadFile(filepath.Join(fontsDir, sp.file))
			if rerr != nil {
				registerFontsErr = rerr
				return
			}
			registeredFontSizes[i] = len(data)
			if ferr := ui.RegisterFont(data, sp.family); ferr != nil {
				registerFontsErr = ferr
				return
			}
		}
	})
	if registerFontsErr != nil {
		t.Fatalf("注册子集字体失败: %v", registerFontsErr)
	}
}

// TestM0FontsAndChineseLongStream registers Fusion Sans SC (regular/semibold)
// and IBM Plex Sans via ui.RegisterFont and benchmarks a 100 deltas/sec Chinese
// Markdown stream comparing concrete vs generic font families.
func TestM0FontsAndChineseLongStream(t *testing.T) {
	registerPrototypeFonts(t)

	// Confirm registered families appear in ui.FontFamilies().
	fams := ui.FontFamilies()
	foundFusion, foundIBM := false, false
	for _, f := range fams {
		if f.Name == "Fusion Sans SC" && f.Registered {
			foundFusion = true
		}
		if f.Name == "IBM Plex Sans" && f.Registered {
			foundIBM = true
		}
	}
	if !foundFusion || !foundIBM {
		t.Fatalf("注册字体未出现在 FontFamilies: fusion=%v ibm=%v", foundFusion, foundIBM)
	}
	t.Logf("Registered fonts: regular=%dB semibold=%dB latin=%dB (total=%.1fKB)",
		registeredFontSizes[0], registeredFontSizes[1], registeredFontSizes[2],
		float64(registeredFontSizes[0]+registeredFontSizes[1]+registeredFontSizes[2])/1024.0)

	chunks := []string{
		"## 流式性能验证\n\n",
		"正在验证中文字体子集在每秒一百次增量下的排版稳定性，",
		"确保主线程不出现未跟踪读取与大范围重建。",
		"这里混排 `markdown.Stream` 与 **加粗结论**。\n\n",
		"- 第一项：具体字体族避免每段重新匹配字体。\n",
		"- 第二项：代码块按 32 行增量词法高亮。\n",
		"```go\nfunc step(n int) int { return n + 1 }\n```\n\n",
	}

	runStream := func(label, fontFamily, codeFamily string) {
		text := ui.NewSignal("")
		done := ui.NewSignal(false)
		opts := markdown.Options{
			PreserveLineBreaks: true,
			Theme: &markdown.Theme{
				Font:     fontFamily,
				FontSize: 15,
				CodeFont: codeFamily,
			},
			Reveal: &markdown.Reveal{
				Unit:    markdown.ByCharacter,
				Fade:    -1, // disable fade so we measure pure shaping/layout
				CatchUp: 0,
			},
		}
		tt := ui.NewTester(func() {
			ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Font(fontFamily), s.FontSize(15)).Children(func() {
				ui.ScrollView().Style(s.Grow(1), s.MinHeight(0)).Children(func() {
					markdown.Stream(text, done, &opts)
				})
			})
		}, 900, 760)
		defer tt.Close()

		// 100 deltas/sec for 2 seconds = 200 deltas at 10 ms virtual clock steps.
		start := time.Now()
		for i := 0; i < 200; i++ {
			delta := chunks[i%len(chunks)]
			text.Set(text.Peek() + delta)
			tt.Advance(10 * time.Millisecond)
		}
		done.Set(true)
		tt.Advance(50 * time.Millisecond)
		elapsed := time.Since(start)

		if u := tt.Untracked(); len(u) > 0 {
			t.Errorf("[%s] Untracked = %v", label, u)
		}
		stats := tt.Stats()
		t.Logf("[%s] 200 deltas (100/s) wall=%v | bytes=%d | Frames=%d Made=%d Measured=%d Arranged=%d Shaped=%d Painted=%d Remakes=%d",
			label, elapsed, len(text.Peek()), stats.Frames, stats.Made, stats.Measured, stats.Arranged, stats.Shaped, stats.Painted, len(tt.Remakes()))
	}

	runStream("concrete(Fusion Sans SC + Consolas)", "Fusion Sans SC", components.FontMono)
	runStream("generic(empty + monospace)", "", "monospace")
}

// TestM0IMECompositionEnterDoesNotSend verifies that pressing Enter during IME
// pre-edit composition (Tester.Compose) does NOT submit the workbench composer,
// while pressing Enter after composition commits DOES submit.
func TestM0IMECompositionEnterDoesNotSend(t *testing.T) {
	var submitted []string
	m := views.NewModel()
	m.SetConn(views.ConnOnline)
	m.SetModelReady(true)
	m.SetSessions([]views.SessionSummary{{ID: "s1", Title: "IME 测试", State: views.StateReady}})
	m.SetDetail(&views.SessionDetail{ID: "s1", Title: "IME 测试", State: views.StateReady})
	m.SelectSession("s1")

	tt := ui.NewTester(func() {
		components.ApplyFluent(ui.Current(), false)
		views.Workbench(m, views.Actions{
			OnSubmit: func(text, markdown string) { submitted = append(submitted, text) },
		})()
	}, 1320, 860)
	defer tt.Close()

	if err := tt.Focus("补充要求"); err != nil {
		t.Fatalf("聚焦输入框: %v", err)
	}
	// Type prefix, then enter IME pre-edit composition and press Enter.
	tt.Type("请检查")
	tt.Compose("shurufa", 7)
	tt.Advance(20 * time.Millisecond)
	tt.Key(0, ui.KeyEnter)
	tt.Advance(20 * time.Millisecond)
	if len(submitted) != 0 {
		t.Fatalf("IME 组合期间按 Enter 不应发送，但发送了: %v", submitted)
	}

	// Commit text (clear composition) and press Enter -> must submit once.
	tt.Compose("", 0)
	tt.Type("输入法")
	tt.Advance(20 * time.Millisecond)
	tt.Key(0, ui.KeyEnter)
	tt.Advance(20 * time.Millisecond)
	if len(submitted) != 1 || submitted[0] != "请检查输入法" {
		t.Fatalf("组合结束后按 Enter 应发送一次，得到: %v", submitted)
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Fatalf("IME 测试存在未跟踪读取: %v", u)
	}
	t.Logf("IME composition guard verified: composing Enter blocked, committed Enter sent %q", submitted[0])
}

// TestM0ZoomLevels100To200 checks Workbench layout, readability and accessibility
// across 100%, 125%, 150%, and 200% zoom levels via Tester.SetZoom.
func TestM0ZoomLevels100To200(t *testing.T) {
	zooms := []float32{1.0, 1.25, 1.5, 2.0}
	for _, z := range zooms {
		t.Run(fmt.Sprintf("%.0f%%", z*100), func(t *testing.T) {
			m := views.NewModel()
			m.SetConn(views.ConnOnline)
			m.SetModelReady(true)
			m.SetSessions([]views.SessionSummary{{ID: "s1", Title: "缩放验收任务", State: views.StateReady}})
			m.SetDetail(&views.SessionDetail{
				ID: "s1", Title: "缩放验收任务", Mode: "协作执行", Model: "gpt-x", State: views.StateReady,
				Blocks: []views.Block{
					{ID: "u1", Kind: views.KindText, User: true, Status: views.StatusDone, Body: "检查缩放下的布局和按钮可用性。"},
					{ID: "a1", Kind: views.KindText, Status: views.StatusDone, Body: "缩放下文字、按钮与检查器均保持清晰可读。"},
				},
			})
			m.SelectSession("s1")

			tt := ui.NewTester(func() {
				components.ApplyFluent(ui.Current(), false)
				views.Workbench(m, views.Actions{})()
			}, 1320, 860)
			defer tt.Close()

			tt.SetZoom(z)
			tt.Advance(50 * time.Millisecond)

			if tt.HasText("AgentFusion") || !tt.HasText("缩放验收任务") {
				t.Fatalf("缩放 %.0f%% 下核心文字缺失", z*100)
			}
			for _, name := range []string{"新任务", "设置", "发送"} {
				if _, ok := tt.AccessNamed(name); !ok {
					t.Errorf("缩放 %.0f%% 下缺少可访问控件 %q", z*100, name)
				}
			}
			if u := tt.Untracked(); len(u) > 0 {
				t.Errorf("缩放 %.0f%% 存在未跟踪读取: %v", z*100, u)
			}
			st := tt.Stats()
			t.Logf("zoom=%.0f%% (effectiveW=%.0f) | Made=%d Arranged=%d Shaped=%d Painted=%d",
				z*100, 1320/z, st.Made, st.Arranged, st.Shaped, st.Painted)
		})
	}
}

// TestM0SyntaxCoverageVsWebUI audits all 99 extension rules in web/js/ui.js
// FILE_KINDS against MyGo's built-in ui/syntax package to decide whether chroma
// is needed.
func TestM0SyntaxCoverageVsWebUI(t *testing.T) {
	type extRule struct {
		ext  string
		kind string // code / web / data / note / text / doc / img / media / pkg
	}
	// Exact 99 extensions from web/js/ui.js FILE_KINDS.
	rules := []extRule{
		{"md", "note"}, {"markdown", "note"}, {"mdx", "note"}, {"mdown", "note"},
		{"py", "code"}, {"pyw", "code"}, {"ipynb", "code"},
		{"pdf", "doc"},
		{"doc", "doc"}, {"docx", "doc"}, {"docm", "doc"}, {"rtf", "doc"}, {"odt", "doc"},
		{"ppt", "doc"}, {"pptx", "doc"}, {"pptm", "doc"}, {"odp", "doc"}, {"key", "doc"},
		{"xlsx", "data"}, {"xlsm", "data"}, {"xls", "data"}, {"ods", "data"},
		{"csv", "data"}, {"tsv", "data"},
		{"json", "data"}, {"jsonl", "data"}, {"ndjson", "data"},
		{"yaml", "data"}, {"yml", "data"}, {"toml", "data"},
		{"sql", "data"}, {"xml", "data"},
		{"html", "web"}, {"htm", "web"}, {"css", "web"}, {"scss", "web"},
		{"less", "web"}, {"vue", "web"}, {"svelte", "web"},
		{"js", "code"}, {"mjs", "code"}, {"cjs", "code"}, {"jsx", "code"}, {"ts", "code"}, {"tsx", "code"},
		{"go", "code"}, {"rs", "code"}, {"java", "code"}, {"kt", "code"}, {"c", "code"}, {"h", "code"},
		{"cpp", "code"}, {"hpp", "code"}, {"cs", "code"}, {"rb", "code"}, {"php", "code"},
		{"swift", "code"}, {"lua", "code"}, {"r", "code"},
		{"sh", "code"}, {"bash", "code"}, {"zsh", "code"}, {"ps1", "code"}, {"bat", "code"}, {"cmd", "code"},
		{"txt", "text"}, {"text", "text"}, {"log", "text"}, {"rst", "text"}, {"tex", "text"},
		{"png", "img"}, {"jpg", "img"}, {"jpeg", "img"}, {"gif", "img"}, {"webp", "img"},
		{"svg", "img"}, {"bmp", "img"}, {"ico", "img"}, {"avif", "img"}, {"heic", "img"},
		{"mp3", "media"}, {"wav", "media"}, {"ogg", "media"}, {"m4a", "media"}, {"flac", "media"}, {"aac", "media"},
		{"mp4", "media"}, {"mov", "media"}, {"webm", "media"}, {"m4v", "media"}, {"ogv", "media"}, {"mkv", "media"},
		{"zip", "pkg"}, {"rar", "pkg"}, {"7z", "pkg"}, {"tar", "pkg"}, {"gz", "pkg"}, {"bz2", "pkg"}, {"xz", "pkg"},
	}
	if len(rules) != 99 {
		t.Fatalf("expected 99 rules, got %d", len(rules))
	}

	var covered, missingCodeText, nonSyntax []string
	for _, r := range rules {
		lang := syntax.LanguageFor("sample." + r.ext)
		if lang == nil {
			lang = syntax.LanguageNamed(r.ext)
		}
		if lang != nil {
			covered = append(covered, fmt.Sprintf("%s->%s", r.ext, lang.Name))
			continue
		}
		if r.kind == "doc" || r.kind == "img" || r.kind == "media" || r.kind == "pkg" ||
			r.ext == "xlsx" || r.ext == "xlsm" || r.ext == "xls" || r.ext == "ods" {
			nonSyntax = append(nonSyntax, r.ext)
		} else {
			missingCodeText = append(missingCodeText, fmt.Sprintf("%s(%s)", r.ext, r.kind))
		}
	}
	t.Logf("Total rules: %d | Built-in syntax langs: %d", len(rules), len(syntax.Languages()))
	t.Logf("Covered (%d): %s", len(covered), strings.Join(covered, ", "))
	t.Logf("Missing code/text/config (%d): %s", len(missingCodeText), strings.Join(missingCodeText, ", "))
	t.Logf("Non-syntax binary/media/office (%d): %s", len(nonSyntax), strings.Join(nonSyntax, ", "))
}
