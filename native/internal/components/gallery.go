package components

// 图库与页面骨架小件（ui-polish-2）：搜索框、分组标题、图库卡片面、空 / 加载 / 错误态。
// 产物页最先使用，设置与审阅的列表页也可以直接复用。规律见 docs/UI_RESTRAINT.md §7。

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	// GalleryCardMinW 是图库网格一列的最小宽度：内容区 1040 时排 4 列、760 时排 3 列。
	GalleryCardMinW = 196
	// GalleryGapX / GalleryGapY 是图库网格的列距与行距（卡片自身的 8 DIP 内边距算在里面）。
	GalleryGapX = SpaceL
	GalleryGapY = SpaceXL
	// GalleryTileRatio 是预览区宽高比（4:3，与 Finder 图库视图的缩略图一致）。
	GalleryTileRatio = 4.0 / 3.0
	// GalleryCardPad 是卡片内边距：悬停时浅灰底比预览区大一圈。
	GalleryCardPad = SpaceS
	// RadiusTile 是预览区的圆角（比卡片小一档，套在卡片里同心）。
	RadiusTile = RadiusCard - 2
	// SearchFieldWidth 是页面搜索框的默认宽度。
	SearchFieldWidth = 280
	// PageMaxWidth 是列表 / 图库页正文的最大宽度。
	PageMaxWidth = 1120
	// EmptyIconBox 是空状态图标外圈的直径。
	EmptyIconBox = 56
	// EmptyIconBoxCompact 是紧凑空状态（侧栏、设置列表、检查器、预览弹窗）的图标外圈直径。
	EmptyIconBoxCompact = 36
	// EmptyTextMaxWidth 是空状态标题与说明的最大行宽（超出换行，保持居中块紧凑）。
	EmptyTextMaxWidth = 420
	// SettingsCardMinHeight 是设置卡片行的最小高度（Windows 设置应用的 64 DIP）。
	SettingsCardMinHeight = 64
	// badgePadY 是小标签的上下内边距。
	badgePadY = 1
)

var (
	// GalleryCard 是图库卡片的面：静止透明、无描边无阴影；悬停只铺一层极浅灰底，按下再深一档
	// 并在位移动画开着时缩到 0.98（减少动效与降级第 3 档后只换色）。
	GalleryCard = s.Of(
		s.Direction(s.Vertical), s.Align(s.Stretch), s.Justify(s.Start), s.Gap(SpaceSPlus),
		s.Padding(GalleryCardPad), s.Radius(RadiusCard), s.Background(s.Transparent), s.BorderWidth(0),
		s.MinWidth(0), s.Cursor(s.CursorPointer),
		ui.Animate(TrInteractive),
		s.Hover(s.Background(SubtleColor)),
		s.Pressed(s.Background(SubtlePressedColor)), s.When(LightEffects.MotionPoseOn, s.Pressed(s.Scale(PressScaleRow))),
	)
	// GalleryTile 是卡片的预览区：浅底、圆角 10、裁切溢出，宽高比 4:3。
	GalleryTile = s.Of(
		s.Width(s.Fill), s.AspectRatio(GalleryTileRatio), s.Radius(RadiusTile), s.Background(WashColor),
		s.Overflow(s.Clip), s.Align(s.Center), s.Justify(s.Center), s.MinWidth(0),
	)
	// GalleryPaper 是文字预览的「纸」：内容层色，四周都与预览区留出 SpaceM（四个圆角完整可见），
	// 纸里的文字列由 GalleryPaperText 裁切并在底部渐隐，读起来像文档首屏而不是被截断的白条。
	GalleryPaper = s.Of(
		s.Background(LayerColor), s.Radius(RadiusSm), s.Padding(SpaceSPlus, SpaceM),
		s.MinWidth(0), s.MinHeight(0), s.Width(s.Fill), s.Grow(1), s.Basis(0), s.Overflow(s.Clip),
	)
	// GalleryName / GalleryMeta 是卡片名与名下的一行灰字。
	GalleryName = s.Of(s.FontSize(FontSizeBody), s.LineHeight(LineHeightBody), s.TextColor(TextColor), s.FontWeight(s.Medium), s.SingleLine(true), s.MinWidth(0))
	GalleryMeta = s.Of(MetaText, s.SingleLine(true), s.MinWidth(0))

	// GroupTitle 是页面里分组的标题字：15 / 半粗（比卡片名高一档，比页面标题低两档）。
	GroupTitle = s.Of(s.FontSize(FontSizeReading), s.LineHeight(LineHeightBody+2), s.FontWeight(s.Semibold), s.TextColor(TextColor), s.SingleLine(true), s.MinWidth(0))

	// searchFieldBox 是搜索框外壳：浅底、圆角 8、高 32；聚焦换成内容层底 + 浅色焦点细边。
	searchFieldBox = s.Of(
		s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(SpaceXSPlus), s.Height(ControlHeight), s.PaddingX(SpaceSPlus),
		s.Radius(RadiusControl), s.Background(WashColor), s.BorderWidth(1), s.BorderColor(s.Transparent), s.MinWidth(0),
		ui.Animate(TrFocusHalo),
		s.FocusWithin(s.Background(LayerColor), s.BorderColor(InputEdgeColor)),
	)
	searchFieldInput = s.Of(
		s.Grow(1), s.MinWidth(0), s.Padding(0), s.MinHeight(0), s.Height(ControlHeight-2),
		s.Background(s.Transparent), s.BorderWidth(0), s.FontSize(FontSizeBody), s.TextColor(TextColor),
		s.Hover(s.BorderWidth(0)), s.Focused(s.BorderWidth(0)),
	)
)

// SearchField 是页面级搜索框：放大镜 + 无边框输入 + 有内容时的「清除」。实时过滤由调用方
// 读 query 完成；Esc 清空（焦点留在框里）。label 是可访问名，placeholder 是占位字。
func SearchField(query *ui.Signal[string], label, placeholder string) ui.Element {
	return ui.Row().Style(searchFieldBox, s.Width(SearchFieldWidth)).Children(func() {
		Icon(IconSearch, IconSm+2, Text3Color)
		ui.TextInput(query).Label(label).Placeholder(placeholder).Style(searchFieldInput).
			OnKey(func(ev ui.KeyEvent) bool {
				if ev.Key == ui.KeyEscape && query.Peek() != "" {
					query.Set("")
					return true
				}
				return false
			})
		ui.Show(func() bool { return query.Get() != "" }, func() {
			ui.Button("").Label("清除搜索").Tooltip("清除搜索").OnClick(func() { query.Set("") }).Style(
				s.Width(IconMd+4), s.Height(IconMd+4), s.Padding(0), s.Radius(RadiusPill), s.Shrink(0),
				s.Background(s.Transparent), s.BorderWidth(0), s.Align(s.Center), s.Justify(s.Center),
				ui.Animate(TrInteractive), s.Hover(s.Background(SubtleColor)), MotionAppear,
			).Children(func() { Icon(IconDismiss, IconSm, Text3Color) })
		})
	})
}

// GroupHeader 是分组标题行：标题（15 半粗）+ 灰字计数 + 右侧可选操作。
func GroupHeader(title string, meta string, trailing func()) ui.Element {
	return ui.Row().Style(HRow, s.Gap(SpaceS), s.MinWidth(0), s.Width(s.Fill), s.MinHeight(ControlHeight-4)).Children(func() {
		ui.Text(title).Tooltip(title).Style(GroupTitle, s.Shrink(1))
		if meta != "" {
			ui.Text(meta).Style(MetaText, s.NoWrap(true), s.Shrink(0))
		}
		ui.Spacer()
		if trailing != nil {
			trailing()
		}
	})
}

// GalleryGrid 是图库网格：按可用宽度自动排列等宽列（每列至少 GalleryCardMinW）。网格向两侧
// 各伸出一圈卡片内边距，让预览区的左缘与分组标题对齐（悬停浅灰底仍完整显示）。
func GalleryGrid(children func()) ui.Element {
	return ui.Column().Style(
		s.Width(s.Fill), s.MinWidth(0), s.MarginX(-GalleryCardPad),
		s.Columns(s.RepeatAutoFill(s.Fr(1).Min(GalleryCardMinW))),
		s.GapX(GalleryGapX), s.GapY(GalleryGapY),
	).Children(children)
}

// EmptyState 是克制的空 / 错误状态：浅底圆里一枚单色线框图标、一行半粗标题、一行灰色说明，
// 下面可放一到两个操作。整块居中，不放插画、不放样例数据。
func EmptyState(icon IconName, title, desc string, actions func()) ui.Element {
	return ui.Column().Style(s.Align(s.Center), s.Gap(SpaceM), s.Padding(Space4XL, SpaceL), s.Width(s.Fill), s.MinWidth(0)).Children(func() {
		ui.Column().Style(s.Width(EmptyIconBox), s.Height(EmptyIconBox), s.Radius(RadiusPill), s.Background(WashColor), s.Align(s.Center), s.Justify(s.Center), s.Shrink(0)).Children(func() {
			Icon(icon, IconLg+4, Text3Color)
		})
		ui.Column().Style(s.Align(s.Center), s.Gap(SpaceXS), s.MinWidth(0), s.MaxWidth(EmptyTextMaxWidth)).Children(func() {
			ui.Text(title).Style(styleBodyStrong, s.TextAlign(s.Center))
			if desc != "" {
				ui.Text(desc).Style(MetaText, s.TextAlign(s.Center), s.FontSize(FontSizeSmall), s.LineHeight(LineHeightBody))
			}
		})
		if actions != nil {
			ui.Row().Style(HRow, s.Gap(SpaceS), s.MarginTop(SpaceXS)).Children(actions)
		}
	})
}

// EmptyStateCompact 是窄处用的空 / 加载 / 错误态：与 EmptyState 同一套语言（浅底圆里一枚单色线框
// 图标 + 半粗标题 + 灰字说明 + 至多两个标准按钮，居中），整体收小一档——图标圈 36、正文 13 / 12、
// 上下留白 20。用在侧栏、审阅页、设置分区里的列表、检查器与预览弹窗；title 不带句号。
func EmptyStateCompact(icon IconName, title, desc string, actions func()) ui.Element {
	return ui.Column().Style(s.Align(s.Center), s.Gap(SpaceS), s.Padding(SpaceXL, SpaceM), s.Width(s.Fill), s.MinWidth(0)).Children(func() {
		ui.Column().Style(s.Width(EmptyIconBoxCompact), s.Height(EmptyIconBoxCompact), s.Radius(RadiusPill), s.Background(SubtleColor), s.Align(s.Center), s.Justify(s.Center), s.Shrink(0)).Children(func() {
			Icon(icon, IconMd, Text3Color)
		})
		ui.Column().Style(s.Align(s.Center), s.Gap(Space2XS), s.MinWidth(0), s.MaxWidth(EmptyTextMaxWidth)).Children(func() {
			ui.Text(title).Style(s.FontSize(FontSizeSmall), s.LineHeight(LineHeightBody), s.FontWeight(s.Semibold), s.TextColor(TextColor), s.TextAlign(s.Center))
			if desc != "" {
				ui.Text(desc).Style(MetaText, s.TextAlign(s.Center))
			}
		})
		if actions != nil {
			ui.Row().Style(HRow, s.Gap(SpaceS), s.MarginTop(Space2XS)).Children(actions)
		}
	})
}

// LoadingTiles 是图库的加载态：n 张静止的浅底占位卡（不闪烁、不循环动画，窗口隐藏时零帧），
// 上方一行灰字说明正在读取。
func LoadingTiles(label string, n int) ui.Element {
	return ui.Column().Style(s.Gap(SpaceL), s.Width(s.Fill), s.MinWidth(0)).Children(func() {
		ui.Text(label).Style(MetaText)
		GalleryGrid(func() {
			for i := 0; i < n; i++ {
				ui.Column().Style(s.Padding(GalleryCardPad), s.Gap(SpaceSPlus), s.MinWidth(0)).Children(func() {
					ui.Box().Style(GalleryTile)
					ui.Box().Style(s.Height(10), s.Width(s.Percent(70)), s.Radius(RadiusXs), s.Background(WashColor))
					ui.Box().Style(s.Height(8), s.Width(s.Percent(45)), s.Radius(RadiusXs), s.Background(WashColor))
				})
			}
		})
	}).Label(label)
}

// galleryPaperFade 是纸片文字列的遮罩：上 72% 完全可见，向下线性淡出到透明（遮罩只读 alpha）。
// 渐变是包级单例（MyGo 按值比较样式）。
var galleryPaperFade = ui.LinearGradient{Angle: 180, Stops: []ui.GradientStop{
	{Color: MaskOpaqueColor, At: 0}, {Color: MaskOpaqueColor, At: 0.72}, {Color: s.Transparent, At: 1},
}}

// GalleryPaperText 是纸片里的文字列：占满纸片剩余高度，溢出裁掉、底部渐隐。长行由调用方用
// SingleLine 在右侧省略（代码 / 表格），不出现硬截断的半个字。
func GalleryPaperText(children func()) ui.Element {
	el := ui.Column().Style(
		s.Gap(SpaceXS), s.MinWidth(0), s.MinHeight(0), s.Width(s.Fill), s.Grow(1), s.Basis(0), s.Overflow(s.Clip),
	)
	el.Mask(ui.Mask{Image: galleryPaperFade})
	el.Children(children)
	return el
}
