// Native design study. No network, filesystem actions or real approvals.
package main

import (
	"log"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/egoist/mygo/ui/markdown"
)

type stage int

const (
	running stage = iota
	stopped
	waiting
	declined
	ready
	accepted
)

var states = [...]string{"执行中", "已停止", "等待审批", "需要处理", "待验收", "已验收"}

const reply = "我核对了两份输入资料。20 项变更中，**18 项已通过验收**，剩下两项需要在 Windows 真机上复测。"
const request = "对照验收记录和变更列表，整理发布清单，单独列出需要复测的项目。"
const checklist = "**发布清单**\n\n- 已通过：18 项\n- 待复测：2 项\n\n请在发布前复测多屏缩放和中文输入法。\n"

type demo struct {
	state                   *ui.Signal[stage]
	details, usage, preview *ui.Signal[bool]
	draft, body             *ui.Signal[string]
	ctx                     *ui.Context
	cancel                  func()
	auto                    bool
}

func newDemo() *demo {
	return &demo{
		state: ui.NewSignal(waiting), details: ui.NewSignal(true), usage: ui.NewSignal(false), preview: ui.NewSignal(false),
		draft: ui.NewSignal(""), body: ui.NewSignal(reply),
	}
}
func (d *demo) abortReplay() {
	if d.cancel != nil {
		d.cancel()
		d.cancel = nil
	}
}
func (d *demo) reset() {
	d.abortReplay()
	d.state.Set(waiting)
	d.details.Set(true)
	d.usage.Set(false)
	d.preview.Set(false)
	d.body.Set(reply)
	d.draft.Set("")
}

// One bounded timer simulates the coalesced chunks from the existing harness.
func (d *demo) replay() {
	d.abortReplay()
	d.preview.Set(false)
	d.body.Set("")
	d.state.Set(running)
	text := []rune(reply)
	end := 0
	var appendChunk func()
	appendChunk = func() {
		if end == len(text) {
			d.cancel = nil
			d.state.Set(waiting)
			return
		}
		end = min(end+1, len(text))
		d.body.Set(string(text[:end]))
		d.cancel = d.ctx.After(90*time.Millisecond, appendChunk)
	}
	d.cancel = d.ctx.After(700*time.Millisecond, appendChunk)
}
func (d *demo) status() {
	ui.Dynamic(func() {
		state := d.state.Get()
		tint := orange
		if state >= ready {
			tint = green
		}
		if state == stopped {
			tint = muted
		}
		ui.Row().Style(hrow, s.Gap(6)).Children(func() {
			ui.Box().Style(s.Width(6), s.Height(6), s.Radius(3), s.Background(tint))
			label(states[state], 12, tint, false)
		})
	})
}

func (d *demo) sidebar() {
	ui.Column().Style(s.Width(236), s.Shrink(0), s.Background(side), s.Padding(22, 16), s.Gap(16)).Children(func() {
		ui.Row().Style(hrow).Children(func() {
			ui.Text("AF").Style(s.Font("IBM Plex Sans"), s.Background(ink), s.TextColor(white), s.FontSize(15), s.FontWeight(s.Bold), s.Padding(6, 7), s.Radius(5))
			ui.Text("AgentFusion").Style(s.Font("IBM Plex Sans"), s.FontSize(19), s.TextColor(ink), s.FontWeight(s.Bold))
		})
		rule()
		label("当前项目", 12, muted, false)
		ui.Row().Style(hrow).Children(func() {
			icon("project", 16, secondary)
			label("产品研发  /  桌面端", 14, ink, true)
		})
		label("最近任务", 12, muted, false)
		ui.Column().Style(s.Padding(10, 12), s.Radius(5), s.Background(color("active")), s.Gap(6)).Children(func() {
			label("整理新版交付清单", 14, ink, true)
			d.status()
		})
		for _, title := range []string{"梳理快捷键冲突", "复核项目目录权限", "检查多屏缩放表现"} {
			ui.Row().Style(hrow, s.PaddingX(10)).Children(func() {
				icon("check", 14, muted)
				label(title, 13, secondary, false)
			})
		}
		ui.Spacer()
		ui.Row().Style(hrow).Children(func() {
			flat("重播执行", "refresh", ink, d.replay)
			flat("重置演示", "close", muted, d.reset)
		})
		rule()
		ui.Row().Style(hrow).Children(func() {
			icon("info", 14, muted)
			label("模拟数据", 12, muted, false)
			ui.Spacer()
			flat("切换主题", "moon", secondary, func() {
				if d.ctx.Theme().Dark {
					d.ctx.SetTheme(ui.LightTheme())
				} else {
					d.ctx.SetTheme(ui.DarkTheme())
				}
			})
		})
	})
}

func fileRow(name string) {
	ui.Row().Style(hrow, s.Gap(10)).Children(func() {
		fileGlyph(name)
		label(name, 14, ink, false)
	})
}
func (d *demo) inspector() {
	ui.Column().Style(s.Width(296), s.Shrink(0), s.Background(white), s.Padding(20, 18), s.Gap(18)).Children(func() {
		ui.Row().Style(hrow, s.Gap(4)).Children(func() {
			for i, title := range []string{"任务文件", "上下文与用量"} {
				ui.Button("").Label(title).OnClick(func() { d.usage.Set(i == 1) }).Style(
					s.BorderWidth(0), s.Padding(7, 10), s.Radius(4), s.Hover(s.Background(hover)), s.Gap(6),
					s.Dynamic(func() s.Attr {
						if d.usage.Get() == (i == 1) {
							return s.Background(soft)
						}
						return s.Background(s.Transparent)
					}),
				).Children(func() {
					icon([]string{"file", "usage"}[i], 15, secondary)
					label(title, 13, ink, true)
				})
			}
		})
		rule()
		ui.Show(d.usage.Get, func() {
			label("上下文占用  ·  24%", 14, ink, true)
			ui.Row().Style(s.Height(5), s.Radius(2), s.Background(side)).Children(func() {
				ui.Box().Style(s.Width(s.Percent(24)), s.Radius(2), s.Background(green))
			})
			label("已使用 30,720 / 128,000 tokens", 13, secondary, false)
			rule()
			label("主代理     22,528 tokens", 14, ink, false)
			label("子代理       8,192 tokens", 14, ink, false)
			label("本轮未发生压缩", 13, muted, false)
		}, func() {
			label("输入资料    2", 12, muted, true)
			fileRow("验收记录.md")
			fileRow("变更列表.csv")
			rule()
			ui.Show(func() bool { return d.state.Get() >= ready }, func() {
				label("交付物    1", 12, muted, true)
				fileRow("发布清单.md")
				action("切换预览", false, func() { d.preview.Set(!d.preview.Get()) })
				ui.Show(d.preview.Get, func() {
					ui.Column().Style(frame, s.Padding(14)).Children(func() {
						markdown.View(checklist, nil)
					})
				})
			}, func() {
				label("交付物    0", 12, muted, true)
				label("文件生成后会显示在这里。", 13, muted, false)
			})
			rule()
			label("关联项目文件", 12, muted, true)
			fileRow("check_release.py")
			fileRow("release.json")
		})
	})
}

func (d *demo) decision() {
	ui.Dynamic(func() {
		switch d.state.Get() {
		case waiting:
			showDiff := ui.NewSignal(false)
			ui.Column().Style(s.Background(peach), s.Padding(12, 14), s.Radius(6), s.Gap(7)).Children(func() {
				ui.Row().Style(hrow).Children(func() {
					icon("approval", 16, orange)
					label("需要审批  /  写入项目文件", 14, orange, true)
					ui.Spacer()
					action("拒绝", false, func() { d.state.Set(declined) })
					action("允许一次", true, func() { d.state.Set(ready); d.usage.Set(false) })
				})
				ui.Row().Style(hrow).Children(func() {
					label("主代理将更新 docs/发布清单.md", 13, secondary, false)
					ui.Spacer()
					ui.Dynamic(func() {
						if showDiff.Get() {
							flat("收起改动", "chevronDown", secondary, func() { showDiff.Set(false) })
						} else {
							flat("查看改动", "chevronRight", secondary, func() { showDiff.Set(true) })
						}
					})
				})
				ui.Show(showDiff.Get, func() {
					original := editor.NewBuffer("**发布清单**\n\n待核对验收结果。\n")
					proposed := editor.NewBuffer(checklist)
					diff := &editor.DiffState{Old: original, New: proposed, Layout: editor.DiffUnified}
					editor.DiffView(diff).Label("待审批的文件改动").Style(s.Height(166), s.Width(s.Fill))
				})
			})
		case declined:
			label("写入已拒绝，尚未生成文件。", 14, orange, true)
			action("重新演示审批", false, d.reset)
		case ready:
			ui.Row().Style(hrow).Children(func() {
				icon("check", 16, green)
				label("已生成发布清单.md，请核对交付物。", 14, green, true)
				ui.Spacer()
				action("标记已验收", true, func() { d.state.Set(accepted) })
			})
		case accepted:
			label("任务已验收，交付物已保留。", 14, green, true)
		case stopped:
			label("演示已停止，草稿已保留。", 13, secondary, false)
		}
	})
}

func (d *demo) view() {
	d.ctx = ui.Current()
	ui.OnCleanup(d.abortReplay)
	if d.auto {
		d.cancel = d.ctx.After(1*time.Millisecond, d.replay)
	}
	ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill), s.Align(s.Stretch), s.Background(white), s.Font("Fusion Sans SC")).Children(func() {
		d.sidebar()
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Padding(22, 26), s.Gap(14)).Children(func() {
			ui.Row().Style(hrow).Children(func() {
				label("整理新版交付清单", 19, ink, true)
				ui.Spacer()
				d.status()
			})
			rule()
			ui.ScrollView().Style(s.Grow(1), s.MinHeight(0), s.Gap(14), s.Padding(2, 2)).Children(d.transcript)
			d.decision()
			d.composer()
		})
		ui.Box().Style(s.Width(1), s.Background(line))
		d.inspector()
	})
}
func main() {
	mygo.App.WhenReady(func() {
		d := newDemo()
		d.auto = true
		mygo.NewWindow(mygo.WindowOptions{Title: "AgentFusion  /  交互原型", Width: 1320, Height: 820, MinWidth: 1040, MinHeight: 700, Content: ui.View(d.view)})
	})
	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}
