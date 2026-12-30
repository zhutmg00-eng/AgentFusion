package views

import (
	"slices"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/components"
)

// navState 是左栏自己的界面状态：分组折叠、图标栏弹出层。展开/紧凑两种形态切换时保留。
type navState struct {
	groupOpen [4]*ui.Signal[bool]
	flyout    [4]*ui.Signal[bool]
}

func newNavState() *navState {
	ns := &navState{}
	for i := range ns.groupOpen {
		ns.groupOpen[i] = ui.NewSignal(true)
		ns.flyout[i] = ui.NewSignal(false)
	}
	return ns
}

// navPane 是 NavigationView 左栏（PR4）：顶部「新任务」（Ctrl+N）与带计数的「审阅队列」入口，
// 四个可折叠分组（需要我处理 / 运行中 / 待验收 / 已完成），选中项的强调色竖条在行间滑动。
// 窗口窄于 NavCompactThreshold 时收成 56 DIP 图标栏：分组变成「形状 + 计数」按钮，点开弹出该组任务。
//
// 本函数直接在 workbench 的视图体里调用（只运行一次），所以这里建的状态与 Ctrl+N 快捷键
// 属于整个工作台；形态切换只重建 ui.Dynamic 里的部分。
func navPane(m *Model, a Actions, compact *ui.Signal[bool]) {
	rs := reviewFor(m)
	ui.OnCleanup(func() { forgetReview(m, rs) })
	ns := newNavState()

	shown := ui.NewMemoFunc(func() []SessionSummary {
		ss := m.Sessions.Get()
		pid := m.ProjectID.Get()
		if pid == "" {
			return ss
		}
		out := make([]SessionSummary, 0, len(ss))
		for _, item := range ss {
			if item.ProjectID == pid {
				out = append(out, item)
			}
		}
		return out
	}, slices.Equal[[]SessionSummary])
	var groups [4]*ui.Memo[[]SessionSummary]
	for _, g := range TaskGroups {
		groups[g] = ui.NewMemoFunc(func() []SessionSummary { return GroupSessions(shown.Get())[g] }, slices.Equal[[]SessionSummary])
	}
	// 审阅队列跨项目：入口计数不随项目筛选变化（与 review.go 的队列同源）。
	queueLen := ui.NewMemo(func() int { return len(ReviewQueue(m.Sessions.Get())) })

	newTask := func() {
		rs.open.Set(false)
		if a.OnNewTask != nil {
			a.OnNewTask()
		}
	}
	ui.Shortcut(ui.Cmd, ui.KeyN, newTask)

	selectTask := func(id string) {
		rs.open.Set(false)
		if m.SelectSession(id) && a.OnSelectSession != nil {
			a.OnSelectSession(id)
		}
	}
	nav := navCtx{m: m, a: a, rs: rs, ns: ns, groups: groups, queueLen: queueLen, shown: shown,
		newTask: newTask, selectTask: selectTask, indKey: m}

	// 两种形态都常驻、按阈值隐藏（Hidden 不占位、不接收输入、保留内容）：跨过阈值不重建整栏，
	// 分组折叠与滚动位置也保留。两种形态的选中竖条用不同的共享身份，互不抢同一个共享元素。
	pane := nav
	pane.hidden = compact.Get
	pane.pane()
	rail := nav
	rail.indKey = ns
	rail.hidden = func() bool { return !compact.Get() }
	rail.rail()
}

// navCtx 把左栏两种形态共用的东西收在一起。
type navCtx struct {
	m          *Model
	a          Actions
	rs         *reviewState
	ns         *navState
	groups     [4]*ui.Memo[[]SessionSummary]
	queueLen   *ui.Memo[int]
	shown      *ui.Memo[[]SessionSummary]
	newTask    func()
	selectTask func(id string)
	// indKey 是任务行选中竖条的共享身份；弹出层里的行用自己的 key，不和左栏的竖条抢同一个共享元素。
	indKey any
	// hidden 为真时整栏隐藏（展开态与图标栏二选一）。
	hidden func() bool
}

func (n navCtx) newTaskSelected() bool {
	return n.m.Selected.Get() == "" && !n.rs.open.Get()
}

func (n navCtx) taskSelected(id string) bool {
	return n.m.Selected.Get() == id && !n.rs.open.Get()
}

// ---------- 展开态（264） ----------

var navItemStyle = s.Of(
	components.ListRow,
	s.Position(s.Relative), s.Direction(s.Horizontal), s.Align(s.Center), s.Justify(s.Start),
	s.Gap(components.SpaceM), s.MinHeight(components.NavItemHeight), s.Width(s.Fill), s.MinWidth(0),
	s.Padding(0, components.SpaceS+2, 0, components.SpaceM+2), s.Radius(components.RadiusControl), s.Shrink(0),
)

// navItem 是顶部固定入口（新任务、审阅队列、设置）：图标 + 文字 + 右侧附件，选中时 Subtle 底 + 竖条。
func (n navCtx) navItem(label string, icon components.IconName, selected func() bool, onClick func(), trailing func()) ui.Element {
	return ui.Button("").Label(label).OnClick(onClick).Selected(selected).Style(
		navItemStyle, s.When(selected, components.ListRowSelected),
	).Children(func() {
		components.SelectionIndicator(n.indKey, selected)
		components.Icon(icon, components.IconMd, components.TextColor)
		ui.Text(label).Style(s.FontSize(components.FontSizeBody), s.TextColor(components.TextColor), s.Grow(1), s.MinWidth(0), s.SingleLine(true))
		if trailing != nil {
			trailing()
		}
	})
}

func (n navCtx) pane() {
	m := n.m
	ui.Column().Style(
		s.Width(components.NavPaneWidth), s.Shrink(0), s.Background(s.Transparent), s.MinHeight(0),
		s.Padding(components.SpaceXS, components.SpaceS, components.SpaceM, components.SpaceS), s.Gap(2),
	).Hidden(n.hidden).Children(func() {
		n.navItem("新任务", components.IconAdd, n.newTaskSelected, n.newTask, func() {
			components.Caption("Ctrl+N").Style(s.TextColor(components.Text3Color), s.NoWrap(true))
		}).KeyShortcuts(ui.Cmd, ui.KeyN)
		n.navItem("审阅队列", components.IconReview, n.rs.open.Get, func() { openReview(m, n.a, n.rs) }, func() {
			ui.Show(func() bool { return n.queueLen.Get() > 0 }, func() {
				components.CountBadge(n.queueLen.Get, components.ToneReview, false).Style(components.MotionAppear)
			})
		})

		// 分组标题行：「任务」+ 项目筛选（原来的整行下拉缩到右侧）。
		ui.Row().Style(components.HRow, s.Padding(components.SpaceS+2, components.SpaceXS, components.SpaceXS, components.SpaceM+2), s.Shrink(0)).Children(func() {
			components.SectionLabel("任务")
			ui.Spacer()
			components.Icon(components.IconFolder, components.IconMd, components.Text3Color)
			projectFilter(m).Style(s.MaxWidth(140))
		})

		ui.ScrollView().Style(s.Grow(1), s.MinHeight(0), s.Gap(components.SpaceS+2)).Children(func() {
			ui.Show(func() bool { return len(n.shown.Get()) == 0 }, func() {
				components.Muted("还没有最近任务。").Style(s.Padding(components.SpaceXS, components.SpaceM+2))
			})
			for _, g := range TaskGroups {
				ui.Show(func() bool { return len(n.groups[g].Get()) > 0 }, func() {
					n.group(g)
				})
			}
		})

		components.Rule().Style(s.MarginY(components.SpaceXS))
		ui.Row().Style(components.HRow, s.Padding(0, components.SpaceXS, 0, components.SpaceM+2), s.Shrink(0)).Children(func() {
			// 连接状态：形状 + 文字，断线时是红色方块加文字，不只靠颜色。
			components.DynamicStatus(
				func() string { return m.Conn.Get().Label() },
				func() components.Tone { return m.Conn.Get().Tone() },
			).Style(s.Grow(1), s.MinWidth(0))
			components.ThemeSwitchButton(func() {
				if n.a.OnToggleTheme != nil {
					n.a.OnToggleTheme()
				}
			}).Tooltip("切换主题")
		})
		n.navItem("设置", components.IconSettings, func() bool { return false }, func() { openSettingsAction(m, n.a, SettingsModel) }, nil)
	})
}

// projectFilter 是项目筛选下拉（可访问名「项目筛选」）。
func projectFilter(m *Model) ui.Element {
	return ui.SelectNamed(m.ProjectID, func() []string {
		ps := m.Projects.Get()
		out := make([]string, 0, len(ps)+1)
		out = append(out, "")
		for _, p := range ps {
			out = append(out, p.ID)
		}
		return out
	}, func(id string) string {
		if id == "" {
			return "全部项目"
		}
		for _, p := range m.Projects.Peek() {
			if p.ID == id {
				return p.Name
			}
		}
		return id
	}).Label("项目筛选")
}

var groupHeaderStyle = s.Of(
	components.ListRow,
	s.Direction(s.Horizontal), s.Align(s.Center), s.Justify(s.Start), s.Gap(components.SpaceS),
	s.Padding(components.SpaceXS, components.SpaceS+2, components.SpaceXS, components.SpaceS), s.Width(s.Fill), s.Shrink(0),
)

// group 是一个可折叠分组：箭头 + 形状 + 标题 + 计数；只有「需要我处理」用琥珀标题与实底计数。
func (n navCtx) group(g TaskGroup) {
	open := n.ns.groupOpen[g]
	items := n.groups[g]
	count := func() int { return len(items.Get()) }
	titleColor := components.Text2Color
	if g == GroupNeedsMe {
		titleColor = components.ToneText(components.ToneNeedsMe)
	}
	ui.Column().Style(s.Gap(1), s.MinWidth(0), s.Shrink(0)).Children(func() {
		ui.Button("").Label(g.Title()).Expanded(open.Get).OnClick(func() { open.Set(!open.Peek()) }).Style(groupHeaderStyle).Children(func() {
			components.Chevron(open)
			components.Glyph(g.Tone(), components.GlyphSm)
			ui.Text(g.Title()).Style(s.FontSize(components.FontSizeCaption), s.FontWeight(s.Semibold), s.TextColor(titleColor), s.Grow(1))
			components.CountBadge(count, g.Tone(), g == GroupNeedsMe)
		})
		ui.Show(open.Get, func() {
			ui.Column().Style(s.Gap(1), s.MinWidth(0), components.MotionExpand).Children(func() {
				ui.For(items, func(item SessionSummary) string { return item.ID }, func(item SessionSummary) {
					n.taskRow(item, g)
				})
			})
		})
	})
}

var taskRowStyle = s.Of(
	components.ListRow,
	s.Position(s.Relative), s.Direction(s.Horizontal), s.Align(s.Center), s.Justify(s.Start),
	s.Gap(components.SpaceS+2), s.MinHeight(components.NavTaskRowHeight), s.Width(s.Fill), s.MinWidth(0),
	s.Padding(components.SpaceXS+2, components.SpaceS+2, components.SpaceXS+2, components.SpaceM+2), s.Radius(components.RadiusControl),
)

// taskRow 是分组里的一条任务：形状 + 标题 + 状态说明，右侧是审批数或更新时间。
func (n navCtx) taskRow(item SessionSummary, g TaskGroup) {
	selected := func() bool { return n.taskSelected(item.ID) }
	note := RowNote(item)
	if n.m.ProjectID.Peek() == "" && item.ProjectName != "" {
		note += " · " + item.ProjectName
	}
	tone := RowTone(item)
	noteColor := components.Text2Color
	if tone == components.ToneNeedsMe || tone == components.ToneFailed {
		noteColor = components.ToneText(tone)
	}
	ui.Button("").Label(item.Title).OnClick(func() { n.selectTask(item.ID) }).Selected(selected).Style(
		taskRowStyle, s.When(selected, components.ListRowSelected),
	).Children(func() {
		components.SelectionIndicator(n.indKey, selected)
		components.Glyph(tone, components.GlyphMd)
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(0), s.Align(s.Start)).Children(func() {
			ui.Text(item.Title).Style(s.FontSize(components.FontSizeBody), s.LineHeight(components.LineHeightBody),
				s.TextColor(components.TextColor), s.SingleLine(true), s.Width(s.Fill))
			ui.Text(note).Style(s.FontSize(components.FontSizeCaption), s.TextColor(noteColor), s.SingleLine(true), s.Width(s.Fill))
		})
		switch {
		case item.Approvals > 0:
			components.CountBadge(func() int { return item.Approvals }, components.ToneNeedsMe, true)
		case g == GroupDone && item.UpdatedAt != "":
			components.Caption(item.UpdatedAt).Style(s.TextColor(components.Text3Color), s.NoWrap(true))
		}
	})
}

// ---------- 紧凑态（56 图标栏） ----------

var railItemStyle = s.Of(
	components.ListRow,
	s.Position(s.Relative), s.Width(components.NavCompactItemSize), s.Height(components.NavCompactItemSize),
	s.Padding(0), s.Radius(components.RadiusControl), s.Align(s.Center), s.Justify(s.Center), s.Shrink(0),
	s.AlignSelf(s.Center),
)

// railItem 是图标栏的一个按钮：图标或形状居中，可访问名即完整说明，悬停给同样的提示。
func (n navCtx) railItem(label func() string, selected func() bool, onClick func(), icon func(), badge func()) ui.Element {
	return ui.Button("").Label(label).Tooltip(label).OnClick(onClick).Selected(selected).Style(
		railItemStyle, s.When(selected, components.ListRowSelected),
	).Children(func() {
		components.SelectionIndicator(n.indKey, selected)
		icon()
		if badge != nil {
			// 计数托在卡片色胶囊上，灰底计数压在图标上也清楚。
			ui.Box().Style(s.Position(s.Absolute), s.Top(0), s.Right(0), s.Radius(components.RadiusPill),
				s.Background(components.CardColor), s.Padding(1)).Children(badge)
		}
	})
}

func (n navCtx) rail() {
	m := n.m
	ui.Column().Style(
		s.Width(components.NavCompactWidth), s.Shrink(0), s.Background(s.Transparent), s.MinHeight(0),
		s.Padding(components.SpaceXS, 0, components.SpaceM, 0), s.Gap(components.SpaceXS), s.Align(s.Stretch),
	).Hidden(n.hidden).Children(func() {
		n.railItem(func() string { return "新任务" }, n.newTaskSelected, n.newTask, func() {
			components.Icon(components.IconAdd, components.IconMd, components.TextColor)
		}, nil).KeyShortcuts(ui.Cmd, ui.KeyN)
		n.railItem(func() string { return "审阅队列（" + itoa(n.queueLen.Get()) + " 项）" }, n.rs.open.Get,
			func() { openReview(m, n.a, n.rs) },
			func() { components.Icon(components.IconReview, components.IconMd, components.TextColor) },
			func() {
				ui.Show(func() bool { return n.queueLen.Get() > 0 }, func() {
					components.CountBadge(n.queueLen.Get, components.ToneReview, false).Style(components.MotionAppear)
				})
			})
		ui.Box().Style(s.Height(1), s.MarginX(components.SpaceS+2), s.MarginY(components.SpaceXS), s.Background(components.DividerColor), s.Shrink(0))

		ui.Show(func() bool { return len(n.shown.Get()) == 0 }, func() {
			ui.Box().Style(s.AlignSelf(s.Center), s.Padding(components.SpaceS)).Label("还没有最近任务").Tooltip("还没有最近任务").Children(func() {
				components.Glyph(components.TonePending, components.GlyphMd)
			})
		})
		for _, g := range TaskGroups {
			ui.Show(func() bool { return len(n.groups[g].Get()) > 0 }, func() {
				n.railGroup(g)
			})
		}

		ui.Spacer()
		n.railItem(func() string { return "切换主题" }, func() bool { return false }, func() {
			if n.a.OnToggleTheme != nil {
				n.a.OnToggleTheme()
			}
		}, components.ThemeSwitchIcon, nil)
		n.railItem(func() string { return "设置" }, func() bool { return false }, func() { openSettingsAction(m, n.a, SettingsModel) },
			func() { components.Icon(components.IconSettings, components.IconMd, components.TextColor) }, nil)
		// 连接状态：只剩形状，可访问名与提示给出文字。
		ui.Box().Style(s.AlignSelf(s.Center), s.Padding(components.SpaceXS)).
			Label(func() string { return m.Conn.Get().Label() }).Tooltip(func() string { return m.Conn.Get().Label() }).
			Children(func() {
				components.DynamicGlyph(func() components.Tone { return m.Conn.Get().Tone() }, components.GlyphSm)
			})
	})
}

// railGroup 是图标栏里的一个分组按钮：形状 + 计数；当前任务在该组时带竖条；点开弹出该组任务。
func (n navCtx) railGroup(g TaskGroup) {
	items := n.groups[g]
	open := n.ns.flyout[g]
	count := func() int { return len(items.Get()) }
	selected := func() bool {
		if n.rs.open.Get() {
			return false
		}
		id := n.m.Selected.Get()
		for _, item := range items.Get() {
			if item.ID == id {
				return true
			}
		}
		return false
	}
	label := func() string { return g.Title() + "（" + itoa(count()) + " 项）" }
	anchor := n.railItem(label, selected, func() { open.Set(!open.Peek()) },
		func() { components.Glyph(g.Tone(), components.GlyphMd) },
		func() { components.CountBadge(count, g.Tone(), g == GroupNeedsMe) },
	).Expanded(open.Get)
	ui.Popover(anchor, open, func(panel ui.Element) {
		panel.Label(g.Title()).Style(s.MinWidth(components.NavPaneWidth-components.SpaceL), s.MaxWidth(components.NavPaneWidth+components.Space4XL),
			s.Padding(components.SpaceXS+2), s.Gap(1), s.Radius(components.RadiusOverlay), components.ShadowFlyout)
		ui.Row().Style(components.HRow, s.Padding(components.SpaceXS, components.SpaceS+2)).Children(func() {
			components.Glyph(g.Tone(), components.GlyphSm)
			components.CaptionStrong(g.Title())
		})
		ui.For(items, func(item SessionSummary) string { return item.ID }, func(item SessionSummary) {
			n.taskRowIn(item, g, func() { open.Set(false) })
		})
	}, ui.Placement{Side: ui.SideRight, Offset: components.SpaceXS})
}

// taskRowIn 是弹出层里的任务行：选中后先关弹出层，再切换任务。
func (n navCtx) taskRowIn(item SessionSummary, g TaskGroup, close func()) {
	inner := n
	inner.indKey = n.ns.flyout[g]
	inner.selectTask = func(id string) {
		close()
		n.selectTask(id)
	}
	inner.taskRow(item, g)
}
