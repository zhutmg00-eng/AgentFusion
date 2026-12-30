package views

import (
	"fmt"
	"slices"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/components"
)

// noData 是检查器里「还没有数据」的统一说法：没有数据时不显示 0（MYGO_SCREENS §2）。
const noData = "暂无数据"

// inspector 是检查器（PR9）：保留「文件 / 上下文」两个标签；
// 文件页是「交付物」「输入资料」两张圆角卡，上下文页是「上下文水位与用量」「任务信息」两张卡。
// 宽屏右栏与窄窗抽屉共用（workbench.go 的 mainLayer 两处调用点）。
func inspector(m *Model, a Actions, extra ...s.Attr) {
	attrs := append([]s.Attr{
		s.Background(components.LayerAltColor),
		s.Padding(components.PadPanelY, components.PadPanelX), s.Gap(components.SpaceM), s.MinWidth(0),
		s.Shrink(0),
	}, extra...)
	ui.Column().Style(attrs...).Children(func() {
		ui.Tabs(m.Inspector, InspectorFiles.String(), InspectorContext.String()).Style(s.Shrink(0))
		// 两页常驻、按标签隐藏（Hidden 不占位、不接收输入、保留内容）：切换标签不重建卡片，
		// 滚动位置也保留；ui.TabPanels 每次切换都会整页重建，卡片版式下会超出重建预算。
		ui.Column().Role(ui.RoleTabPanel).Style(s.Grow(1), s.MinHeight(0), s.MinWidth(0)).Children(func() {
			for i, page := range []func(){inspectorFilesPage(m, a), inspectorContextPage(m)} {
				ui.Column().Style(s.Grow(1), s.MinHeight(0), s.MinWidth(0)).
					Hidden(func() bool { return m.Inspector.Get() != i }).Children(page)
			}
		})
	})
}

// inspectorCard 是检查器里的一块浅底分组（ui-restraint：无描边、无阴影）：单色图标 + 标题 + 灰色计数
// （有数据才显示），下方是内容。tint 只给图标（交付物沿用青色文件图标）。
func inspectorCard(title string, icon components.IconName, tint s.Color, count func() int, body func()) {
	ui.Column().Style(
		components.WashSurface, s.Padding(components.SpaceM, components.WashPadX), s.Gap(components.SpaceS),
		s.MinWidth(0), s.Shrink(0), components.MotionAppear,
	).Label(title).Children(func() {
		ui.Row().Style(components.HRow, s.MinWidth(0)).Children(func() {
			components.Icon(icon, components.IconMd, tint)
			ui.Text(title).Style(s.FontSize(components.FontSizeBody), s.FontWeight(s.Semibold), s.TextColor(components.TextColor), s.Grow(1))
			if count != nil {
				ui.Show(func() bool { return count() > 0 }, func() {
					components.MetaCount(count).Style(components.MotionAppear)
				})
			}
		})
		body()
	})
}

func inspectorScroll(body func()) {
	ui.ScrollView().Style(s.Width(s.Fill), s.Height(s.Fill), s.MinWidth(0)).Children(func() {
		ui.Column().Style(s.Gap(components.SpaceM), s.MinWidth(0), s.PaddingBottom(components.SpaceS)).Children(body)
	})
}

// inspectorFilesPage：交付物在上（结果优先），输入资料在下；每个文件一行，可点开预览。
func inspectorFilesPage(m *Model, a Actions) func() {
	return func() {
		inputs := ui.NewMemoFunc(func() []FileItem {
			if d := m.Detail.Get(); d != nil {
				return d.Inputs
			}
			return nil
		}, slices.Equal[[]FileItem])
		deliverables := ui.NewMemoFunc(func() []FileItem {
			if d := m.Detail.Get(); d != nil {
				return d.Deliverables
			}
			return nil
		}, slices.Equal[[]FileItem])

		inspectorScroll(func() {
			inspectorCard("交付物", components.IconDoc, components.Text2Color, func() int { return len(deliverables.Get()) }, func() {
				fileList(deliverables, a)
			})
			inspectorCard("输入资料", components.IconAttach, components.Text2Color, func() int { return len(inputs.Get()) }, func() {
				fileList(inputs, a)
			})
		})
	}
}

func fileList(items *ui.Memo[[]FileItem], a Actions) {
	ui.Show(func() bool { return len(items.Get()) == 0 }, func() {
		components.Muted(noData)
	}, func() {
		ui.Column().Style(s.Gap(components.Space2XS), s.MinWidth(0), s.MarginX(-components.SpaceS)).Children(func() {
			ui.For(items, func(f FileItem) string { return f.ID }, func(f FileItem) {
				fileRow(f, a)
			})
		})
	})
}

// inspectorContextPage：上下文水位（总量 + 主/子代理分账）与任务信息。
func inspectorContextPage(m *Model) func() {
	return func() {
		usage := ui.NewMemo(func() ContextUsage {
			if d := m.Detail.Get(); d != nil {
				return d.Usage
			}
			return ContextUsage{}
		})
		inspectorScroll(func() {
			inspectorCard("上下文水位与用量", components.IconGauge, components.Text2Color, nil, func() {
				usageBody(usage)
			})
			inspectorCard("任务信息", components.IconInfo, components.Text2Color, nil, func() {
				taskInfoBody(m)
			})
		})
	}
}

func usageBody(usage *ui.Memo[ContextUsage]) {
	percent := ui.NewMemo(func() int { return usage.Get().Percent() })
	ui.Show(func() bool { return !usage.Get().HasData }, func() {
		components.Muted(noData)
	}, func() {
		ui.Column().Style(s.Gap(components.SpaceSPlus), s.MinWidth(0)).Children(func() {
			ui.Row().Style(components.HRow).Children(func() {
				components.BodyStrong(func() string {
					if p := percent.Get(); p >= 0 {
						return fmt.Sprintf("上下文占用 · %d%%", p)
					}
					return "上下文占用 · 上限未知"
				}).ContentTransition(ui.ContentTransition{Numeric: true, Animation: components.SpringBase}).Style(s.Grow(1))
			})
			ui.Show(func() bool { return percent.Get() >= 0 }, func() {
				components.ProgressBar(func() float64 { return float64(percent.Get()) / 100 }, components.ToneRunning, "上下文占用")
				components.Caption(func() string {
					u := usage.Get()
					return fmt.Sprintf("已使用 %s / %s tokens", thousands(u.Used), thousands(u.Limit))
				})
			})
			components.Rule()
			components.CaptionStrong("分账")
			ledgerRow("主代理", func() int { return usage.Get().Main }, func() int { return usage.Get().Main + usage.Get().Sub }, components.ToneRunning)
			ledgerRow("子代理", func() int { return usage.Get().Sub }, func() int { return usage.Get().Main + usage.Get().Sub }, components.ToneReview)
			components.Caption(func() string {
				if usage.Get().Compacted {
					return "本轮发生过上下文压缩"
				}
				return "本轮未发生上下文压缩"
			}).Style(s.TextColor(components.Text3Color))
		})
	})
}

// ledgerRow 是分账的一行：名称、tokens（没有数据写「暂无数据」）与占比细条。
func ledgerRow(label string, value, total func() int, tone components.Tone) {
	ui.Column().Style(s.Gap(components.SpaceXS), s.MinWidth(0)).Children(func() {
		ui.Row().Style(components.HRow).Children(func() {
			components.Glyph(tone, components.GlyphSm)
			components.BodyText(label).Style(s.Grow(1))
			ui.Text(func() string {
				if v := value(); v > 0 {
					return thousands(v) + " tokens"
				}
				return noData
			}).Style(s.FontSize(components.FontSizeCaption), s.TextColor(components.Text2Color), s.NoWrap(true))
		})
		ui.Show(func() bool { return value() > 0 && total() > 0 }, func() {
			components.ProgressBar(func() float64 { return float64(value()) / float64(max(1, total())) }, tone, label+"占比")
		})
	})
}

func taskInfoBody(m *Model) {
	ui.Show(func() bool { return m.Detail.Get() == nil }, func() {
		components.Muted(noData)
	}, func() {
		pick := func(f func(*SessionDetail) string) func() string {
			return func() string {
				if d := m.Detail.Get(); d != nil {
					if v := f(d); v != "" {
						return v
					}
				}
				return noData
			}
		}
		ui.Column().Style(s.Gap(components.SpaceS), s.MinWidth(0)).Children(func() {
			infoRow("状态", pick(func(d *SessionDetail) string { return d.StatusLabel() }))
			infoRow("方式", pick(func(d *SessionDetail) string { return d.Mode }))
			infoRow("项目", pick(func(d *SessionDetail) string { return d.ProjectName }))
			infoRow("模型", pick(func(d *SessionDetail) string { return d.Model }))
			infoRow("更新", pick(func(d *SessionDetail) string { return d.UpdatedAt }))
			infoRow("步骤", pick(func(d *SessionDetail) string {
				if n := stepCount(d.Blocks); n > 0 {
					return itoa(n) + " 步"
				}
				return ""
			}))
		})
	})
}

func infoRow(label string, value func() string) {
	ui.Row().Style(components.HRow, s.Align(s.Start), s.MinWidth(0)).Children(func() {
		ui.Text(label).Style(s.FontSize(components.FontSizeCaption), s.TextColor(components.Text3Color), s.Width(components.Space4XL), s.Shrink(0))
		ui.Text(value).Style(s.FontSize(components.FontSizeCaption), s.TextColor(components.TextColor), s.Grow(1), s.MinWidth(0))
	})
}

// stepCount 是执行步骤数：工具、思考与子代理块（正文与审批记录不算步骤）。
func stepCount(blocks []Block) int {
	n := 0
	for _, b := range blocks {
		switch b.Kind {
		case KindTool, KindThinking, KindSubagent:
			n++
		}
	}
	return n
}

// fileRow 是检查器里的一行文件：名称、大小与状态，点击打开预览。
func fileRow(f FileItem, a Actions) {
	label := f.Name
	if st := f.Status.Label(); st != "" {
		label = f.Name + "（" + st + "）"
	}
	ui.Button("").Label(label).OnClick(func() {
		if a.OnOpenFile != nil {
			a.OnOpenFile(f.ID)
		}
	}).Style(
		components.ListRow,
		s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(components.SpaceSPlus),
		s.Padding(components.SpaceS, components.SpaceSPlus), s.Width(s.Fill), s.MinWidth(0),
		s.Justify(s.Start),
	).Children(func() {
		if f.Status == FileReady {
			tint := components.Text2Color
			if f.Role == FileDeliverable {
				tint = components.TealColor // 交付物用「待验收」的青
			}
			components.Icon(components.FileIcon(f.Name), components.IconMd, tint)
		} else {
			components.Glyph(fileTone(f.Status), components.GlyphMd)
		}
		ui.Text(f.Name).Style(s.FontSize(components.FontSizeBody), s.TextColor(components.TextColor), s.Grow(1), s.MinWidth(0), s.SingleLine(true))
		if size := f.SizeLabel(); size != "" {
			components.Mono(size)
		}
		if st := f.Status.Label(); st != "" {
			components.Caption(st)
		}
	})
}

// fileTone 把异常文件状态映射成六态：已移除是灰虚线环、损坏是红（正常文件画文档图标，不画状态）。
func fileTone(st FileStatus) components.Tone {
	if st == FileBroken {
		return components.ToneFailed
	}
	return components.TonePending
}

// thousands 把 token 计数写成 30,720 这样的千分位文本。
func thousands(n int) string {
	if n <= 0 {
		return "0"
	}
	var parts []string
	for n > 0 {
		chunk := n % 1000
		n /= 1000
		if n > 0 {
			parts = append([]string{fmt.Sprintf("%03d", chunk)}, parts...)
		} else {
			parts = append([]string{fmt.Sprintf("%d", chunk)}, parts...)
		}
	}
	return strings.Join(parts, ",")
}
