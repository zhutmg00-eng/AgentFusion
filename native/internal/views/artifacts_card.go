// artifacts_card.go 是产物页的网格卡片：预览区（真实缩略图 / 文字首屏 / 文件类型图标）
// + 名称 + 一行灰色元信息。首页与项目页共用；卡片本身不带描边、不投影，悬停只铺浅灰底。
package views

import (
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/components"
)

// artifactCardOpts 决定卡片的元信息省略哪一段，以及是否带「移除」。
type artifactCardOpts struct {
	omitProject bool // 已在「项目」分组标题里
	omitKind    bool // 已在「类型」分组标题里
	omitVersion bool // 「最近」一排：省掉版本
	withRemove  bool // 项目页：右上角「移除」
}

// artifactGrid 把一组成果排成图库网格。
func artifactGrid(m *ArtifactsModel, items []ArtifactItem, a ArtifactsActions, o artifactCardOpts) {
	components.GalleryGrid(func() {
		for _, item := range items {
			artifactCard(m, item, a, o)
		}
	})
}

// artifactCard 是一张成果卡。首次出现淡入上移（同一份成果只播一次）；图片类请求一次缩略图、
// 文档 / 网页 / 代码 / 表格类请求一次开头文字，回填前先显示文件类型图标，回填后只重建这张卡。
func artifactCard(m *ArtifactsModel, item ArtifactItem, a ArtifactsActions, o artifactCardOpts) {
	requestArtifactPreview(m, item, a)
	meta := item.cardMeta(o.omitProject, o.omitKind, o.omitVersion)
	open := func() {
		if a.OnOpenArtifact != nil {
			a.OnOpenArtifact(item.ID)
		}
	}
	box := ui.ZStack().Style(s.MinWidth(0), s.Width(s.Fill), s.Align(s.Stretch))
	key := item.ID + "/" + itoa(item.Version)
	if m != nil && !m.shown[key] {
		m.shown[key] = true
		box.Style(components.MotionArtifact)
	}
	box.Children(func() {
		tip := item.Title
		if session := item.SessionLabel(); session != "" {
			tip += "\n来自 " + session
		}
		ui.Button("").Label(item.Title).Tooltip(tip).OnClick(open).Style(components.GalleryCard, s.Width(s.Fill)).Children(func() {
			ui.Column().Style(components.GalleryTile).Children(func() { artifactTile(item) })
			ui.Column().Style(s.Gap(components.Space2XS), s.MinWidth(0), s.Width(s.Fill), s.PaddingX(components.Space2XS)).Children(func() {
				ui.Text(item.Title).Style(components.GalleryName)
				if meta != "" {
					ui.Text(meta).Style(components.GalleryMeta)
				}
			})
		})
		if o.withRemove && a.OnRemove != nil {
			artifactRemoveButton(item, a)
		}
	})
}

// artifactTile 画预览区：真实缩略图铺满（裁边）；有文字首屏时画一张「纸」；否则是居中的
// 文件类型图标 + 扩展名。三种都不画假封面。
func artifactTile(item ArtifactItem) {
	if item.Thumb != nil {
		ui.Image(item.Thumb).Fit(ui.Cover).Style(s.Width(s.Fill), s.Height(s.Fill))
		return
	}
	if p := artifactExcerpt(item); p.Head != "" || p.Body != "" {
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Padding(components.SpaceM), s.MinWidth(0), s.MinHeight(0)).Children(func() {
			ui.Column().Style(components.GalleryPaper).Children(func() {
				components.GalleryPaperText(func() { artifactPaperText(p) })
			})
		})
		return
	}
	ui.Column().Style(s.Align(s.Center), s.Gap(components.SpaceS)).Children(func() {
		components.Icon(components.FileIcon(item.Title), components.IconLg+12, components.Text3Color)
		if ext := strings.ToUpper(item.ext()); ext != "" {
			ui.Text(ext).Style(components.MetaText, s.Font(components.FontLatin), s.FontWeight(s.Medium))
		}
	})
}

// artifactPaperText 是纸片里的文字：一行半粗标题 + 正文。代码与表格按原行排（代码等宽），
// 每行在右侧省略；文档正文自动换行，最多 paperMaxLines 行。超出纸片的部分由 GalleryPaperText 渐隐。
func artifactPaperText(p artifactPreviewText) {
	if p.Head != "" {
		ui.Text(p.Head).Style(s.FontSize(components.FontSizeCaption), s.LineHeight(components.LineHeightCaption), s.FontWeight(s.Semibold), s.TextColor(components.TextColor), s.SingleLine(true), s.MinWidth(0))
	}
	if p.Body == "" {
		return
	}
	line := s.Of(s.FontSize(components.FontSizeMonoSmall), s.LineHeight(components.LineHeightPaper), s.TextColor(components.Text2Color), s.MinWidth(0), s.Shrink(0))
	if !p.Mono && !strings.Contains(p.Body, "\n") {
		ui.Text(p.Body).Style(line, s.MaxLines(paperMaxLines))
		return
	}
	ui.Column().Style(s.MinWidth(0), s.Width(s.Fill)).Children(func() {
		for i, l := range strings.Split(p.Body, "\n") {
			if i == paperMaxLines {
				break
			}
			if l == "" {
				l = " "
			}
			row := ui.Text(l).Style(line, s.SingleLine(true), s.Width(s.Fill))
			if p.Mono {
				row.Style(s.Font(components.FontMono))
			}
		}
	})
}

// artifactRemoveButton 是项目页卡片右上角的「移除」：浅色圆形图标按钮，二次确认后回调。
func artifactRemoveButton(item ArtifactItem, a ArtifactsActions) {
	confirm := ui.NewSignal(false)
	ui.Button("").Label("移除").Tooltip("从项目产物移除 "+item.Title).OnClick(func() { confirm.Set(true) }).Style(
		s.Position(s.Absolute), s.Top(components.GalleryCardPad+components.SpaceS), s.Right(components.GalleryCardPad+components.SpaceS),
		s.Width(compactControlSize), s.Height(compactControlSize), s.Padding(0), s.Radius(components.RadiusPill),
		s.Align(s.Center), s.Justify(s.Center), s.BorderWidth(0),
		s.Background(components.LayerColor), components.ShadowFlyout,
		ui.Animate(components.TrInteractive), s.Hover(s.Background(components.CardHoverColor)),
	).Children(func() {
		components.Icon(components.IconTrash, iconCompact, components.Text2Color)
	})
	ui.Dialog(confirm, func(panel ui.Element) {
		panel.Label("从项目产物移除").Style(dialogPanel)
		components.Subtitle("从项目产物移除？")
		components.BodyText(item.Title).Style(s.MaxLines(3)).Tooltip(item.Title)
		components.Caption("会话文件和历史版本会保留。")
		ui.Row().Style(components.HRow).Children(func() {
			ui.Spacer()
			components.SubtleButton("取消", func() { confirm.Set(false) }).AutoFocus()
			components.DangerButton("确认移除", func() { confirm.Set(false); a.OnRemove(item.ID) })
		})
	})
}

// requestArtifactPreview 在卡片第一次出现时按类型请求一次预览数据（缩略图或开头文字）。
// 回调由入口异步完成并回到主线程回填；入口没提供时卡片保持文件类型图标。
func requestArtifactPreview(m *ArtifactsModel, item ArtifactItem, a ArtifactsActions) {
	if m == nil {
		return
	}
	id := item.ID
	if item.wantsThumb() && item.Thumb == nil && a.OnThumb != nil && m.thumbPending(id) {
		ui.Effect(func() { a.OnThumb(id) })
	}
	if item.wantsExcerpt() && item.Excerpt == "" && a.OnExcerpt != nil && m.excerptPending(id) {
		ui.Effect(func() { a.OnExcerpt(id) })
	}
}
