package components

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// InfoBarParts 是 InfoBar 的可选部分。
type InfoBarParts struct {
	// Message 在标题下（或 Inline 时在标题后）画说明文字。
	Message func()
	// Trailing 在标题同一行右侧画小件（计数、状态）。
	Trailing func()
	// Actions 画操作按钮。Inline 为假时另起一行、与标题左对齐；为真时放在同一行最右。
	Actions func()
	// Inline 让单行提示把操作放在同一行（断线、模型未配置这类短提示）。
	Inline bool
	// Label 是整条的可访问名（默认用不到；需要读屏整体播报时设置）。
	Label string
}

// InfoBar 是 Win11 InfoBar：状态浅底 + 状态描边 + 状态形状 + 半粗标题 + 说明 + 操作，圆角 8。
// 图标位用六态形状，所以审批 InfoBar 与左栏/车道上的「需要我」是同一个琥珀菱形；
// TonePending 用于中性信息，画「信息」图标。
//
// 动效：在 ui.Show / ui.For 里出现时淡入并上移 4 DIP、消失时淡出（MotionAppear）；
// tone 不变，所以颜色不需要过渡——要随状态换色用 DynamicInfoBar。
func InfoBar[V ui.StringValue](tone Tone, title V, parts InfoBarParts) ui.Element {
	return infoBar(func() Tone { return tone }, false, title, parts)
}

// DynamicInfoBar 是随状态换色的 InfoBar：底色与描边在 180 ms 内过渡，形状原地重绘。
func DynamicInfoBar[V ui.StringValue](tone func() Tone, title V, parts InfoBarParts) ui.Element {
	return infoBar(tone, true, title, parts)
}

func infoBar[V ui.StringValue](tone func() Tone, dynamic bool, title V, parts InfoBarParts) ui.Element {
	box := ui.Column().Style(
		s.BorderWidth(1), s.Radius(RadiusControl), s.Padding(SpaceM, SpaceL), s.Gap(SpaceS),
		s.Shrink(0), s.MinWidth(0), MotionAppear,
	)
	if dynamic {
		box.Style(
			s.Background(func() s.Color { return ToneSoft(tone()) }),
			s.BorderColor(func() s.Color { return ToneStroke(tone()) }),
		)
	} else {
		t := tone()
		box.Style(s.Background(ToneSoft(t)), s.BorderColor(ToneStroke(t)))
	}
	if parts.Label != "" {
		box.Label(parts.Label)
	}
	icon := func() {
		if !dynamic && tone() == TonePending {
			Icon(IconInfo, GlyphLg, Text2Color).Style(s.MarginTop(1))
			return
		}
		if dynamic {
			DynamicGlyph(tone, GlyphLg).Style(s.MarginTop(1))
		} else {
			Glyph(tone(), GlyphLg).Style(s.MarginTop(1))
		}
	}
	return box.Children(func() {
		ui.Row().Style(s.Direction(s.Horizontal), s.Align(s.Start), s.Gap(SpaceM), s.MinWidth(0)).Children(func() {
			icon()
			ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
				if parts.Inline {
					ui.Row().Style(HRow, s.Gap(SpaceS), s.Wrap(true), s.MinWidth(0)).Children(func() {
						ui.Text(title).Style(styleBodyStrong, s.Shrink(0))
						if parts.Message != nil {
							parts.Message()
						}
						if parts.Trailing != nil {
							parts.Trailing()
						}
					})
					return
				}
				ui.Row().Style(HRow, s.Gap(SpaceS+2), s.MinWidth(0)).Children(func() {
					ui.Text(title).Style(styleBodyStrong, s.Shrink(0))
					if parts.Trailing != nil {
						parts.Trailing()
					}
				})
				if parts.Message != nil {
					parts.Message()
				}
			})
			if parts.Inline && parts.Actions != nil {
				ui.Row().Style(HRow, s.Shrink(0)).Children(parts.Actions)
			}
		})
		if !parts.Inline && parts.Actions != nil {
			ui.Row().Style(HRow, s.Wrap(true), s.PaddingLeft(GlyphLg+SpaceM)).Children(parts.Actions)
		}
	})
}

// InfoMessage 是 InfoBar 里的一段说明文字（14/20，主色，可选取）。
func InfoMessage[V ui.StringValue](text V) ui.Element {
	return ui.Text(text).Selectable().Style(styleBody, s.MinWidth(0))
}
