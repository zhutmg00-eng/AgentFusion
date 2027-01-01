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
	// mode 是展开态左栏的分组方式：0 按状态（默认，四个状态分组），1 按项目。
	mode *ui.Signal[int]
	// projOpen / showAll 按分组键记住折叠与「显示全部」（状态分组键是 "g<N>"，项目分组键是项目 ID）。
	projOpen map[string]*ui.Signal[bool]
	showAll  map[string]*ui.Signal[bool]
}

func (ns *navState) openFor(key string) *ui.Signal[bool] {
	if v := ns.projOpen[key]; v != nil {
		return v
	}
	v := ui.NewSignal(true)
	ns.projOpen[key] = v
	return v
}

func (ns *navState) allFor(key string) *ui.Signal[bool] {
	if v := ns.showAll[key]; v != nil {
		return v
	}
	v := ui.NewSignal(false)
	ns.showAll[key] = v
	return v
}

func newNavState() *navState {
	ns := &navState{mode: ui.NewSignal(0), projOpen: map[string]*ui.Signal[bool]{}, showAll: map[string]*ui.Signal[bool]{}}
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
func navPane(m *Model, a Actions, compact *ui.Signal[bool], search navSearch) {
	rs := reviewFor(m)
	ui.OnCleanup(func() { forgetReview(m, rs) })
	ns := newNavState()

	shown := ui.NewMemoFunc(func() []SessionSummary {
		// 按项目浏览时筛选器隐藏，切回状态分组再应用上次的选择。
		pid := ""
		if ns.mode.Get() == 0 {
			pid = m.ProjectID.Get()
		}
		query := ""
		if !compact.Get() && search.open.Get() {
			query = search.query.Get()
		}
		return FilterSessions(m.Sessions.Get(), pid, query)
	}, slices.Equal[[]SessionSummary])
	projectGroups := ui.NewMemoFunc(func() []ProjectGroup {
		return GroupByProject(shown.Get(), m.Projects.Get())
	}, projectGroupsEqual)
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
		projectGroups: projectGroups, search: search, newTask: newTask, selectTask: selectTask}

	// 两种形态都常驻、按阈值隐藏（Hidden 不占位、不接收输入、保留内容）：跨过阈值不重建整栏，
	// 分组折叠与滚动位置也保留。
	pane := nav
	pane.hidden = compact.Get
	pane.pane()
	rail := nav
	rail.hidden = func() bool { return !compact.Get() }
	rail.rail()
}

// navSearch 是左栏搜索的状态：标题栏左段的放大镜切换 open，query 过滤左栏分组。
// 属于整个工作台（标题栏与左栏共用），在 newPanelLayout 里建。
type navSearch struct {
	open  *ui.Signal[bool]
	query *ui.Signal[string]
}

// navCtx 把左栏两种形态共用的东西收在一起。
type navCtx struct {
	m        *Model
	a        Actions
	rs       *reviewState
	ns       *navState
	groups   [4]*ui.Memo[[]SessionSummary]
	queueLen *ui.Memo[int]
	shown    *ui.Memo[[]SessionSummary]
	// projectGroups 是「按项目」分组（项目列表顺序，未绑定项目的会话在最后）。
	projectGroups *ui.Memo[[]ProjectGroup]
	search        navSearch
	newTask       func()
	selectTask    func(id string)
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

		// 搜索：标题栏左段的放大镜打开，按标题过滤左栏全部分组；Esc 清空，再点放大镜收起。
		ui.Show(n.search.open.Get, func() {
			ui.Row().Style(s.PaddingTop(components.SpaceS), s.Shrink(0), components.MotionAppear).Children(func() {
				components.SearchField(n.search.query, "会话搜索", "搜索会话").Style(s.Width(s.Fill))
			})
		})

		// 分组标题行：分段「状态 / 项目」+ 项目筛选（只在按状态时）+ 添加项目。
		// 预算（264 侧栏，内容区约 224）：分段约 92、下拉钉在 projectFilterWidth、图标 32，余下交给 Spacer。
		ui.Row().Style(components.HRow, s.Gap(components.SpaceXS),
			s.Padding(components.SpaceL, components.SpaceXS, components.SpaceXS, components.SpaceXS), s.Shrink(0)).Children(func() {
			components.PillTabs(n.ns.mode, "会话分组", "状态", "项目")
			ui.Spacer()
			projectFilter(m).Style(s.Width(projectFilterWidth), s.MinWidth(projectFilterWidth), s.BorderWidth(0), s.Background(s.Transparent),
				components.CaptionText, s.MinHeight(navSubRowHeight)).Hidden(func() bool { return n.ns.mode.Get() == 1 })
			// 添加现有项目：与项目筛选同处一行（唯一入口，信息只在一处出现）。
			// 取消选择没有副作用；结果反馈条出现在中栏顶部。
			components.IconButton("添加项目", components.IconFolderAdd, func() {
				if n.a.OnAddProject != nil {
					n.a.OnAddProject()
				}
			}).Tooltip("选择本地文件夹，注册为项目")
		})

		ui.ScrollView().Style(s.Grow(1), s.MinHeight(0), s.Gap(components.SpaceM)).Children(func() {
			// 空态只有一行灰字：左栏本来就在说「这里是会话」，不再加图标圈与说明。
			ui.Show(func() bool { return len(n.shown.Get()) == 0 }, func() {
				ui.Text(func() string {
					if n.search.query.Get() != "" {
						return "没有匹配的会话"
					}
					return "还没有最近会话"
				}).Style(components.MetaText, s.Padding(components.SpaceS, components.NavRowPadX))
			})
			ui.Show(func() bool { return n.ns.mode.Get() == 0 }, func() {
				for _, g := range TaskGroups {
					ui.Show(func() bool { return len(n.groups[g].Get()) > 0 }, func() {
						n.group(g)
					})
				}
			}, func() {
				ui.For(n.projectGroups, func(pg ProjectGroup) string { return pg.Key }, func(pg ProjectGroup) {
					n.projectGroup(pg.Key, pg.Name)
				})
			})
		})

		// 底部状态栏：设置 / 主题两枚图标在左；右侧是当前会话的上下文占用（有数据才显示）与连接状态。
		// 已连接只剩一个小圆点（可访问名与提示给出文字）；连接中、重连中、断开时圆点旁出现灰字。
		ui.Row().Style(components.HRow, s.Gap(components.SpaceXS), s.Padding(components.SpaceS, components.SpaceXS, 0, 0), s.Shrink(0)).Children(func() {
			components.IconButton("设置", components.IconSettings, func() { openSettingsAction(m, n.a, SettingsModel) }).Tooltip("设置")
			components.ThemeSwitchButton(func() {
				if n.a.OnToggleTheme != nil {
					n.a.OnToggleTheme()
				}
			}).Tooltip("切换主题")
			ui.Spacer()
			contextPct := func() int {
				if m.ArtifactsOpen() {
					return -1
				}
				if d := m.Detail.Get(); d != nil && m.Selected.Get() != "" {
					return d.Usage.Percent()
				}
				return -1
			}
			ui.Show(func() bool { return contextPct() >= 0 }, func() {
				label := func() string { return "上下文 " + itoa(contextPct()) + "%" }
				ui.Row().Label(label).Tooltip(label).Style(components.HRow, s.Gap(components.SpaceXS), s.PaddingX(components.SpaceXS), components.MotionAppear).Children(func() {
					components.Icon(components.IconGauge, components.IconSm+2, components.MetaColor)
					ui.Text(func() string { return itoa(contextPct()) + "%" }).Style(components.MetaText, components.NumericText, s.NoWrap(true))
				})
			})
			ui.Row().Label(func() string { return m.Conn.Get().Label() }).Tooltip(func() string { return m.Conn.Get().Label() }).
				Style(components.HRow, s.Gap(components.QuietGap), s.PaddingX(components.SpaceS), s.MinWidth(0), s.Shrink(1)).Children(func() {
				components.DynamicStatusDot(func() components.Tone { return m.Conn.Get().Tone() }, components.DotSize)
				ui.Show(func() bool { return m.Conn.Get() != ConnOnline }, func() {
					ui.Text(func() string { return m.Conn.Get().Label() }).Style(components.MetaText, s.SingleLine(true), s.MinWidth(0))
				})
			})
		})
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
			n.limitedRows("g"+itoa(int(g)), items.Get, g)
		})
	})
}

// limitedRows 是一个分组展开后的行：默认只显示前 SidebarRowLimit 条，
// 其余收进一行灰字「显示全部 · 还有 N 条」（展开后变「收起」）。
func (n navCtx) limitedRows(key string, items func() []SessionSummary, g TaskGroup) {
	all := n.ns.allFor(key)
	// 搜索时不截断：要找的那条可能在第 6 条之后。
	searching := func() bool { return n.search.query.Get() != "" }
	head := ui.NewMemoFunc(func() []SessionSummary {
		xs := items()
		if searching() || len(xs) <= components.SidebarRowLimit {
			return xs
		}
		return xs[:components.SidebarRowLimit]
	}, slices.Equal[[]SessionSummary])
	rest := ui.NewMemoFunc(func() []SessionSummary {
		xs := items()
		if searching() || len(xs) <= components.SidebarRowLimit {
			return nil
		}
		return xs[components.SidebarRowLimit:]
	}, slices.Equal[[]SessionSummary])
	hidden := func() int { return len(items()) - components.SidebarRowLimit }
	// 前 5 条与「显示全部」之后的其余行各在自己的块里：展开其余行只有新块长高，
	// 前 5 条所在的块不变，高度动画不会连带整组重排（600 ms 内静止）。
	ui.Column().Style(s.Gap(1), s.MinWidth(0), components.MotionExpand).Children(func() {
		ui.For(head, func(item SessionSummary) string { return item.ID }, func(item SessionSummary) {
			n.taskRow(item, g)
		})
	})
	ui.Show(func() bool { return all.Get() && len(rest.Get()) > 0 }, func() {
		ui.Column().Style(s.Gap(1), s.MinWidth(0), components.MotionExpand).Children(func() {
			ui.For(rest, func(item SessionSummary) string { return item.ID }, func(item SessionSummary) {
				n.taskRow(item, g)
			})
		})
	})
	ui.Show(func() bool { return hidden() > 0 && !searching() }, func() {
		label := func() string {
			if all.Get() {
				return "收起"
			}
			return "显示全部 · 还有 " + itoa(hidden()) + " 条"
		}
		ui.Button("").Label(label).Expanded(all.Get).OnClick(func() { all.Set(!all.Peek()) }).Style(showAllStyle).Children(func() {
			components.Chevron(all)
			ui.Text(label).Style(components.MetaText, components.NumericText, s.NoWrap(true))
		})
	})
}

var showAllStyle = s.Of(
	components.ListRow,
	s.Direction(s.Horizontal), s.Align(s.Center), s.Justify(s.Start), s.Gap(components.SpaceXS),
	s.MinHeight(navSubRowHeight), s.Padding(0, components.NavRowPadX), s.AlignSelf(s.Start), s.Shrink(0),
)

// projectGroup 是「按项目」的一个分组：箭头在前 + 文件夹线框图标 + 深色项目名 + 灰色计数，
// 组内会话行略缩进（参考 Alma：项目是一级，会话是二级）。
func (n navCtx) projectGroup(key, name string) {
	open := n.ns.openFor("p:" + key)
	items := ui.NewMemoFunc(func() []SessionSummary {
		for _, pg := range n.projectGroups.Get() {
			if pg.Key == key {
				return pg.Sessions
			}
		}
		return nil
	}, slices.Equal[[]SessionSummary])
	icon := components.IconFolder
	if key == "" {
		icon = components.IconChat
	}
	ui.Column().Style(s.Gap(1), s.MinWidth(0), s.Shrink(0)).Children(func() {
		ui.Button("").Label(name).Tooltip(name).Expanded(open.Get).OnClick(func() { open.Set(!open.Peek()) }).Style(projectHeaderStyle).Children(func() {
			components.Chevron(open)
			components.Icon(icon, components.IconMd, components.Text2Color)
			ui.Text(name).Style(components.BodyPlainText, s.SingleLine(true), s.MinWidth(0), s.Shrink(1))
			ui.Spacer()
			components.MetaCount(func() int { return len(items.Get()) })
		})
		ui.Show(open.Get, func() {
			ui.Column().Style(s.PaddingLeft(components.SpaceL), s.MinWidth(0)).Children(func() {
				n.limitedRows("p:"+key, items.Get, GroupDone)
			})
		})
	})
}

var projectHeaderStyle = s.Of(
	components.ListRow,
	s.Direction(s.Horizontal), s.Align(s.Center), s.Justify(s.Start), s.Gap(components.SpaceXSPlus),
	s.MinHeight(components.NavRowHeight), s.Padding(0, components.NavRowPadX, 0, components.SpaceXS), s.Width(s.Fill), s.Shrink(0),
)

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
