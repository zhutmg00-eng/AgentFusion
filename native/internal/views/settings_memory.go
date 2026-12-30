package views

import (
	"fmt"
	"slices"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/components"
)

// memoryScopeLabel maps the server scope to the Chinese tag shown on entries.
func memoryScopeLabel(scope string) string {
	switch scope {
	case "global":
		return "全局"
	case "room":
		return "会话"
	case "bot":
		return "机器人"
	default:
		return scope
	}
}

// memoryStatsCaption is the "共 N 条 · 置顶 M 条 · 全局 a · 会话 b" line in the group header.
func memoryStatsCaption(st SettingsState) string {
	if st.MemoryStats == nil {
		return ""
	}
	ms := st.MemoryStats
	parts := []string{fmt.Sprintf("共 %d 条", ms.Total)}
	if ms.Pinned > 0 {
		parts = append(parts, fmt.Sprintf("置顶 %d 条", ms.Pinned))
	}
	for _, scope := range []string{"global", "room", "bot"} {
		if n := ms.ByScope[scope]; n > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", memoryScopeLabel(scope), n))
		}
	}
	return strings.Join(parts, " · ")
}

// memorySearch runs a search (or a full refresh when the query is blank).
func memorySearch(m *Model, a Actions) {
	if a.OnSearchMemory == nil && a.OnRefreshMemory == nil {
		return
	}
	q := strings.TrimSpace(m.SettingsMemorySearch.Get())
	if q == "" {
		if a.OnRefreshMemory != nil {
			a.OnRefreshMemory()
		}
		return
	}
	if a.OnSearchMemory != nil {
		a.OnSearchMemory(q)
	}
}

// settingsMemorySection 渲染记忆分区（/api/memory）。
// 新增 / 编辑 / 删除 / 置顶全部走真实回调，列表只显示服务端返回的条目。
func settingsMemorySection(m *Model, a Actions) {
	st := func() SettingsState { return m.Settings.Get() }
	editing := func(id string) bool { return m.SettingsMemoryEditID.Get() == id }

	settingsPageTitle("记忆", "跨会话保留的持久记忆；置顶条目会优先注入上下文。")

	ui.Show(func() bool { return st().MemoryError != "" }, func() {
		inlineMessage(func() string { return st().MemoryError }, components.ToneFailed)
	})
	ui.Show(func() bool { return st().MemoryNotice != "" }, func() {
		inlineMessage(func() string { return st().MemoryNotice }, components.ToneDone)
	})
	ui.Show(func() bool { return st().MemoryBusy }, func() {
		components.Status("正在加载…", components.ToneRunning).Style(components.MotionAppear)
	})

	// ---- 记忆条目 ----
	entriesMemo := ui.NewMemoFunc(func() []MemoryEntry { return m.Settings.Get().MemoryEntries }, func(a, b []MemoryEntry) bool { return slices.EqualFunc(a, b, memoryEntryEqual) })
	settingsGroupHeader("记忆条目", func() {
		ui.Show(func() bool { return memoryStatsCaption(st()) != "" }, func() {
			ui.Text(func() string { return memoryStatsCaption(st()) }).
				Style(s.FontSize(components.FontSizeCaption), s.TextColor(components.Text2Color))
		})
		refreshBtn := components.SubtleButton("刷新", func() {
			if a.OnRefreshMemory != nil {
				a.OnRefreshMemory()
			}
		})
		refreshBtn.Disabled(func() bool { return st().MemoryBusy })
	})

	// ---- 搜索 ----
	settingsCardWithBody(components.IconSearch, "搜索记忆", "按关键词检索全部作用域；清空后回到完整列表。", nil, func() {
		ui.Row().Style(components.HRow, s.MinWidth(0)).Children(func() {
			ui.TextInput(m.SettingsMemorySearch).
				Placeholder("输入关键词后回车搜索…").
				OnSubmit(func() { memorySearch(m, a) }).
				Label("记忆关键词").
				Style(s.Grow(1), s.MinWidth(0))
			searchBtn := components.SubtleButton("搜索", func() { memorySearch(m, a) })
			searchBtn.Disabled(func() bool { return st().MemoryBusy })
			ui.Show(func() bool { return m.SettingsMemorySearch.Get() != "" }, func() {
				components.SubtleButton("清除", func() {
					m.SettingsMemorySearch.Set("")
					if a.OnRefreshMemory != nil {
						a.OnRefreshMemory()
					}
				})
			})
		})
	})

	// ---- 新增记忆 ----
	settingsCardWithBody(components.IconMemory, "新增记忆", "保存后立即可被检索与注入；勾选置顶可优先注入。", func() {
		// 置顶开关：与 shell.go 的检查器切换同一做法——Selected 语义 + s.Checked 覆盖默认强调色。
		ui.Button("置顶").Selected(func() bool { return m.SettingsMemoryPinDraft.Get() }).OnClick(func() {
			m.SettingsMemoryPinDraft.Set(!m.SettingsMemoryPinDraft.Peek())
		}).Style(
			s.Checked(s.Background(components.SubtleColor), s.BorderColor(components.StrokeStrongColor), s.TextColor(components.AccentTextColor)),
			s.When(func() bool { return m.SettingsMemoryPinDraft.Get() }, s.FontWeight(s.Semibold)),
		)
	}, func() {
		ui.TextArea(m.SettingsMemoryDraft).Placeholder("输入要记住的内容…").Lines(2, 6).Label("新增记忆内容")
		ui.Row().Style(components.HRow, s.MinWidth(0)).Children(func() {
			saveBtn := components.AccentButton("保存记忆", func() {
				draft := strings.TrimSpace(m.SettingsMemoryDraft.Peek())
				if draft != "" && a.OnAddMemory != nil {
					a.OnAddMemory(draft, m.SettingsMemoryPinDraft.Get())
				}
			})
			saveBtn.Disabled(func() bool { return st().MemoryBusy || strings.TrimSpace(m.SettingsMemoryDraft.Get()) == "" })
			components.SubtleButton("清空", func() {
				m.SettingsMemoryDraft.Set("")
				m.SettingsMemoryPinDraft.Set(false)
			})
		})
	})

	// ---- 条目列表 ----
	ui.Show(func() bool { return len(entriesMemo.Get()) == 0 }, func() {
		components.EmptyStateCompact(components.IconMemory, "暂无记忆条目", "跨会话记住的偏好与事实会出现在这里", nil)
	}, func() {
		ui.Column().Style(s.Gap(components.SpaceS), s.MinWidth(0)).Children(func() {
			ui.For(entriesMemo, func(e MemoryEntry) string { return e.ID }, func(e MemoryEntry) {
				ui.Column().Style(components.CardSurface, s.Padding(components.SpaceM, components.PadCardX), s.Gap(components.SpaceS), s.MinWidth(0), s.Shrink(0)).Children(func() {
					ui.Show(func() bool { return !editing(e.ID) }, func() {
						// 竖直居中：文字、标签与 32 DIP 按钮同一条中线（顶对齐时标签比按钮高出半格）。
						ui.Row().Style(components.HRow, s.Align(s.Center), s.MinWidth(0)).Children(func() {
							ui.Text(e.Content).Selectable().Style(s.FontSize(components.FontSizeBody), s.LineHeight(components.LineHeightBody), s.TextColor(components.TextColor), s.Grow(1), s.MinWidth(0))
							if e.Pinned {
								components.Badge("置顶", components.ToneDone)
							}
							components.Tag(memoryScopeLabel(e.Scope))
							editBtn := components.SubtleButton("编辑", func() {
								m.SettingsMemoryEditID.Set(e.ID)
								m.SettingsMemoryEditBody.Set(e.Content)
							})
							editBtn.Label("编辑 " + e.ID)
							delBtn := components.DangerButton("删除", func() {
								if a.OnDeleteMemory != nil {
									a.OnDeleteMemory(e.ID)
								}
							})
							delBtn.Label("删除 " + e.ID)
							editBtn.Disabled(func() bool { return st().MemoryBusy })
							delBtn.Disabled(func() bool { return st().MemoryBusy })
						})
					}, func() {
						// 就地编辑：只替换当前行的内容，其他行保持不动。
						ui.Column().Style(s.Gap(components.SpaceXS), s.MinWidth(0)).Children(func() {
							ui.TextArea(m.SettingsMemoryEditBody).Lines(2, 6).Label("编辑记忆内容")
							ui.Row().Style(components.HRow, s.Justify(s.End)).Children(func() {
								saveBtn := components.SubtleButton("保存", func() {
									body := strings.TrimSpace(m.SettingsMemoryEditBody.Peek())
									if body != "" && a.OnUpdateMemory != nil {
										a.OnUpdateMemory(e.ID, body, e.Pinned)
									}
								})
								saveBtn.Disabled(func() bool { return st().MemoryBusy || strings.TrimSpace(m.SettingsMemoryEditBody.Get()) == "" })
								saveBtn.Label("保存编辑 " + e.ID)
								components.SubtleButton("取消", func() { m.SettingsMemoryEditID.Set("") })
							})
						})
					})
				})
			})
		})
	})
}
