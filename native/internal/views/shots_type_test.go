package views

import (
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/components"
)

// TestShotsTypeSpecimen 是字体样张（DESIGN_TOKENS §13）：每一级字阶一行中英混排示例，加上等宽数字、
// 代码、字重与灰阶层级。和截图一样只在设置 AF_SHOTS_DIR 时写 specimen-light.png / specimen-dark.png。
func TestShotsTypeSpecimen(t *testing.T) {
	registerShotFonts(t)
	type level struct {
		name  string
		style s.Attr
		text  string
	}
	levels := []level{
		{"Display 28/36 · 600 · −0.4", components.DisplayText, "今天想做点什么？Plan the release"},
		{"Title 22/30 · 600 · −0.2", components.TitleText, "产物 Artifacts · 共 9 份"},
		{"Subtitle 18/26 · 600", components.SubtitleText, "模型连接 · OpenAI 兼容网关"},
		{"Heading 16/24 · 600", components.HeadingText, "上次做到哪了 · Recap"},
		{"Reading 15/26 · 400", components.ReadingText, "我把通知分成了三类：当前会话直接显示进度，其他会话保留未读标记；调用 GPT-5.1-codex 读取 provider_catalog.go 后，“永久”允许需要二次确认……"},
		{"Body 14/22 · 400", components.BodyPlainText, "迁移设置页到原生视图 · 审批卡 · 设置 · Ctrl+N 新对话"},
		{"Body Medium 14/22 · 500", components.BodyMediumText, "通知策略设计 Notification policy（选中项、页头标题）"},
		{"Body Strong 14/22 · 600", components.BodyStrongText, "worker 等待审批 · explore 已返回"},
		{"Body Secondary 14/22 · Text2", components.BodySecondaryText, "同字号的次要信息只降颜色一级"},
		{"Small 13/20 · Text2", components.SmallText, "已执行 6 个步骤 · 读取 3 · 运行 1 · 写入 1"},
		{"Caption 12/18 · Text2", components.CaptionText, "运行中，可先写下一条 · 上下文 48% · 7 天前"},
		{"Micro 11/14 · 500", components.MicroText, "下阶段 · BETA · v0.4.1"},
	}
	for _, mode := range []struct {
		name string
		dark bool
	}{{"light", false}, {"dark", true}} {
		t.Run(mode.name, func(t *testing.T) {
			tt := ui.NewTesterWith(func() {
				th := components.ApplyFluent(ui.Current(), false)
				th.SetDark(mode.dark)
				ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Background(components.LayerColor),
					s.Padding(components.Space3XL, components.Space4XL), s.Gap(components.SpaceL)).Children(func() {
					ui.Text("AgentFusion 字体样张 · Inter + Fusion Sans SC + JetBrains Mono NL").Style(components.CaptionStrongText)
					for _, l := range levels {
						ui.Row().Style(s.Direction(s.Horizontal), s.Align(s.Baseline), s.Gap(components.Space2XL), s.MinWidth(0)).Children(func() {
							ui.Text(l.name).Style(components.CaptionText, components.NumericText, s.Width(components.InspectorWidth-components.Space4XL*2), s.Shrink(0))
							ui.Text(l.text).Style(l.style, s.MinWidth(0), s.Grow(1), s.Basis(0), s.MaxWidth(components.ReadingMaxWidth))
						})
					}
					components.Rule()
					ui.Row().Style(s.Direction(s.Horizontal), s.Align(s.Baseline), s.Gap(components.Space2XL)).Children(func() {
						ui.Text("Numeric tnum").Style(components.CaptionText, s.Width(components.InspectorWidth-components.Space4XL*2), s.Shrink(0))
						ui.Column().Style(s.Gap(0)).Children(func() {
							ui.Text("1:48  0:52  12:06  1,111  88%").Style(components.BodyPlainText, components.NumericText)
							ui.Text("1:48  0:52  12:06  1,111  88%").Style(components.BodyPlainText)
						})
					})
					ui.Row().Style(s.Direction(s.Horizontal), s.Align(s.Baseline), s.Gap(components.Space2XL)).Children(func() {
						ui.Text("Mono 12/18").Style(components.CaptionText, s.Width(components.InspectorWidth-components.Space4XL*2), s.Shrink(0))
						ui.Text("if event.Seq <= lastSeen[id] { return nil } // 已确认的序号").Style(components.MonoText, s.TextColor(components.TextColor))
					})
					ui.Row().Style(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(components.Space2XL)).Children(func() {
						ui.Text("Labels · TextBoxTrim").Style(components.CaptionText, s.Width(components.InspectorWidth-components.Space4XL*2), s.Shrink(0))
						ui.Row().Style(components.HRow).Children(func() {
							components.Tag("本地")
							components.Badge("当前默认", components.ToneDone)
							components.CountBadge(func() int { return 12 }, components.ToneNeedsMe, true)
							components.Numeric("6 KB")
						})
					})
				})
			}, 1200, 760, ui.TesterOptions{Now: time.Unix(1767000000, 0)})
			defer tt.Close()
			writeShot(t, tt, "specimen-"+mode.name+".png")
			for _, want := range []string{"今天想做点什么？Plan the release", "当前默认"} {
				if !tt.HasText(want) {
					t.Errorf("样张缺少 %q", want)
				}
			}
		})
	}
}
