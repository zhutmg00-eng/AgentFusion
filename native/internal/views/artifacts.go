// artifacts.go 是产物页视图（docs/product-update/02-artifacts.md §01，Wave 1）。
//
// 本文件只提供纯视图与数据模型，不注册导航：rail/navpane 的「产物」入口由
// Wave 2 集成时接线（PRODUCT_UPDATE_PLAN：视图不 import host/client/state）。
// 版式遵循 docs/UI_RESTRAINT.md：紧凑横行 + 单色文件图标 + 灰字元信息，
// 层级靠字重与灰阶；没有彩色竖条、计数徽章或虚构封面——缩略图只在真有
// 位图（Thumb 非 nil）时显示，否则就是一枚文件图标。
package views

import (
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/components"
)

// ArtifactItem 是产物页里的一份成果。字段是纯数据：调用方换快照（新指针）
// 而不是就地改它；DeliveredAt 已格式化，模型不做时钟读取以外的 I/O。
type ArtifactItem struct {
	ID           string
	Title        string
	Type         string // image / table / document / code / text / archive / executable / file
	Version      int    // 可用版本（当前版丢失回落上一版时是回落后的版本号）
	Fallback     bool   // 当前版文件丢失，显示的是上一版
	SessionID    string
	SessionTitle string
	DeliveredAt  string
	// Thumb 是真实缩略图位图（图片类成果按需回填）。nil 时不画任何占位框。
	Thumb *ui.Bitmap
}

// VersionLabel 是行尾的版本灰字：v3；回落时 v2（上一版）。
func (a ArtifactItem) VersionLabel() string {
	if a.Version <= 0 {
		return ""
	}
	if a.Fallback {
		return "v" + itoa(a.Version) + "（上一版）"
	}
	return "v" + itoa(a.Version)
}

// TypeLabel 是类型的中文名（只描述预览方式，不猜测重要性）。
func (a ArtifactItem) TypeLabel() string {
	switch a.Type {
	case "image":
		return "图片"
	case "table":
		return "表格"
	case "document":
		return "文档"
	case "code":
		return "代码"
	case "text":
		return "文本"
	case "archive":
		return "压缩包"
	case "executable":
		return "可执行"
	default:
		return "文件"
	}
}

// MetaLabel 是行尾的一行灰字：版本 · 类型 · 交付时间（没有的字段不显示，
// 不拼出「v0」或「文件 ·」这类占位）。
func (a ArtifactItem) MetaLabel() string {
	parts := make([]string, 0, 3)
	if v := a.VersionLabel(); v != "" {
		parts = append(parts, v)
	}
	parts = append(parts, a.TypeLabel())
	if a.DeliveredAt != "" {
		parts = append(parts, a.DeliveredAt)
	}
	return strings.Join(parts, " · ")
}

// SessionLabel 是来源会话的显示名：有标题用标题，没有用 ID，都没有返回空。
func (a ArtifactItem) SessionLabel() string {
	if a.SessionTitle != "" {
		return a.SessionTitle
	}
	return a.SessionID
}

// ArtifactGroup 是首页一个项目的分组：项目名 + 有效成果总数 + 最近三份。
type ArtifactGroup struct {
	ProjectID   string
	ProjectName string
	Total       int
	Latest      []ArtifactItem
}

// ArtifactProject 是项目页数据：某个项目的全部有效成果（支持分页加载）。
type ArtifactProject struct {
	ProjectID   string
	ProjectName string
	Total       int
	HasMore     bool
	Items       []ArtifactItem
}

// ArtifactsModel 是产物页的模型（信号属于主线程，Set 方法由装配代码调用）。
type ArtifactsModel struct {
	// Groups 是首页分组（按最近正式交付排序）。
	Groups *ui.Signal[[]ArtifactGroup]
	// Project 是项目页数据；nil 时项目页显示空态。
	Project *ui.Signal[*ArtifactProject]
	// Filter 是项目页的名称筛选（本地过滤已加载数据，零模型调用）。
	Filter *ui.Signal[string]
	// projectID 是项目页当前请求的项目 ID（"" = 首页）。入口按它决定拉首页还是项目分页。
	projectID *ui.Signal[string]
	// Loading 为真表示正在拉取产物数据（首页或项目页）；错误只显示一句灰字。
	Loading *ui.Signal[bool]
	Error   *ui.Signal[string]
	// ThumbLoaders 记录已经发起过缩略图回填的成果 ID，避免同一条反复解码。
	thumbRequested map[string]bool
	shown          map[string]bool
}

// NewArtifactsModel 创建空产物模型。
func NewArtifactsModel() *ArtifactsModel {
	return &ArtifactsModel{
		Groups:         ui.NewSignalFunc[[]ArtifactGroup](nil, artifactsGroupsEqual),
		Project:        ui.NewSignal[*ArtifactProject](nil),
		Filter:         ui.NewSignal(""),
		projectID:      ui.NewSignal(""),
		Loading:        ui.NewSignal(false),
		Error:          ui.NewSignal(""),
		thumbRequested: map[string]bool{}, shown: map[string]bool{},
	}
}

// ProjectID 返回项目页当前的项目 ID（"" = 还没选项目）。
func (m *ArtifactsModel) ProjectID() string { return m.projectID.Peek() }

// SetGroups 换一份首页快照。
func (m *ArtifactsModel) SetGroups(gs []ArtifactGroup) { m.Groups.Set(cloneGroups(gs)) }

// SetProject 换一份项目页快照。
func (m *ArtifactsModel) SetProject(p *ArtifactProject) { m.Project.Set(p) }

// SetThumb 回填一份成果的缩略图（首页分组与项目页里的同一份成果一起更新）。
// 只换快照里的那一条，其余行保持原值，ui.List 按稳定键只重建这一行。
func (m *ArtifactsModel) SetThumb(id string, thumb *ui.Bitmap) {
	if gs := m.Groups.Peek(); len(gs) > 0 {
		next := cloneGroups(gs)
		changed := false
		for i := range next {
			for j := range next[i].Latest {
				if next[i].Latest[j].ID == id && next[i].Latest[j].Thumb != thumb {
					next[i].Latest[j].Thumb = thumb
					changed = true
				}
			}
		}
		if changed {
			m.Groups.Set(next)
		}
	}
	if p := m.Project.Peek(); p != nil {
		next := *p
		next.Items = append([]ArtifactItem(nil), p.Items...)
		changed := false
		for i := range next.Items {
			if next.Items[i].ID == id && next.Items[i].Thumb != thumb {
				next.Items[i].Thumb = thumb
				changed = true
			}
		}
		if changed {
			m.Project.Set(&next)
		}
	}
}

// thumbPending 报告这份成果的缩略图是否已经请求过（图片类成果按需回填，只发起一次）。
func (m *ArtifactsModel) thumbPending(id string) bool {
	if m.thumbRequested == nil {
		m.thumbRequested = map[string]bool{}
	}
	if m.thumbRequested[id] {
		return false
	}
	m.thumbRequested[id] = true
	return true
}

func cloneGroups(gs []ArtifactGroup) []ArtifactGroup {
	out := make([]ArtifactGroup, len(gs))
	for i, g := range gs {
		out[i] = g
		out[i].Latest = append([]ArtifactItem(nil), g.Latest...)
	}
	return out
}

func artifactsGroupsEqual(a, b []ArtifactGroup) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].ProjectID != b[i].ProjectID || a[i].ProjectName != b[i].ProjectName || a[i].Total != b[i].Total {
			return false
		}
		if len(a[i].Latest) != len(b[i].Latest) {
			return false
		}
		for j := range a[i].Latest {
			if a[i].Latest[j] != b[i].Latest[j] {
				return false
			}
		}
	}
	return true
}

// ArtifactsActions 是产物页的入口接线（Wave 2 由 app 装配；全部可缺省，
// 缺省的入口不渲染，不显示禁用态）。
type ArtifactsActions struct {
	// OnBack 返回对话（空态里的唯一默认操作）。
	OnBack func()
	// OnRetry 加载失败时重新拉取当前产物页（首页或项目页）。
	OnRetry func()
	// OnOpenProject 点击项目名/「查看全部」进入项目页。
	OnOpenProject func(id string)
	// OnLoadMore 项目页加载下一页。
	OnLoadMore func(projectID string)
	// OnOpenArtifact 打开一份成果的预览（版本选择、来源会话、导出在预览里）。
	OnOpenArtifact func(id string)
	// OnRemove 从项目产物移除（保留会话文件与历史版本）。
	OnRemove func(id string)
	// OnThumb 按需回填一份图片类成果的缩略图（GET /api/artifacts/:id/raw 解码为位图）；
	// 视图对每份成果只请求一次，回调拿到 nil 表示没有缩略图（缺省仍能打开）。
	OnThumb func(id string)
}

// ArtifactsPage 渲染产物首页：按项目分组，每组项目名 + 灰字总数 + 最近三份
// 紧凑横行；加载失败时展示错误与重试而不误报为空；没有可展示内容时只有一句说明与「返回对话」。
func ArtifactsPage(m *ArtifactsModel, a ArtifactsActions) func() {
	return func() {
		query := ui.NewSignal("")
		groups := ui.NewMemoFunc(func() []ArtifactGroup { return visibleArtifactGroups(m.Groups.Get(), query.Get()) }, artifactsGroupsEqual)
		ui.ScrollView().Style(s.Width(s.Fill), s.Height(s.Fill), s.MinWidth(0)).Children(func() {
			ui.Column().Style(
				s.Width(s.Fill), s.Gap(components.Space2XL), s.MinWidth(0), s.MaxWidth(1040), s.AlignSelf(s.Center), s.Padding(components.Space2XL, components.Space3XL),
			).Children(func() {
				ui.Row().Style(components.HRow, s.Width(s.Fill)).Children(func() {
					components.Title("产物").Style(s.FontWeight(s.Bold))
					ui.Spacer()
					ui.Show(func() bool { return len(m.Groups.Get()) > 0 }, func() {
						ui.TextInput(query).Label("筛选项目或最近成果").Placeholder("搜索项目或最近成果").Style(s.Width(240), s.Radius(components.RadiusControl), s.BorderWidth(0), s.Background(components.WashColor))
					})
				})
				ui.Show(func() bool { return m.Error.Get() != "" }, func() {
					ui.Row().Style(components.HRow, s.Gap(components.SpaceS)).Children(func() {
						ui.Text(func() string { return m.Error.Get() }).Style(components.MetaText)
						if a.OnRetry != nil {
							components.SubtleButton("重试", a.OnRetry)
						}
					})
				})
				ui.Show(func() bool { return m.Loading.Get() && len(m.Groups.Get()) == 0 }, func() {
					components.Muted("正在读取产物…")
				})
				ui.Show(func() bool {
					return len(groups.Get()) == 0 && !m.Loading.Get() && m.Error.Get() == "" && strings.TrimSpace(query.Get()) == ""
				}, func() {
					artifactsEmpty(a)
				})
				ui.Show(func() bool { return len(m.Groups.Get()) > 0 }, func() {
					ui.Show(func() bool { return len(groups.Get()) == 0 && strings.TrimSpace(query.Get()) != "" }, func() {
						components.Muted("没有匹配的成果")
						components.SubtleButton("清除筛选", func() { query.Set("") })
					})
					ui.For(groups, func(g ArtifactGroup) string { return g.ProjectID }, func(g ArtifactGroup) {
						artifactGroupBlock(g, a, m)
					})
				})
			})
		})
	}
}

// artifactsEmpty 是全局空态（02/01）：只显示一句说明与「返回对话」，
// 不放空项目卡、样例成果或虚构封面。
func artifactsEmpty(a ArtifactsActions) {
	ui.Column().Style(s.Gap(components.SpaceM), s.MinWidth(0), s.Padding(components.SpaceL, 0)).Children(func() {
		components.Muted("交付的文件会按项目出现在这里")
		if a.OnBack != nil {
			components.AccentButton("返回对话", a.OnBack)
		}
	})
}

// 只在已加载的项目与最近三份中筛选。总数仍是项目的有效总数。
func visibleArtifactGroups(all []ArtifactGroup, q string) []ArtifactGroup {
	q = strings.ToLower(strings.TrimSpace(q))
	var out []ArtifactGroup
	for _, g := range all {
		if g.ProjectID == "" || g.Total <= 0 {
			continue
		}
		nameMatch := strings.Contains(strings.ToLower(g.ProjectName), q)
		var latest []ArtifactItem
		for _, item := range g.Latest[:min(len(g.Latest), 3)] {
			if item.ID != "" && (nameMatch || strings.Contains(strings.ToLower(item.Title), q) || strings.Contains(item.TypeLabel(), q)) {
				latest = append(latest, item)
			}
		}
		if len(latest) > 0 {
			g.Latest = latest
			out = append(out, g)
		}
	}
	return out
}

func artifactGroupBlock(g ArtifactGroup, a ArtifactsActions, m *ArtifactsModel) {
	group := ui.Column().Style(s.Gap(components.SpaceM), s.MinWidth(0), s.Width(s.Fill))
	size := group.Size()
	group.Children(func() {
		ui.Row().Style(components.HRow, s.MinWidth(0)).Children(func() {
			ui.Text(g.ProjectName).Tooltip(g.ProjectName).Style(s.FontSize(components.FontSizeSubtitle), s.FontWeight(s.Bold), s.TextColor(components.TextColor), s.MinWidth(0), s.SingleLine(true))
			ui.Text(itoa(g.Total)+" 份成果").Style(components.MetaText, s.Shrink(0), s.MarginLeft(components.SpaceXS))
			ui.Spacer()
			if a.OnOpenProject != nil {
				components.SubtleButton("查看项目", func() { a.OnOpenProject(g.ProjectID) }).Label("查看全部").Tooltip("查看 " + g.ProjectName + " 的全部成果")
			}
		})
		var covers []ArtifactItem
		for _, item := range g.Latest {
			if item.Thumb != nil {
				covers = append(covers, item)
			}
		}
		gallery := func() bool { return len(covers) >= 2 && size.Get().Width >= float32(len(covers))*240 }
		ui.Show(gallery, func() {
			ui.Row().Style(s.Gap(components.SpaceL), s.Align(s.Stretch), s.MinWidth(0)).Children(func() {
				for _, item := range covers {
					artifactEntry(m, item, true, func() { artifactCover(item, a) })
				}
			})
		})
		ui.Show(gallery, func() {
			for _, item := range g.Latest {
				if item.Thumb == nil {
					artifactEntry(m, item, false, func() { artifactRow(item, a, false, m) })
				}
			}
		}, func() {
			for _, item := range g.Latest {
				artifactEntry(m, item, false, func() { artifactRow(item, a, false, m) })
			}
		})
	})
}

func artifactEntry(m *ArtifactsModel, item ArtifactItem, cover bool, content func()) {
	box := ui.Column().Style(s.MinWidth(0))
	if cover {
		box.Style(s.Grow(1), s.Basis(0))
	}
	key := item.ID + "/" + itoa(item.Version)
	if !m.shown[key] {
		m.shown[key] = true
		box.Style(components.MotionArtifact)
	}
	box.Children(content)
}

func artifactCover(item ArtifactItem, a ArtifactsActions) {
	ui.Button("").Label(item.Title).Tooltip(item.Title).OnClick(func() {
		if a.OnOpenArtifact != nil {
			a.OnOpenArtifact(item.ID)
		}
	}).Style(
		components.ArtifactCard, s.Width(s.Fill), s.MinWidth(0), s.Align(s.Stretch), s.Direction(s.Vertical), s.Padding(0), s.Gap(0), s.BorderWidth(1), s.BorderColor(components.StrokeColor), s.Overflow(s.Clip),
	).Children(func() {
		ui.Column().Style(s.Padding(components.SpaceM), s.Align(s.Center)).Children(func() { ui.Image(item.Thumb).Fit(ui.Contain).Style(s.Width(s.Fill), s.Height(148)) })
		ui.Column().Style(s.Background(components.LayerColor), s.Padding(components.SpaceM, components.SpaceL), s.Gap(components.SpaceXS)).Children(func() {
			ui.Text(item.Title).Style(s.FontSize(components.FontSizeReading), s.FontWeight(s.Bold), s.TextColor(components.TextColor), s.SingleLine(true))
			ui.Text(item.MetaLabel()).Style(components.MetaText, s.SingleLine(true))
		})
	})
}

// artifactRow 是一份成果的紧凑横行：文件图标（有真实缩略图时替换为位图）、
// 标题、行尾灰字（版本 · 类型 · 交付时间），点击打开预览。withRemove 为真
// （项目页）时行尾带「移除」行内操作。图片类成果在首次出现时请求一次缩略图
// （OnThumb），回填后只重建这一行。
func artifactRow(item ArtifactItem, a ArtifactsActions, withRemove bool, m *ArtifactsModel) {
	meta := item.MetaLabel()
	session := item.SessionLabel()
	// 缩略图只对图片类、还没有位图、且入口提供了回调的成果请求；每份成果只请求一次。
	if item.Type == "image" && item.Thumb == nil && a.OnThumb != nil && m != nil && m.thumbPending(item.ID) {
		id := item.ID
		ui.Effect(func() { a.OnThumb(id) })
	}
	ui.Button("").Label(item.Title).Tooltip(item.Title).OnClick(func() {
		if a.OnOpenArtifact != nil {
			a.OnOpenArtifact(item.ID)
		}
	}).Style(
		components.ListRow,
		s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(components.SpaceS+2),
		s.Padding(components.SpaceM, components.SpaceL), s.Radius(components.RadiusCard), s.BorderWidth(1), s.BorderColor(components.StrokeColor), s.Width(s.Fill), s.MinWidth(0),
		s.Justify(s.Start),
	).Children(func() {
		if item.Thumb != nil {
			// 真实缩略图（让成果本身成为封面）；nil 时只有文件图标，不画占位框。
			ui.Image(item.Thumb).Style(s.Width(32), s.Height(32), s.Shrink(0), s.Radius(components.RadiusSm))
		} else {
			components.Icon(components.FileIcon(item.Title), components.IconMd, components.Text2Color)
		}
		ui.Column().Style(s.Gap(2), s.Grow(1), s.MinWidth(0)).Children(func() {
			ui.Text(item.Title).Style(
				s.FontSize(components.FontSizeBody), s.TextColor(components.TextColor),
				s.MinWidth(0), s.SingleLine(true),
			)
			if session != "" {
				ui.Text(session).Style(components.MetaText, s.MinWidth(0), s.SingleLine(true))
			}
		})
		ui.Text(meta).Style(components.MetaText, s.NoWrap(true), s.Shrink(0))
		if withRemove && a.OnRemove != nil {
			confirm := ui.NewSignal(false)
			components.SubtleButton("移除", func() { confirm.Set(true) }).Tooltip("从项目产物移除 " + item.Title)
			ui.Dialog(confirm, func(panel ui.Element) {
				panel.Label("从项目产物移除").Style(dialogPanel)
				components.Subtitle("从项目产物移除？")
				components.BodyText(item.Title).Style(s.MaxLines(3)).Tooltip(item.Title)
				components.Caption("会话文件和历史版本会保留。")
				ui.Row().Style(components.HRow).Children(func() {
					ui.Spacer()
					components.SubtleButton("取消", func() { confirm.Set(false) }).AutoFocus()
					components.Button("确认移除", func() { confirm.Set(false); a.OnRemove(item.ID) })
				})
			})
		}
	})
}

// ArtifactsProjectPage 渲染项目页：全部有效成果 + 名称筛选。筛选无结果时
// 提供「清除筛选」；不显示空项目卡或样例成果。
func ArtifactsProjectPage(m *ArtifactsModel, a ArtifactsActions) func() {
	return func() {
		filtered := ui.NewMemoFunc(func() []ArtifactItem {
			q := strings.TrimSpace(strings.ToLower(m.Filter.Get()))
			p := m.Project.Get()
			if p == nil {
				return nil
			}
			if q == "" {
				return p.Items
			}
			var out []ArtifactItem
			for _, item := range p.Items {
				if strings.Contains(strings.ToLower(item.Title), q) {
					out = append(out, item)
				}
			}
			return out
		}, func(a, b []ArtifactItem) bool {
			if len(a) != len(b) {
				return false
			}
			for i := range a {
				if a[i] != b[i] {
					return false
				}
			}
			return true
		})
		project := ui.NewMemoFunc(func() *ArtifactProject { return m.Project.Get() }, func(a, b *ArtifactProject) bool {
			if a == nil || b == nil {
				return a == b
			}
			if a.ProjectID != b.ProjectID || a.ProjectName != b.ProjectName || a.Total != b.Total || a.HasMore != b.HasMore || len(a.Items) != len(b.Items) {
				return false
			}
			for i := range a.Items {
				if a.Items[i] != b.Items[i] {
					return false
				}
			}
			return true
		})
		hasFilter := ui.NewMemoFunc(func() bool { return strings.TrimSpace(m.Filter.Get()) != "" }, func(a, b bool) bool { return a == b })

		ui.ScrollView().Style(s.Width(s.Fill), s.Height(s.Fill), s.MinWidth(0)).Children(func() {
			ui.Column().Style(
				s.Width(s.Fill), s.Gap(components.Space2XL), s.MinWidth(0), s.MaxWidth(1040), s.AlignSelf(s.Center), s.Padding(components.Space2XL, components.Space3XL),
			).Children(func() {
				ui.Show(func() bool { return m.Error.Get() != "" }, func() {
					ui.Row().Style(components.HRow, s.Gap(components.SpaceS)).Children(func() {
						ui.Text(func() string { return m.Error.Get() }).Style(components.MetaText)
						if a.OnRetry != nil {
							components.SubtleButton("重试", a.OnRetry)
						}
					})
				})
				ui.Show(func() bool { return project.Get() == nil }, func() {
					// 通过 ui.Show 订阅 m.Loading，避免视图体直接调用 Get()（满足 mygo vet）。
					ui.Show(m.Loading.Get, func() {
						components.Muted("正在读取产物…")
					}, func() {
						ui.Show(func() bool { return m.Error.Get() == "" }, func() {
							components.Muted("还没有选择项目")
						})
					})
					if a.OnBack != nil {
						components.SubtleButton("返回产物", a.OnBack)
					}
				}, func() {
					// 项目头跟随快照换指针：读取包在 Dynamic 里保持信号跟踪。
					// 筛选或分页时不重新播放入场动画。
					ui.Dynamic(func() {
						p := project.Get()
						if p == nil {
							return
						}
						ui.Column().Style(s.Gap(components.SpaceM), s.MinWidth(0), s.Width(s.Fill)).Children(func() {
							ui.Row().Style(components.HRow, s.MinWidth(0)).Children(func() {
								if a.OnBack != nil {
									components.IconButton("返回产物", components.IconChevL, a.OnBack).Tooltip("返回产物")
								}
								ui.Text(p.ProjectName).Style(
									s.FontSize(components.FontSizeBody), s.FontWeight(s.Semibold),
									s.TextColor(components.TextColor), s.Grow(1), s.MinWidth(0), s.SingleLine(true),
								)
								components.MetaCount(func() int { return p.Total })
								ui.Text("份成果").Style(components.MetaText, s.NoWrap(true))
							})
							// 名称筛选：本地过滤已加载数据，零模型调用。
							ui.TextInput(m.Filter).Placeholder("按名称筛选").Label("名称筛选").Style(s.MaxWidth(280))
						})
					})
					ui.Show(func() bool { return len(filtered.Get()) == 0 }, func() {
						ui.Show(hasFilter.Get, func() {
							components.Muted("没有匹配的成果")
							components.SubtleButton("清除筛选", func() { m.Filter.Set("") })
						}, func() {
							components.Muted("该项目暂无正式产物")
						})
					}, func() {
						ui.Column().Style(s.Gap(components.SpaceS), s.MinWidth(0), s.Width(s.Fill)).Children(func() {
							ui.For(filtered, func(item ArtifactItem) string { return item.ID }, func(item ArtifactItem) {
								artifactRow(item, a, true, m)
							})
						})
						ui.Show(func() bool {
							p := project.Get()
							return p != nil && p.HasMore && a.OnLoadMore != nil
						}, func() {
							components.SubtleButton("加载更多", func() {
								if p := project.Peek(); p != nil && a.OnLoadMore != nil {
									a.OnLoadMore(p.ProjectID)
								}
							})
						})
					})
				})
			})
		})
	}
}

// ---------- 工作台接线（Wave 2）：导航入口与中栏页面 ----------

// artifactsActionsOf 把工作台的 Actions 桥接成产物页入口：打开项目页、打开成果预览、
// 加载更多、移除、重试与缩略图均直连 Controller；返回对话 / 返回产物切页面。
func artifactsActionsOf(m *Model, a Actions) ArtifactsActions {
	out := ArtifactsActions{
		OnBack: func() {
			if m.Page.Peek() == PageArtifactsProject {
				m.OpenArtifacts()
				if a.OnOpenArtifacts != nil {
					a.OnOpenArtifacts()
				}
				return
			}
			m.CloseArtifacts()
		},
		OnRetry: func() {
			if m.Page.Peek() == PageArtifactsProject {
				if pid := m.Artifacts.ProjectID(); pid != "" && a.OnOpenArtifactsProject != nil {
					a.OnOpenArtifactsProject(pid)
				}
				return
			}
			if a.OnOpenArtifacts != nil {
				a.OnOpenArtifacts()
			}
		},
		OnOpenProject: func(id string) {
			m.OpenArtifactsProject(id)
			if a.OnOpenArtifactsProject != nil {
				a.OnOpenArtifactsProject(id)
			}
		},
		OnLoadMore: a.OnLoadMoreArtifacts,
		OnOpenArtifact: func(id string) {
			if a.OnOpenArtifact != nil {
				a.OnOpenArtifact(id)
			}
		},
	}
	if a.OnRemoveArtifact != nil {
		out.OnRemove = a.OnRemoveArtifact
	}
	if a.LoadArtifactThumb != nil {
		out.OnThumb = func(id string) { requestArtifactThumb(m, a, id) }
	}
	return out
}

// requestArtifactThumb 异步读取一份图片类成果的原始字节并解码为位图回填模型。
// 读取与解码都在后台 goroutine，回填通过 Post 回到主线程；失败或没有位图时什么都不做
// （缺省文件图标仍能打开该成果）。
func requestArtifactThumb(m *Model, a Actions, id string) {
	go func() {
		thumb := a.LoadArtifactThumb(id)
		if thumb == nil {
			return
		}
		a.post(func() { m.Artifacts.SetThumb(id, thumb) })
	}()
}

// artifactsCenter 是中栏里的产物页：首页（PageArtifacts）或项目页（PageArtifactsProject）。
// 页面切换用 MotionFade 淡入淡出；页面内容沿用 Lane A 的两个渲染器。
func artifactsCenter(m *Model, a Actions) {
	page := m.Page
	aa := artifactsActionsOf(m, a)
	ui.ZStack().Style(s.Width(s.Fill), s.Height(s.Fill), s.MinWidth(0), s.Align(s.Stretch)).Children(func() {
		ui.Show(func() bool { return page.Get() == PageArtifacts }, func() {
			ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), components.MotionFade).Children(func() {
				ArtifactsPage(m.Artifacts, aa)()
			})
		})
		ui.Show(func() bool { return page.Get() == PageArtifactsProject }, func() {
			ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), components.MotionFade).Children(func() {
				ArtifactsProjectPage(m.Artifacts, aa)()
			})
		})
	})
}

// navArtifactsItem 是左栏顶部的「产物」入口：选中态跟随 Page（首页或项目页都算在产物页）。
func (n navCtx) navArtifactsItem() ui.Element {
	return n.navItem("产物", components.IconFolder, func() bool {
		return n.m.Page.Get() != PageConversation
	}, func() {
		n.rs.open.Set(false)
		n.m.OpenArtifacts()
		if n.a.OnOpenArtifacts != nil {
			n.a.OnOpenArtifacts()
		}
	}, nil)
}

// railArtifactsItem 是图标栏里的「产物」入口。
func (n navCtx) railArtifactsItem() ui.Element {
	return n.railItem(func() string { return "产物" }, func() bool {
		return n.m.Page.Get() != PageConversation
	}, func() {
		n.rs.open.Set(false)
		n.m.OpenArtifacts()
		if n.a.OnOpenArtifacts != nil {
			n.a.OnOpenArtifacts()
		}
	}, func() {
		components.Icon(components.IconFolder, components.IconMd, components.TextColor)
	}, nil)
}

// navArtifactsLabel 是左栏与图标栏「产物」入口的可访问名（测试用）。
const navArtifactsLabel = "产物"
