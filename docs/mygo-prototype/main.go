// A self-contained interaction study. All records and decisions live in memory.
package main

import (
	"log"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
)

var (
	paper  = s.Hex("#FAFAF8")
	side   = s.Hex("#F1F1ED")
	white  = s.Hex("#FFFFFF")
	ink    = s.Hex("#20211F")
	muted  = s.Hex("#61645F")
	line   = s.Hex("#E1E2DC")
	orange = s.Hex("#AD400F")
	peach  = s.Hex("#FCEDE2")
	green  = s.Hex("#226848")
	mint   = s.Hex("#E5F2EB")
	hrow   = s.Of(s.Align(s.Center), s.Gap(10))
	frame  = s.Of(s.BorderWidth(1), s.BorderColor(line), s.Radius(8), s.Background(white))
)

func label(t string, size int, color s.Color, bold bool) {
	el := ui.Text(t).Style(s.FontSize(size), s.TextColor(color))
	if bold {
		el.Style(s.FontWeight(s.Bold))
	}
}
func rule() { ui.Box().Style(s.Height(1), s.Background(line)) }
func tag(t string, fg, bg s.Color) {
	ui.Text(t).Style(s.Background(bg), s.TextColor(fg), s.FontSize(12), s.Padding(4, 8), s.Radius(5))
}
func action(t string, primary bool, f func()) {
	b := ui.Button(t).OnClick(f)
	b.Style(s.Radius(6), s.Padding(8, 14), s.FontSize(13), s.Background(white), s.TextColor(ink), s.BorderColor(line), s.BorderWidth(1))
	if primary {
		b.Style(s.Background(ink), s.BorderColor(ink), s.TextColor(white))
	}
}

type stage int

const (
	waiting stage = iota
	declined
	ready
	accepted
)

type demo struct {
	state                   *ui.Signal[stage]
	details, usage, preview *ui.Signal[bool]
}

func newDemo() *demo {
	return &demo{ui.NewSignal(waiting), ui.NewSignal(true), ui.NewSignal(false), ui.NewSignal(false)}
}
func (d *demo) reset() {
	d.state.Set(waiting)
	d.details.Set(true)
	d.usage.Set(false)
	d.preview.Set(false)
}

func (d *demo) sidebar() {
	ui.Column().Style(s.Width(232), s.Shrink(0), s.Background(side), s.Padding(24, 16), s.Gap(18)).Children(func() {
		ui.Row().Style(hrow).Children(func() {
			ui.Text("AF").Style(s.Background(ink), s.TextColor(white), s.FontSize(14), s.FontWeight(s.Bold), s.Padding(7), s.Radius(7))
			label("AgentFusion", 18, ink, true)
		})
		rule()
		label("当前项目", 12, muted, false)
		label("产品研发  /  桌面端", 15, ink, true)
		label("最近任务", 12, muted, false)
		ui.Column().Style(frame, s.Padding(12), s.Gap(9)).Children(func() {
			label("整理新版交付清单", 14, ink, true)
			ui.Dynamic(func() {
				switch d.state.Get() {
				case waiting:
					label("等待审批", 12, orange, false)
				case declined:
					label("需要处理", 12, orange, false)
				case ready:
					label("待验收", 12, green, false)
				case accepted:
					label("已验收", 12, green, false)
				}
			})
		})
		for _, title := range []string{"梳理快捷键冲突", "复核项目目录权限", "检查多屏缩放表现"} {
			ui.Column().Style(s.PaddingX(12), s.Gap(5)).Children(func() {
				label(title, 14, muted, false)
				label("已验收", 12, muted, false)
			})
		}
		ui.Spacer()
		rule()
		label("交互原型  /  模拟数据", 12, muted, false)
		action("重置演示", false, d.reset)
	})
}

func (d *demo) inspector() {
	ui.Column().Style(s.Width(294), s.Shrink(0), s.Background(white), s.Padding(22, 20), s.Gap(19)).Children(func() {
		ui.Row().Style(hrow).Children(func() {
			action("任务文件", !d.usage.Get(), func() { d.usage.Set(false) })
			action("上下文与用量", d.usage.Get(), func() { d.usage.Set(true) })
		})
		rule()
		ui.Show(d.usage.Get, func() {
			label("上下文占用  ·  24%", 14, ink, true)
			ui.Row().Style(s.Height(6), s.Radius(3), s.Background(side)).Children(func() { ui.Box().Style(s.Width(61), s.Radius(3), s.Background(green)) })
			label("已使用 30,720 / 128,000 tokens", 13, muted, false)
			rule()
			label("主代理     22,528 tokens", 14, ink, false)
			label("子代理       8,192 tokens", 14, ink, false)
			label("本轮未发生压缩", 13, muted, false)
		}, func() {
			label("输入资料  /  02", 13, muted, true)
			label("验收记录.md", 14, ink, false)
			label("变更列表.csv", 14, ink, false)
			rule()
			ui.Show(func() bool { return d.state.Get() >= ready }, func() {
				label("交付物  /  01", 13, muted, true)
				label("发布清单.md", 15, ink, true)
				action("切换预览", false, func() { d.preview.Set(!d.preview.Get()) })
				ui.Show(d.preview.Get, func() {
					ui.Column().Style(frame, s.Padding(14)).Children(func() {
						markdown.View("**发布清单**\n\n- 已通过：18 项\n- 待复测：2 项\n\n请在发布前复测多屏缩放和中文输入法。", nil)
					})
				})
			}, func() {
				label("交付物  /  00", 13, muted, true)
				label("文件生成后会显示在这里。", 13, muted, false)
			})
		})
	})
}

func (d *demo) decision() {
	ui.Dynamic(func() {
		switch d.state.Get() {
		case waiting:
			ui.Column().Style(frame, s.Background(s.Hex("#FFF8F1")), s.BorderColor(s.Hex("#EAC9AF")), s.Padding(18), s.Gap(12)).Children(func() {
				label("需要审批  /  写入项目文件", 15, orange, true)
				label("主代理请求写入 docs/发布清单.md，仅用于本次交付。", 14, ink, false)
				ui.Row().Style(hrow).Children(func() {
					label("write   ·   1 个文件", 12, muted, false)
					ui.Spacer()
					action("拒绝", false, func() { d.state.Set(declined) })
					action("允许一次", true, func() { d.state.Set(ready) })
				})
			})
		case declined:
			label("写入已拒绝，尚未生成文件。", 15, orange, true)
			action("重新演示审批", false, d.reset)
		case ready:
			label("已生成发布清单.md，可在右侧查看内容。", 15, green, true)
			action("标记已验收", true, func() { d.state.Set(accepted) })
		case accepted:
			label("任务已验收，交付物已保留。", 15, green, true)
		}
	})
}

func (d *demo) view() {
	ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill), s.Align(s.Stretch), s.Background(paper)).Children(func() {
		d.sidebar()
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Padding(26, 30), s.Gap(20)).Children(func() {
			ui.Row().Style(hrow).Children(func() {
				label("整理新版交付清单", 22, ink, true)
				ui.Spacer()
				ui.Dynamic(func() {
					switch d.state.Get() {
					case waiting:
						tag("等待审批", orange, peach)
					case declined:
						tag("需要处理", orange, peach)
					case ready:
						tag("待验收", green, mint)
					case accepted:
						tag("已验收", green, mint)
					}
				})
			})
			rule()
			ui.Column().Style(frame, s.Padding(18), s.Gap(10)).Children(func() {
				label("我的要求     10:24", 12, muted, false)
				label("对照验收记录和变更列表，整理发布清单，单独列出需要复测的项目。", 15, ink, false)
			})
			ui.Row().Style(hrow).Children(func() {
				label("主代理", 15, ink, true)
				label("协作执行    /    10:25", 12, muted, false)
			})
			markdown.View("我核对了两个文件。20 项变更中，**18 项已通过验收**，剩下两项需要在 Windows 真机上复测。", nil)
			ui.Column().Style(frame, s.Padding(16), s.Gap(12)).Children(func() {
				ui.Row().Style(hrow).Children(func() {
					tag("已完成", green, mint)
					label("审查子代理", 14, ink, true)
					label("核对验收结果", 13, muted, false)
					ui.Spacer()
					ui.Dynamic(func() {
						name := "展开"
						if d.details.Get() {
							name = "收起"
						}
						action(name, false, func() { d.details.Set(!d.details.Get()) })
					})
				})
				ui.Show(d.details.Get, func() {
					rule()
					label("01   多屏缩放    窗口跨屏后检查文字与按钮对齐", 14, ink, false)
					label("02   中文输入    候选词确认时避免误发消息", 14, ink, false)
				})
			})
			ui.Spacer()
			d.decision()
		})
		ui.Box().Style(s.Width(1), s.Background(line))
		ui.DynamicOn(d.usage.Get, func(bool) { d.inspector() })
	})
}

func main() {
	mygo.App.WhenReady(func() {
		d := newDemo()
		mygo.NewWindow(mygo.WindowOptions{Title: "AgentFusion  /  交互原型", Width: 1320, Height: 820, MinWidth: 1160, MinHeight: 740, Content: ui.View(d.view)})
	})
	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}
