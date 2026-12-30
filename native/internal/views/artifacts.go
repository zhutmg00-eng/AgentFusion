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

// ArtifactProject 是项目页数据：某个项目的全部有效成果。
type ArtifactProject struct {
	ProjectID   string
	ProjectName string
	Total       int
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
	Loading  *ui.Signal[bool]
	Error    *ui.Signal[string]
	// ThumbLoaders 记录已经发起过缩略图回填的成果 ID，避免同一条反复解码。
	thumbRequested map[string]bool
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
		thumbRequested: map[string]bool{},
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
	// OnOpenProject 点击项目名/「查看全部」进入项目页。
	OnOpenProject func(id string)
	// OnOpenArtifact 打开一份成果的预览（版本选择、来源会话、导出在预览里）。
	OnOpenArtifact func(id string)
	// OnRemove 从项目产物移除（保留会话文件与历史版本）。
	OnRemove func(id string)
	// OnThumb 按需回填一份图片类成果的缩略图（GET /api/artifacts/:id/raw 解码为位图）；
	// 视图对每份成果只请求一次，回调拿到 nil 表示没有缩略图（缺省仍能打开）。
	OnThumb func(id string)
}

// ArtifactsPage 渲染产物首页：按项目分组，每组项目名 + 灰字总数 + 最近三份
// 紧凑横行；没有可展示内容时只有一句说明与「返回对话」。
func ArtifactsPage(m *ArtifactsModel, a ArtifactsActions) func() {
	return func() {
		ui.ScrollView().Style(s.Width(s.Fill), s.Height(s.Fill), s.MinWidth(0)).Children(func() {
			ui.Column().Style(
				s.Gap(components.SpaceM), s.MinWidth(0), s.MaxWidth(720),
				s.Align(s.Start), s.Padding(components.SpaceL, 0),
			).Children(func() {
				ui.Show(func() bool { return m.Error.Get() != "" }, func() {
					ui.Text(func() string { return m.Error.Get() }).Style(components.MetaText)
				})
				ui.Show(func() bool { return m.Loading.Get() && len(m.Groups.Get()) == 0 }, func() {
					components.Muted("正在读取产物…")
				})
				ui.Show(func() bool { return len(m.Groups.Get()) == 0 && !m.Loading.Get() }, func() {
					artifactsEmpty(a)
				}, func() {
					groups := ui.NewMemoFunc(func() []ArtifactGroup { return m.Groups.Get() }, artifactsGroupsEqual)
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

// artifactGroupBlock 是一个项目分组：标题行（项目名半粗 + 灰字总数 + 查看全部）
// 与最近三份成果的紧凑横行。层级靠字重与灰阶，没有卡片描边与彩色竖条。
// 分组整体挂 MotionArtifact（淡入 + 上移 4 DIP）：挂在分组这一层的外面，
// 不与卡内 TrInteractive 的行抢过渡。
func artifactGroupBlock(g ArtifactGroup, a ArtifactsActions, m *ArtifactsModel) {
	ui.Column().Style(
		s.Gap(components.SpaceXS+2), s.MinWidth(0), s.Width(s.Fill),
		components.MotionArtifact,
	).Children(func() {
		ui.Row().Style(components.HRow, s.MinWidth(0)).Children(func() {
			ui.Text(g.ProjectName).Style(
				s.FontSize(components.FontSizeBody), s.FontWeight(s.Semibold),
				s.TextColor(components.TextColor), s.Grow(1), s.MinWidth(0), s.SingleLine(true),
			)
			components.MetaCount(func() int { return g.Total })
			ui.Text("份成果").Style(components.MetaText, s.NoWrap(true))
			if a.OnOpenProject != nil {
				components.SubtleButton("查看全部", func() { a.OnOpenProject(g.ProjectID) })
			}
		})
		ui.Column().Style(s.Gap(2), s.MinWidth(0), s.MarginX(-components.SpaceS)).Children(func() {
			for _, item := range g.Latest {
				artifactRow(item, a, false, m)
			}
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
	ui.Button("").Label(item.Title).OnClick(func() {
		if a.OnOpenArtifact != nil {
			a.OnOpenArtifact(item.ID)
		}
	}).Style(
		components.ListRow,
		s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(components.SpaceS+2),
		s.Padding(components.SpaceS, components.SpaceS+2), s.Width(s.Fill), s.MinWidth(0),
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
			components.SubtleButton("移除", func() { a.OnRemove(item.ID) })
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
			if a.ProjectID != b.ProjectID || a.ProjectName != b.ProjectName || a.Total != b.Total || len(a.Items) != len(b.Items) {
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
				s.Gap(components.SpaceM), s.MinWidth(0), s.MaxWidth(720),
				s.Align(s.Start), s.Padding(components.SpaceL, 0),
			).Children(func() {
				ui.Show(func() bool { return m.Error.Get() != "" }, func() {
					ui.Text(func() string { return m.Error.Get() }).Style(components.MetaText)
				})
				ui.Show(func() bool { return project.Get() == nil }, func() {
					if m.Loading.Get() {
						components.Muted("正在读取产物…")
					} else {
						components.Muted("还没有选择项目")
					}
					if a.OnBack != nil {
						components.SubtleButton("返回产物", a.OnBack)
					}
				}, func() {
					// 项目头跟随快照换指针：读取包在 Dynamic 里保持信号跟踪。
					// 项目页整体挂 MotionArtifact（外层），不与行内 TrInteractive 抢过渡。
					ui.Dynamic(func() {
						p := project.Get()
						ui.Column().Style(components.MotionArtifact, s.Gap(components.SpaceM), s.MinWidth(0)).Children(func() {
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
						components.Muted("没有匹配的成果")
						ui.Show(hasFilter.Get, func() {
							components.SubtleButton("清除筛选", func() { m.Filter.Set("") })
						})
					}, func() {
						ui.Column().Style(s.Gap(2), s.MinWidth(0), s.MarginX(-components.SpaceS)).Children(func() {
							ui.For(filtered, func(item ArtifactItem) string { return item.ID }, func(item ArtifactItem) {
								artifactRow(item, a, true, m)
							})
						})
					})
				})
			})
		})
	}
}

// ---------- 工作台接线（Wave 2）：导航入口与中栏页面 ----------

// artifactsActionsOf 把工作台的 Actions 桥接成产物页入口：打开成果走 OnOpenArtifact
// （入口打开预览），移除走 OnRemoveArtifact，缩略图走 LoadArtifactThumb；
// 返回对话 / 返回产物直接切页面，不需要入口参与。
func artifactsActionsOf(m *Model, a Actions) ArtifactsActions {
	out := ArtifactsActions{
		OnBack: func() {
			if m.Page.Peek() == PageArtifactsProject {
				m.Page.Set(PageArtifacts)
				return
			}
			m.CloseArtifacts()
		},
		OnOpenProject: func(id string) { m.OpenArtifactsProject(id) },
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
