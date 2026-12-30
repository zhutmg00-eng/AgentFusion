// artifacts.go 是产物首页（docs/product-update/02-artifacts.md §01；ui-polish-2 重做）。
//
// 一进页面就能看到过往成果：页面标题 + 计数，下面一行搜索框与「项目 / 类型」分段切换，
// 然后是「最近」一排卡片与按项目（或按类型）分组的图库网格。卡片是预览区（真实缩略图、
// 文档 / 网页的文字首屏，或文件类型图标）+ 名称 + 灰色元信息，点开进入现有预览。
// 版式遵循 docs/UI_RESTRAINT.md：大留白、无描边无阴影、悬停只铺浅灰底、层级靠字号与灰阶。
// 数据模型与纯函数在 artifacts_model.go，卡片在 artifacts_card.go，项目页与工作台接线在
// artifacts_project.go。
package views

import (
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/components"
)

// ArtifactsActions 是产物页的入口接线（由 app 装配；全部可缺省，缺省的入口不渲染，
// 不显示禁用态）。
type ArtifactsActions struct {
	// OnBack 返回对话（空态里的默认操作）。
	OnBack func()
	// OnRetry 加载失败时重新拉取当前产物页（首页或项目页）。
	OnRetry func()
	// OnOpenProject 点击「查看全部」进入项目页。
	OnOpenProject func(id string)
	// OnLoadMore 项目页加载下一页。
	OnLoadMore func(projectID string)
	// OnOpenArtifact 打开一份成果的预览（版本选择、来源会话、导出在预览里）。
	OnOpenArtifact func(id string)
	// OnRemove 从项目产物移除（保留会话文件与历史版本）。
	OnRemove func(id string)
	// OnThumb 按需回填一份图片类成果的缩略图；视图对每份成果只请求一次，拿不到位图时
	// 卡片保持文件类型图标（仍能打开）。
	OnThumb func(id string)
	// OnExcerpt 按需回填一份文档 / 网页 / 代码 / 表格类成果开头的文字（卡片的首屏预览）；
	// 每份成果只请求一次，拿不到时保持文件类型图标。
	OnExcerpt func(id string)
	// OnNeedAll 在首页需要全量成果时调用（切到「类型」分组或搜索词非空）：入口懒加载逐项目全量。
	OnNeedAll func()
}

// artifactsPageFrame 是产物页正文的统一外框：居中、最大宽度、页面内边距与分区间距。
var artifactsPageFrame = s.Of(
	s.Width(s.Fill), s.Gap(components.Space3XL), s.MinWidth(0), s.MaxWidth(components.PageMaxWidth), s.AlignSelf(s.Center),
	s.Padding(components.Space3XL, components.Space4XL, components.Space4XL, components.Space4XL),
)

// ArtifactsPage 渲染产物首页。状态依次是：加载中（静止占位卡）、加载失败（说明 + 重试，
// 不误报为空）、全局为空（一句说明 + 返回对话）、搜索无结果（说明 + 清除搜索）、正常网格。
func ArtifactsPage(m *ArtifactsModel, a ArtifactsActions) func() {
	return func() {
		pool := ui.NewMemoFunc(func() []ArtifactItem { return artifactPool(m.Groups.Get(), m.All.Get()) }, artifactItemsEqual)
		matched := ui.NewMemoFunc(func() []ArtifactItem { return filterArtifacts(pool.Get(), m.Query.Get()) }, artifactItemsEqual)
		searching := ui.NewMemoFunc(func() bool { return strings.TrimSpace(m.Query.Get()) != "" }, func(a, b bool) bool { return a == b })
		recent := ui.NewMemoFunc(func() []ArtifactItem {
			if searching.Get() || len(pool.Get()) < artifactsRecentMin {
				return nil
			}
			return recentArtifacts(pool.Get(), artifactsRecentMax)
		}, artifactItemsEqual)
		sections := ui.NewMemoFunc(func() []artifactSection {
			return artifactSections(matched.Get(), m.Groups.Get(), m.GroupBy.Get(), searching.Get())
		}, artifactSectionsEqual)
		hasAny := func() bool { return len(pool.Get()) > 0 }
		// 全量成果懒加载：只有切到「类型」分组或开始搜索时才请入口逐项目补读（「项目」分组只要
		// 首页的最近几份）。Watch 在挂载时也跑一次，回到首页时若仍在类型分组 / 搜索中会再请一次，
		// 入口按首页代次去重。
		ui.Watch(func() bool {
			return m.GroupBy.Get() == ArtifactsByType || strings.TrimSpace(m.Query.Get()) != ""
		}, func(need, _ bool) {
			if need && a.OnNeedAll != nil {
				a.OnNeedAll()
			}
		})

		ui.ScrollView().Label("产物").Style(s.Width(s.Fill), s.Height(s.Fill), s.MinWidth(0)).Children(func() {
			ui.Column().Style(artifactsPageFrame).Children(func() {
				ui.Column().Style(s.Gap(components.SpaceL), s.Width(s.Fill), s.MinWidth(0)).Children(func() {
					// 页面标题 + 计数。
					ui.Row().Style(s.Direction(s.Horizontal), s.Align(s.Baseline), s.Gap(components.SpaceM), s.MinWidth(0)).Children(func() {
						components.Title("产物")
						ui.Show(hasAny, func() {
							ui.Text(func() string { return artifactsSummary(m.Groups.Get(), pool.Get()) }).Style(components.MetaText, s.FontSize(components.FontSizeSmall))
						})
					})
					// 搜索 + 分组方式。没有任何成果时都不显示（空态只有一句说明）。
					ui.Show(hasAny, func() {
						ui.Row().Style(components.HRow, s.Gap(components.SpaceM), s.Width(s.Fill), s.MinWidth(0)).Children(func() {
							components.SearchField(m.Query, "搜索产物", "按名称、项目或类型搜索")
							ui.Spacer()
							components.Segmented(m.GroupBy, "分组方式", "项目", "类型")
						})
					})
				})

				ui.Show(func() bool { return m.Error.Get() != "" }, func() {
					components.EmptyState(components.IconWarn, "没能读取产物", "", func() {
						ui.Text(func() string { return m.Error.Get() }).Style(components.MetaText)
						if a.OnRetry != nil {
							components.Button("重试", a.OnRetry)
						}
					})
				}, func() {
					ui.Show(func() bool { return m.Loading.Get() && !hasAny() }, func() {
						components.LoadingTiles("正在读取产物…", 4)
					}, func() {
						ui.Show(hasAny, func() { artifactsHomeBody(m, a, matched, recent, sections, searching) }, func() { artifactsEmpty(a) })
					})
				})
			})
		})
	}
}

// artifactsHomeBody 是有成果时的正文：搜索无结果、「最近」一排、分组网格。
func artifactsHomeBody(m *ArtifactsModel, a ArtifactsActions, matched *ui.Memo[[]ArtifactItem], recent *ui.Memo[[]ArtifactItem], sections *ui.Memo[[]artifactSection], searching *ui.Memo[bool]) {
	ui.Show(func() bool { return searching.Get() && len(matched.Get()) == 0 }, func() {
		components.EmptyState(components.IconSearch, "没有找到相关的产物", "换个关键词，或按项目名、类型（图片、文档、网页…）搜索。", func() {
			components.Button("清除搜索", func() { m.Query.Set("") })
		})
	})
	ui.Show(func() bool { return searching.Get() && len(matched.Get()) > 0 }, func() {
		ui.Text(func() string { return "找到 " + itoa(len(matched.Get())) + " 份" }).Style(components.MetaText)
	})
	ui.Show(func() bool { return len(recent.Get()) > 0 }, func() {
		ui.Column().Style(s.Gap(components.SpaceXS), s.Width(s.Fill), s.MinWidth(0)).Children(func() {
			components.GroupHeader("最近", "", nil)
			ui.Dynamic(func() {
				artifactGrid(m, recent.Get(), a, artifactCardOpts{omitVersion: true})
			})
		})
	})
	ui.For(sections, func(sec artifactSection) string { return sec.Key }, func(sec artifactSection) {
		byProject := sec.ProjectID != ""
		ui.Column().Style(s.Gap(components.SpaceXS), s.Width(s.Fill), s.MinWidth(0)).Children(func() {
			meta := itoa(sec.Count) + " 份"
			components.GroupHeader(sec.Title, meta, func() {
				if byProject && a.OnOpenProject != nil {
					label := "查看全部"
					ui.Button("").Label(label).Tooltip("查看 " + sec.Title + " 的全部成果").OnClick(func() { a.OnOpenProject(sec.ProjectID) }).
						Style(artifactsLinkButton).Children(func() {
						ui.Text(label).Style(s.FontSize(components.FontSizeSmall))
						components.Icon(components.IconChevR, components.IconSm, components.Text3Color)
					})
				} else if sec.More > 0 {
					ui.Text("另有 " + itoa(sec.More) + " 份未显示").Style(components.MetaText)
				}
			})
			artifactGrid(m, sec.Items, a, artifactCardOpts{omitProject: byProject, omitKind: !byProject})
		})
	})
}

// artifactsLinkButton 是分组标题行右侧的「查看全部 ›」：灰字文字按钮，悬停浅灰底。
var artifactsLinkButton = s.Of(
	s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(components.Space2XS), s.Height(compactControlSize), s.PaddingX(components.SpaceS),
	s.Radius(components.RadiusControl), s.Background(s.Transparent), s.BorderWidth(0), s.TextColor(components.Text2Color), s.Shrink(0),
	ui.Animate(components.TrInteractive), s.Hover(s.Background(components.SubtleColor), s.TextColor(components.TextColor)),
)

// artifactsSummary 是标题旁的灰字：共 N 份 · M 个项目（N 用各项目的有效总数）。
func artifactsSummary(groups []ArtifactGroup, pool []ArtifactItem) string {
	total, projects := 0, 0
	for _, g := range groups {
		if g.ProjectID != "" && g.Total > 0 {
			total += g.Total
			projects++
		}
	}
	if total < len(pool) {
		total = len(pool)
	}
	return "共 " + itoa(total) + " 份 · " + itoa(projects) + " 个项目"
}

// artifactsEmpty 是全局空态（02/01）：一句说明与「返回对话」，不放空项目卡、样例成果或虚构封面。
func artifactsEmpty(a ArtifactsActions) {
	components.EmptyState(components.IconFolder, "还没有产物", "交付的文件会按项目出现在这里", func() {
		if a.OnBack != nil {
			components.Button("返回对话", a.OnBack)
		}
	})
}
