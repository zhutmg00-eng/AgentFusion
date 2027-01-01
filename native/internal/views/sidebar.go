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

// navPane 是左栏（PR4，ui-restraint 克制版）：顶部「新对话」（Ctrl+N）与「审阅队列」两条平实入口，
// 四个可折叠分组（需要我处理 / 运行中 / 待验收 / 已完成）。分组标题是 12 号灰字 + 灰色计数；
// 任务行单行：8 DIP 状态点 + 标题 + 右侧唯一优先状态；选中是灰色圆角底，没有竖条与彩色徽标。
// 窗口窄于 NavCompactThreshold 时收成 56 DIP 图标栏：分组变成「小圆点 + 灰色计数」按钮，点开弹出该组任务。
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
		if m.ArtifactsOpen() {
			m.CloseArtifacts()
		}
		rs.open.Set(false)
		if a.OnNewTask != nil {
			a.OnNewTask()
		}
	}
	ui.Shortcut(ui.Cmd, ui.KeyN, newTask)

	selectTask := func(id string) {
		if m.ArtifactsOpen() {
			m.CloseArtifacts()
		}
		rs.open.Set(false)
		if m.SelectSession(id) && a.OnSelectSession != nil {
			a.OnSelectSession(id)
		}
	}
	nav := navCtx{m: m, a: a, rs: rs, ns: ns, groups: groups, queueLen: queueLen, shown: shown,
		newTask: newTask, selectTask: selectTask}

	// 两种形态都常驻、按阈值隐藏（Hidden 不占位、不接收输入、保留内容）：跨过阈值不重建整栏，
	// 分组折叠与滚动位置也保留。
	pane := nav
	pane.hidden = compact.Get
	pane.pane()
	rail := nav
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
	// hidden 为真时整栏隐藏（展开态与图标栏二选一）。
	hidden func() bool
}

func (n navCtx) newTaskSelected() bool {
	return n.m.Selected.Get() == "" && !n.rs.open.Get() && !n.m.ArtifactsOpen()
}

func (n navCtx) taskSelected(id string) bool {
	return n.m.Selected.Get() == id && !n.rs.open.Get() && !n.m.ArtifactsOpen()
}

// ---------- 展开态（264） ----------

var navItemStyle = s.Of(
	components.ListRow,
	s.Position(s.Relative), s.Direction(s.Horizontal), s.Align(s.Center), s.Justify(s.Start),
	s.Gap(components.SpaceSPlus), s.MinHeight(components.NavRowHeight), s.Width(s.Fill), s.MinWidth(0),
	s.Padding(0, components.NavRowPadX), s.Radius(components.RadiusRow), s.Shrink(0),
)

// navItem 是顶部固定入口（新对话、审阅队列、设置）：单色图标 + 文字 + 右侧灰色附件，选中时灰色圆角底。
func (n navCtx) navItem(label string, icon components.IconName, selected func() bool, onClick func(), trailing func()) ui.Element {
	return ui.Button("").Label(label).OnClick(onClick).Selected(selected).Style(
		navItemStyle, s.When(selected, components.ListRowSelected),
	).Children(func() {
		components.Icon(icon, components.IconMd, components.Text2Color)
		ui.Text(label).Style(components.BodyPlainText, s.Grow(1), s.MinWidth(0), s.SingleLine(true), s.When(selected, s.FontWeight(components.WeightMedium)))
		if trailing != nil {
			trailing()
		}
	})
}

func (n navCtx) pane() {
	m := n.m
	ui.Column().Style(
		s.Width(components.NavPaneWidth), s.Shrink(0), s.Background(s.Transparent), s.MinHeight(0),
		s.Padding(components.SpaceXS, components.SpaceSPlus, components.SpaceM, components.SpaceSPlus), s.Gap(components.Space2XS),
	).Hidden(n.hidden).Children(func() {
		// 自然对话化 §01「把『新任务』改为『新对话』」：入口文案与面板标题一致。
		n.navItem("新对话", components.IconAdd, n.newTaskSelected, n.newTask, func() {
			ui.Text("Ctrl+N").Style(components.MetaText, components.NumericText, s.NoWrap(true))
		}).KeyShortcuts(ui.Cmd, ui.KeyN)
		n.navItem("审阅队列", components.IconReview, n.rs.open.Get, func() { openReview(m, n.a, n.rs) }, func() {
			ui.Show(func() bool { return n.queueLen.Get() > 0 }, func() {
				components.MetaCount(n.queueLen.Get).Style(components.MotionAppear)
			})
		})
		// 「产物」入口（02-artifacts.md §01）：与 Lane C 的「新对话 / 审阅队列 / 按项目组织的任务」共存。
		n.navArtifactsItem()

		// 分组标题行：灰色小字「最近会话」+ 项目筛选 + 添加项目。
		// 预算（264 侧栏）：标题不换行，下拉钉在 projectFilterWidth，右缘与下方分组的
		// 行内留白对齐；三者之外全部交给 Spacer，谁都不许挤谁。
		ui.Row().Style(components.HRow,
			s.Padding(components.SpaceL, components.NavRowPadX, components.SpaceXS, components.NavRowPadX), s.Shrink(0)).Children(func() {
			ui.Text("最近会话").Style(components.MetaText, s.NoWrap(true))
			ui.Spacer()
			projectFilter(m).Style(s.Width(projectFilterWidth), s.MinWidth(projectFilterWidth), s.BorderWidth(0), s.Background(s.Transparent),
				components.CaptionText, s.MinHeight(navSubRowHeight))
			// 添加现有项目：与项目筛选同处一行（唯一入口，信息只在一处出现）。
			// 取消选择没有副作用；结果反馈条出现在中栏顶部。
			components.IconButton("添加项目", components.IconFolderAdd, func() {
				if n.a.OnAddProject != nil {
					n.a.OnAddProject()
				}
			}).Tooltip("选择本地文件夹，注册为项目")
		})

		ui.ScrollView().Style(s.Grow(1), s.MinHeight(0), s.Gap(components.SpaceM)).Children(func() {
			ui.Show(func() bool { return len(n.shown.Get()) == 0 }, func() {
				components.EmptyStateCompact(components.IconChat, "还没有最近会话", "新对话会出现在这里", nil)
			})
			for _, g := range TaskGroups {
				ui.Show(func() bool { return len(n.groups[g].Get()) > 0 }, func() {
					n.group(g)
				})
			}
		})

		ui.Row().Style(components.HRow, s.Padding(components.SpaceS, 0, 0, components.NavRowPadX), s.Shrink(0)).Children(func() {
			// 连接状态：小圆点 + 灰字，断线时是红点加「断开」文字，不只靠颜色。
			components.DynamicQuietStatus(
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
	name := func(id string) string {
		if id == "" {
			return "全部项目"
		}
		for _, p := range m.Projects.Get() {
			if p.ID == id {
				return p.Name
			}
		}
		return id
	}
	return ui.SelectNamed(m.ProjectID, func() []string {
		ps := m.Projects.Get()
		out := make([]string, 0, len(ps)+1)
		out = append(out, "")
		for _, p := range ps {
			out = append(out, p.ID)
		}
		return out
	}, func(id string) string { return projectMenuName(name(id)) }).Label("项目筛选").Tooltip(func() string { return name(m.ProjectID.Get()) })
}

var groupHeaderStyle = s.Of(
	components.ListRow,
	s.Direction(s.Horizontal), s.Align(s.Center), s.Justify(s.Start), s.Gap(components.SpaceXSPlus),
	s.MinHeight(navSubRowHeight), s.Padding(0, components.NavRowPadX), s.Width(s.Fill), s.Shrink(0),
)

// group 是一个可折叠分组：灰色小字标题 + 灰色计数 + 箭头（悬停才显眼），没有形状与彩色徽标。
func (n navCtx) group(g TaskGroup) {
	open := n.ns.groupOpen[g]
	items := n.groups[g]
	count := func() int { return len(items.Get()) }
	ui.Column().Style(s.Gap(1), s.MinWidth(0), s.Shrink(0)).Children(func() {
		ui.Button("").Label(g.Title()).Expanded(open.Get).OnClick(func() { open.Set(!open.Peek()) }).Style(groupHeaderStyle).Children(func() {
			ui.Text(g.Title()).Style(components.MetaText, s.NoWrap(true))
			components.MetaCount(count)
			ui.Spacer()
			components.Chevron(open)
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
	s.Gap(components.SpaceSPlus), s.MinHeight(components.NavRowHeight), s.Width(s.Fill), s.MinWidth(0),
	s.Padding(0, components.NavRowPadX), s.Radius(components.RadiusRow),
)

// taskRow 是分组里的一条任务：8 DIP 状态点 + 标题 + 右侧唯一优先状态
// （groups.RowTrailingNote：待审批 > 异常 > 运行中 > 未读 > 时间）；完整状态说明在提示里
// （分组标题本身就是状态文字，行内不再重复第二行）。
func (n navCtx) taskRow(item SessionSummary, g TaskGroup) {
	selected := func() bool { return n.taskSelected(item.ID) }
	note := RowNote(item)
	if n.m.ProjectID.Peek() == "" && item.ProjectName != "" {
		note += " · " + item.ProjectName
	}
	tone := RowTone(item)
	// TODO(未读接线)：会话未读计数进入 summary 后传真实值；当前先传 false，
	// 行尾按前四档（待审批 / 异常 / 运行中 / 时间）取优先级。
	trailing := RowTrailingNote(item, false)
	ui.Button("").Label(item.Title).Tooltip(item.Title+"\n"+note).OnClick(func() { n.selectTask(item.ID) }).Selected(selected).Style(
		taskRowStyle, s.When(selected, components.ListRowSelected),
	).Children(func() {
		components.QuietDot(tone, components.DotSize)
		ui.Text(item.Title).Style(components.BodyPlainText,
			s.SingleLine(true), s.Grow(1), s.MinWidth(0), components.MotionStatus,
			s.When(selected, s.FontWeight(components.WeightMedium)),
			s.TextColor(func() s.Color {
				if selected() {
					return components.TextColor
				}
				return components.Text2Color
			}))
		if trailing != "" {
			// 「需要处理」（异常 / 失败）用柔和红字，其余行尾状态与时间仍是灰字。
			ui.Text(trailing).Style(components.MetaText, components.NumericText, s.NoWrap(true), s.Shrink(0),
				s.When(item.State == StateNeedsAttention && item.Approvals == 0, s.TextColor(components.FailedTextColor)))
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
		icon()
		if badge != nil {
			// 灰色计数贴在右上角，托一层窗口底色，压在图标上也清楚。
			ui.Box().Style(s.Position(s.Absolute), s.Top(badgeInsetTop), s.Right(badgeInset), s.Radius(components.RadiusPill),
				s.Background(components.MicaColor), s.PaddingX(components.Space2XS)).Children(badge)
		}
	})
}

func (n navCtx) rail() {
	m := n.m
	ui.Column().Style(
		s.Width(components.NavCompactWidth), s.Shrink(0), s.Background(s.Transparent), s.MinHeight(0),
		s.Padding(components.SpaceXS, 0, components.SpaceM, 0), s.Gap(components.SpaceXS), s.Align(s.Stretch),
	).Hidden(n.hidden).Children(func() {
		n.railItem(func() string { return "新对话" }, n.newTaskSelected, n.newTask, func() {
			components.Icon(components.IconAdd, components.IconMd, components.TextColor)
		}, nil).KeyShortcuts(ui.Cmd, ui.KeyN)
		n.railItem(func() string { return "审阅队列（" + itoa(n.queueLen.Get()) + " 项）" }, n.rs.open.Get,
			func() { openReview(m, n.a, n.rs) },
			func() { components.Icon(components.IconReview, components.IconMd, components.TextColor) },
			func() {
				ui.Show(func() bool { return n.queueLen.Get() > 0 }, func() {
					components.MetaCount(n.queueLen.Get).Style(components.MotionAppear)
				})
			})
		n.railArtifactsItem()
		ui.Box().Style(s.Height(1), s.MarginX(components.SpaceSPlus), s.MarginY(components.SpaceXS), s.Background(components.DividerColor), s.Shrink(0))

		ui.Show(func() bool { return len(n.shown.Get()) == 0 }, func() {
			ui.Box().Style(s.AlignSelf(s.Center), s.Padding(components.SpaceS)).Label("还没有最近会话").Tooltip("还没有最近会话").Children(func() {
				components.StatusDot(components.TonePending, dotRingSize)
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
				components.DynamicStatusDot(func() components.Tone { return m.Conn.Get().Tone() }, components.DotSize)
			})
	})
}

// railGroup 是图标栏里的一个分组按钮：小圆点 + 灰色计数；当前任务在该组时是灰色选中底；点开弹出该组任务。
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
		func() { components.StatusDot(g.Tone(), dotRingSize) },
		func() { components.MetaCount(count) },
	).Expanded(open.Get)
	ui.Popover(anchor, open, func(panel ui.Element) {
		panel.Label(g.Title()).Style(s.MinWidth(components.NavPaneWidth-components.SpaceL), s.MaxWidth(components.NavPaneWidth+components.Space4XL),
			s.Padding(components.SpaceXSPlus), s.Gap(1), s.Radius(components.RadiusOverlay), components.ShadowFlyout)
		ui.Row().Style(components.HRow, s.Padding(components.SpaceXS, components.SpaceSPlus)).Children(func() {
			ui.Text(g.Title()).Style(components.MetaText)
		})
		ui.For(items, func(item SessionSummary) string { return item.ID }, func(item SessionSummary) {
			n.taskRowIn(item, g, func() { open.Set(false) })
		})
	}, ui.Placement{Side: ui.SideRight, Offset: components.SpaceXS})
}

// taskRowIn 是弹出层里的任务行：选中后先关弹出层，再切换任务。
func (n navCtx) taskRowIn(item SessionSummary, g TaskGroup, close func()) {
	inner := n
	inner.selectTask = func(id string) {
		close()
		n.selectTask(id)
	}
	inner.taskRow(item, g)
}
