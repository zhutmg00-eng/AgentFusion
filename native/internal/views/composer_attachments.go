// AF01（粘贴/拖入图片、缩略图预览与移除、纯文本模型选择弹窗）与
// AF02（`@` 材料检索菜单、行范围编辑、引用胶囊与变更重确认弹窗）。

package views

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/components"
)

func isImagePath(p string) bool {
	switch strings.ToLower(filepath.Ext(strings.TrimSpace(p))) {
	case ".png", ".jpg", ".jpeg":
		return true
	default:
		return false
	}
}

// handleComposerPaste intercepts clipboard images (PNG/DIB screenshots from
// Ctrl+V) and copied PNG/JPEG files before falling back to long-text markdown paste.
func handleComposerPaste(m *Model, a Actions, text string) bool {
	c := ui.Current()
	if c != nil {
		clip := c.Clipboard()
		data := clip.Data(transfer.PNG, transfer.Format("image/jpeg"), transfer.FileList)
		if pngBytes, err := data.Read(transfer.PNG); err == nil && len(pngBytes) > 0 {
			img, verr := ValidateDraftImage("clipboard.png", pngBytes)
			if verr != nil {
				m.setDraftError(verr.Error())
				return true
			}
			_ = m.AddDraftImage(img)
			return true
		}
		if jpgBytes, err := data.Read(transfer.Format("image/jpeg")); err == nil && len(jpgBytes) > 0 {
			img, verr := ValidateDraftImage("clipboard.jpg", jpgBytes)
			if verr != nil {
				m.setDraftError(verr.Error())
				return true
			}
			_ = m.AddDraftImage(img)
			return true
		}
		if files, err := data.Files(); err == nil && len(files) > 0 {
			var imgs []string
			for _, f := range files {
				if isImagePath(f) {
					imgs = append(imgs, f)
				}
			}
			if len(imgs) > 0 {
				if a.OnAddImageFiles != nil {
					a.OnAddImageFiles(imgs)
				}
				return true
			}
		}
	}
	return m.pasteMarkdown(text)
}

// composerDropSurface wraps composerSurface with native PNG/JPEG drag-and-drop.
func composerDropSurface(m *Model, a Actions, input **ui.TextAreaElement, content func()) {
	dragging := ui.NewSignal(false)
	wrap := ui.Column().Style(components.RingSurface, s.MinWidth(0), s.Shrink(0)).
		OnFileDragOver(func(over bool) { dragging.Set(over) }).
		OnFileDrop(func(files []string) {
			dragging.Set(false)
			if len(files) == 0 {
				return
			}
			var imgPaths []string
			var unsupported []string
			for _, p := range files {
				if isImagePath(p) {
					imgPaths = append(imgPaths, p)
				} else {
					unsupported = append(unsupported, filepath.Base(p))
				}
			}
			if len(imgPaths) > 0 && a.OnAddImageFiles != nil {
				a.OnAddImageFiles(imgPaths)
			} else if len(unsupported) > 0 {
				m.setDraftError("拖入仅支持 PNG 或 JPEG 图片（已忽略：" + strings.Join(unsupported, "、") + "）")
			}
		}).Children(func() {
		ui.Column().Style(
			components.InputSurface, s.MinWidth(0), s.Shrink(0),
			s.When(dragging.Get, s.BorderColor(components.AccentColor)),
		).Children(content)
	})
	wrap.Style(components.InputFocusRing(*input))
}

// draftMediaStrip renders staged draft images (with click-to-preview & remove)
// and `@` material reference chips (with directory disambiguation, line range & remove).
func draftMediaStrip(m *Model, a Actions, first bool) {
	hasMedia := ui.NewMemo(func() bool {
		return len(m.DraftImages.Get()) > 0 || len(m.DraftRefs.Get()) > 0
	})
	ui.Show(hasMedia, func() {
		ui.Column().Style(s.Padding(0, components.SpaceL), s.Gap(components.SpaceXS), s.MinWidth(0)).Children(func() {
			// Staged images strip (AF01)
			ui.Show(func() bool { return len(m.DraftImages.Get()) > 0 }, func() {
				ui.Row().Label("待发送图片").Style(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(components.SpaceS), s.Wrap(true), s.MinWidth(0)).Children(func() {
					ui.For(m.DraftImages, func(img DraftImage) string { return img.ID }, func(img DraftImage) {
						draftImageTile(m, img)
					})
				})
			})
			// Staged `@` references strip (AF02)
			ui.Show(func() bool { return len(m.DraftRefs.Get()) > 0 }, func() {
				ui.Row().Label("已引用材料").Style(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(components.SpaceS), s.Wrap(true), s.MinWidth(0)).Children(func() {
					ui.For(m.DraftRefs, func(ref DraftReference) string { return ref.ID }, func(ref DraftReference) {
						draftRefChip(m, a, ref, first)
					})
				})
			})
		})
	})
}

func draftImageTile(m *Model, img DraftImage) {
	ui.Row().Style(
		components.HRow, s.Gap(components.SpaceXSPlus),
		s.Padding(components.Space2XS, components.SpaceXS, components.Space2XS, components.Space2XS),
		s.Radius(components.RadiusControl), s.Background(components.LayerColor),
		s.BorderWidth(1), s.BorderColor(components.StrokeColor), components.MotionAppear,
	).Children(func() {
		ui.Button("").Label("预览图片 "+img.Name).Tooltip("点击放大预览 "+img.Name).OnClick(func() {
			fullBmp := img.Thumb
			if len(img.Data) > 0 {
				if decoded, err := ui.DecodeBitmapScaled(img.Data, lightboxDialogWidth); err == nil && decoded != nil {
					fullBmp = decoded
				}
			}
			m.ImageLightbox.Set(&ImageLightbox{
				Name:     img.Name,
				Subtitle: fmt.Sprintf("%d×%d · %s", img.Width, img.Height, attachmentSizeLabel(img.Bytes)),
				Bitmap:   fullBmp,
			})
		}).Style(
			s.Padding(0), s.BorderWidth(0), s.Background(components.WashColor),
			s.Radius(components.RadiusSm), s.Width(draftThumbSize), s.Height(draftThumbSize),
			s.Overflow(s.Clip), s.Shrink(0),
		).Children(func() {
			if img.Thumb != nil {
				ui.Image(img.Thumb).Fit(ui.Cover).Style(s.Width(s.Fill), s.Height(s.Fill))
			} else {
				components.Icon(components.IconEye, components.IconMd, components.Text2Color)
			}
		})
		ui.Column().Style(s.Gap(components.Space2XS), s.MinWidth(0), s.MaxWidth(chipTextMaxWidth)).Children(func() {
			ui.Text(img.Name).Style(components.BodyMediumText, s.SingleLine(true), s.MinWidth(0))
			ui.Text(fmt.Sprintf("%d×%d · %s", img.Width, img.Height, attachmentSizeLabel(img.Bytes))).Style(components.MetaText, s.SingleLine(true))
		})
		components.IconButton("移除图片 "+img.Name, components.IconDismiss, func() {
			m.RemoveDraftImage(img.ID)
		}).Tooltip("移除图片")
	})
}

func draftRefChip(m *Model, a Actions, ref DraftReference, first bool) {
	ctxUI := ui.Current()
	post := func(fn func()) {
		if a.PostToMain != nil {
			a.PostToMain(fn)
		} else if ctxUI != nil {
			ctxUI.Post(fn)
		} else {
			fn()
		}
	}
	editing := ui.NewSignal(false)
	rangeText := ui.NewSignal(formatLineRange(ref.StartLine, ref.EndLine))
	applyRange := func() {
		raw := strings.TrimSpace(rangeText.Peek())
		startL, endL, ok := parseRangeInput(raw)
		if !ok {
			m.setDraftError("行范围格式应为 20-45 或 20（留空表示整份材料）")
			return
		}
		editing.Set(false)
		updated := ref
		updated.StartLine = startL
		updated.EndLine = endL
		if a.ResolveReference == nil {
			updated.Label = refLabelWithRange(ref, startL, endL)
			updated.ID = refIDWithRange(ref, startL, endL)
			m.RemoveDraftRef(ref.ID)
			_ = m.AddDraftRef(updated)
			return
		}
		projID, sessID := activeScopeForRefs(m, first)
		oldID := ref.ID
		go func() {
			ctx := context.Background()
			resolved, err := a.ResolveReference(ctx, projID, sessID, updated)
			post(func() {
				if err != nil {
					m.setDraftError(err.Error())
					return
				}
				m.RemoveDraftRef(oldID)
				_ = m.AddDraftRef(resolved)
			})
		}()
	}

	ui.Row().Style(
		components.HRow, s.MinHeight(chipHeight), s.AlignSelf(s.Start),
		s.Padding(0, components.PadRowY, 0, components.PadRowX), s.Gap(components.SpaceXSPlus),
		s.Radius(components.RadiusControl), s.Background(components.LayerColor),
		s.BorderWidth(1), s.BorderColor(func() s.Color {
			if ref.Stale {
				return components.AmberStrokeColor
			}
			return components.StrokeColor
		}), components.MotionAppear,
	).Children(func() {
		icon := components.IconDoc
		if ref.Kind == "artifact" {
			icon = components.IconReview
		}
		components.Icon(icon, components.IconSm, components.Text2Color)
		ui.Text(refBadgeText(ref)).Tooltip(ref.DisplayPath).Style(components.BodyPlainText, s.SingleLine(true), s.MaxWidth(attachmentMaxWidth))
		if ref.Kind != "artifact" || ref.TotalLines > 0 {
			ui.Show(editing, func() {
				inp := ui.TextInput(rangeText).Placeholder("20-45").OnSubmit(applyRange).Label("行范围")
				inp.Style(s.Width(refRangeInputWidth), s.Height(compactControlSize), s.PaddingX(components.SpaceXS),
					s.Font(components.FontMono), s.FontSize(components.FontSizeCaption),
					s.Background(components.WashColor), s.TextColor(components.TextColor), s.BorderWidth(1), s.BorderColor(components.StrokeColor), s.Radius(components.RadiusSm))
				components.ButtonOf(components.ButtonSubtle, "确定", components.IconCheck, applyRange)
			}, func() {
				components.IconButton("设置行范围 "+ref.Path, components.IconEdit, func() {
					editing.Set(true)
				}).Tooltip("指定行范围（如 20-45）")
			})
		}
		components.IconButton("移除引用 "+ref.Label, components.IconDismiss, func() {
			m.RemoveDraftRef(ref.ID)
		}).Tooltip("移除引用")
	})
}

func refBadgeText(r DraftReference) string {
	base := r.DisplayPath
	if base == "" {
		base = r.Path
	}
	if r.Kind == "artifact" && r.Version > 0 && !strings.Contains(base, "v"+itoa(r.Version)) {
		base += " · v" + itoa(r.Version)
	}
	if r.StartLine > 0 {
		end := r.EndLine
		if end < r.StartLine {
			end = r.StartLine
		}
		lines := end - r.StartLine + 1
		return fmt.Sprintf("@%s#%d-%d（%d 行）", base, r.StartLine, end, lines)
	}
	return "@" + base
}

func formatLineRange(start, end int) string {
	if start <= 0 {
		return ""
	}
	if end <= start {
		return itoa(start)
	}
	return itoa(start) + "-" + itoa(end)
}

func parseRangeInput(raw string) (int, int, bool) {
	s := strings.TrimSpace(strings.TrimPrefix(raw, "#"))
	if s == "" {
		return 0, 0, true
	}
	if parts := strings.Split(s, "-"); len(parts) == 2 {
		a, err1 := strconv.Atoi(strings.TrimSpace(parts[0]))
		b, err2 := strconv.Atoi(strings.TrimSpace(parts[1]))
		if err1 != nil || err2 != nil || a < 1 || b < a {
			return 0, 0, false
		}
		return a, b, true
	}
	a, err := strconv.Atoi(s)
	if err != nil || a < 1 {
		return 0, 0, false
	}
	return a, a, true
}

func refLabelWithRange(ref DraftReference, start, end int) string {
	base := ref.Path
	if ref.Kind == "artifact" && ref.Version > 0 {
		base = fmt.Sprintf("%s v%d", ref.Name, ref.Version)
	}
	if start > 0 {
		return fmt.Sprintf("%s#%d-%d", base, start, end)
	}
	return base
}

func refIDWithRange(ref DraftReference, start, end int) string {
	base := ref.Kind + ":" + ref.Path
	if ref.Kind == "artifact" {
		base = fmt.Sprintf("artifact:%s@v%d", ref.ArtifactID, ref.Version)
	} else if ref.Kind == "session_file" {
		base = "session:" + ref.FileID
	}
	if start > 0 {
		return fmt.Sprintf("%s#%d-%d", base, start, end)
	}
	return base
}

func activeScopeForRefs(m *Model, first bool) (projectID, sessionID string) {
	if first {
		return NewTaskProjectChoice(m), ""
	}
	if d := m.Detail.Peek(); d != nil {
		return d.ProjectID, d.ID
	}
	return m.ProjectID.Peek(), m.Selected.Peek()
}

/* --------------------------------------------------- `@` Mention Trigger */

type atMentionToken struct {
	Start     int // byte offset of '@'
	Query     string
	StartLine int
	EndLine   int
}

// parseActiveAtMention detects a trailing `@query` or `@query#20-45` token at
// the end of the draft (only when '@' starts the draft or follows whitespace).
func parseActiveAtMention(raw string) (atMentionToken, bool) {
	idx := strings.LastIndexByte(raw, '@')
	if idx < 0 {
		return atMentionToken{}, false
	}
	if idx > 0 {
		prev, _ := utf8.DecodeLastRuneInString(raw[:idx])
		if !unicode.IsSpace(prev) {
			return atMentionToken{}, false
		}
	}
	tail := raw[idx+1:]
	if strings.ContainsAny(tail, " \t\r\n") {
		return atMentionToken{}, false
	}
	query := tail
	var startL, endL int
	if hash := strings.IndexByte(tail, '#'); hash >= 0 {
		query = tail[:hash]
		if a, b, ok := parseRangeInput(tail[hash+1:]); ok {
			startL, endL = a, b
		}
	}
	return atMentionToken{Start: idx, Query: query, StartLine: startL, EndLine: endL}, true
}

func candidatesEqual(a, b []ReferenceCandidate) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// composerCommandAndMentionMenu coordinates `/` mode commands and `@` file /
// artifact reference completion inside a single OnTextKey handler so IME
// composition, keyboard navigation, and Esc cancellation never collide.
func composerCommandAndMentionMenu(m *Model, a Actions, ta *ui.TextAreaElement, first bool, submit func(), running func() bool) {
	ctxUI := ui.Current()
	post := func(fn func()) {
		if a.PostToMain != nil {
			a.PostToMain(fn)
		} else if ctxUI != nil {
			ctxUI.Post(fn)
		} else {
			fn()
		}
	}
	cmdIndex := ui.NewSignal(0)
	cmdDismissed := ui.NewSignal(false)
	refIndex := ui.NewSignal(0)
	refDismissed := ui.NewSignal(false)
	refCandidates := ui.NewSignalFunc[[]ReferenceCandidate](nil, candidatesEqual)
	refSeq := ui.NewSignal(0)

	ui.Watch(func() string { return m.Draft.Get() }, func(raw, _ string) {
		cmdIndex.Set(0)
		cmdDismissed.Set(false)
		refIndex.Set(0)
		refDismissed.Set(false)

		tok, ok := parseActiveAtMention(raw)
		if !ok || a.SearchReferences == nil || (running != nil && running()) {
			refCandidates.Set(nil)
			return
		}
		seq := refSeq.Peek() + 1
		refSeq.Set(seq)
		projID, sessID := activeScopeForRefs(m, first)
		go func() {
			items, err := a.SearchReferences(context.Background(), projID, sessID, tok.Query)
			post(func() {
				if refSeq.Peek() != seq {
					return
				}
				if err != nil {
					refCandidates.Set(nil)
					return
				}
				refCandidates.Set(items)
			})
		}()
	})

	cmdChoices := ui.NewMemoFunc(func() []commandChoice {
		if cmdDismissed.Get() || (running != nil && running()) {
			return nil
		}
		return commandChoices(m.Draft.Get())
	}, slices.Equal[[]commandChoice])

	visibleRefs := ui.NewMemoFunc(func() []ReferenceCandidate {
		if refDismissed.Get() || (running != nil && running()) {
			return nil
		}
		if _, ok := parseActiveAtMention(m.Draft.Get()); !ok {
			return nil
		}
		return refCandidates.Get()
	}, candidatesEqual)

	chooseCmd := func(option commandChoice) {
		if ta.Composing() || !slices.Contains(cmdChoices.Peek(), option) {
			return
		}
		raw := m.Draft.Peek()
		start := strings.LastIndexByte(raw, '/')
		if start < 0 {
			return
		}
		ta.ReplaceText(utf8.RuneCountInString(raw[:start]), utf8.RuneCountInString(raw), option.name+" ")
		ta.Focus()
	}

	chooseRef := func(cand ReferenceCandidate) {
		if ta.Composing() {
			return
		}
		raw := m.Draft.Peek()
		tok, ok := parseActiveAtMention(raw)
		if !ok {
			return
		}
		// Strip the `@query` trigger text cleanly; the attached material appears as a chip.
		ta.ReplaceText(utf8.RuneCountInString(raw[:tok.Start]), utf8.RuneCountInString(raw), "")
		refDismissed.Set(true)
		refCandidates.Set(nil)
		ta.Focus()

		draftRef := DraftReference{
			ID:          cand.ID,
			Kind:        cand.Kind,
			Label:       cand.DisplayPath,
			Path:        cand.Path,
			DisplayPath: cand.DisplayPath,
			Name:        cand.Name,
			Dir:         cand.Dir,
			FileID:      cand.FileID,
			ArtifactID:  cand.ArtifactID,
			Version:     cand.Version,
			StartLine:   tok.StartLine,
			EndLine:     tok.EndLine,
			ContentHash: cand.ContentHash,
		}
		if a.ResolveReference == nil {
			_ = m.AddDraftRef(draftRef)
			return
		}
		projID, sessID := activeScopeForRefs(m, first)
		go func() {
			resolved, err := a.ResolveReference(context.Background(), projID, sessID, draftRef)
			post(func() {
				if err != nil {
					m.setDraftError(err.Error())
					return
				}
				_ = m.AddDraftRef(resolved)
			})
		}()
	}

	ta.OnTextKey(func(k ui.TextKey) bool {
		if ta.Composing() {
			return false
		}
		if list := visibleRefs.Peek(); len(list) > 0 && k.Mods == 0 {
			i := refIndex.Peek() % len(list)
			switch k.Key {
			case ui.KeyEscape:
				refDismissed.Set(true)
				refCandidates.Set(nil)
			case ui.KeyDown:
				refIndex.Set((i + 1) % len(list))
			case ui.KeyUp:
				refIndex.Set((i + len(list) - 1) % len(list))
			case ui.KeyEnter, ui.KeyTab:
				chooseRef(list[i])
			default:
				return false
			}
			return true
		}
		if list := cmdChoices.Peek(); len(list) > 0 && k.Mods == 0 {
			i := cmdIndex.Peek() % len(list)
			switch k.Key {
			case ui.KeyEscape:
				cmdDismissed.Set(true)
			case ui.KeyDown:
				cmdIndex.Set((i + 1) % len(list))
			case ui.KeyUp:
				cmdIndex.Set((i + len(list) - 1) % len(list))
			case ui.KeyEnter, ui.KeyTab:
				chooseCmd(list[i])
			default:
				return false
			}
			return true
		}
		if k.Key != ui.KeyEnter || k.Mods&(ui.Shift|ui.Ctrl) != 0 {
			return false
		}
		submit()
		return true
	})

	// Slash command menu
	ui.Show(func() bool { return len(cmdChoices.Get()) > 0 }, func() {
		ui.Column().Label("斜杠命令").Style(s.PaddingX(components.SpaceM), s.Gap(components.SpaceXS)).Children(func() {
			ui.For(cmdChoices, func(o commandChoice) string { return o.name }, func(o commandChoice) {
				selected := func() bool {
					items := cmdChoices.Get()
					return len(items) > 0 && items[cmdIndex.Get()%len(items)] == o
				}
				ui.Button("").Label(o.name).Selected(selected).OnClick(func() { chooseCmd(o) }).
					Style(composerMenu, components.HRow, s.Width(s.Fill), s.When(selected, s.Background(components.SubtleColor))).Children(func() {
					components.Icon(o.icon, components.IconMd, components.Text2Color)
					ui.Text(o.name).Style(components.BodyMediumText)
					ui.Text(o.hint).Style(components.BodySecondaryText, s.SingleLine(true), s.Shrink(1), s.MinWidth(0))
					ui.Spacer()
					ui.Show(selected, func() { ui.Text("Enter").Style(components.MetaText) })
				})
			})
		})
	})

	// `@` Material reference menu (AF02)
	ui.Show(func() bool { return len(visibleRefs.Get()) > 0 }, func() {
		ui.ScrollView().Label("引用材料菜单").Style(s.MaxHeight(refMenuMaxHeight), s.PaddingX(components.SpaceM)).Children(func() {
			ui.Column().Style(s.Gap(components.Space2XS)).Children(func() {
				ui.For(visibleRefs, func(c ReferenceCandidate) string { return c.ID }, func(c ReferenceCandidate) {
					selected := func() bool {
						items := visibleRefs.Get()
						return len(items) > 0 && items[refIndex.Get()%len(items)] == c
					}
					kindLabel := "项目"
					icon := components.IconDoc
					sub := c.Dir
					if c.Kind == "artifact" {
						kindLabel = "产物 v" + itoa(c.Version)
						icon = components.IconReview
						sub = c.Path
					} else if c.Kind == "session_file" {
						kindLabel = "会话"
						sub = c.Path
					} else if sub == "" {
						sub = c.Path
					}
					ui.Button("").Label(c.DisplayPath).Selected(selected).OnClick(func() { chooseRef(c) }).
						Style(composerMenu, components.HRow, s.Width(s.Fill), s.When(selected, s.Background(components.SubtleColor))).Children(func() {
						components.Icon(icon, components.IconSm, components.Text2Color)
						ui.Text(c.Name).Style(components.BodyMediumText, s.SingleLine(true))
						ui.Text(sub).Style(components.BodySecondaryText, s.SingleLine(true), s.Shrink(1), s.MinWidth(0))
						ui.Spacer()
						ui.Text(kindLabel).Style(components.MetaText, s.NoWrap(true))
					})
				})
			})
		})
	})
}

/* ------------------------------------------- AF01 / AF02 Modal Dialogs */

func afDialogs(m *Model, a Actions) {
	imageLightboxDialog(m)
	visionChoiceDialog(m, a)
	staleRefDialog(m, a)
	diffPreviewDialog(m, a)
}

func imageLightboxDialog(m *Model) {
	open := ui.NewSignal(false)
	ui.Watch(func() *ImageLightbox { return m.ImageLightbox.Get() }, func(v, _ *ImageLightbox) {
		open.Set(v != nil)
	})
	ui.Watch(func() bool { return open.Get() }, func(v, _ bool) {
		if !v && m.ImageLightbox.Peek() != nil {
			m.ImageLightbox.Set(nil)
		}
	})
	ui.DialogBase(open, func(backdrop, panel ui.Element) {
		backdrop.Style(s.Background(components.SmokeColor), ui.Animate(components.TrFade)).OnClick(func() { open.Set(false) })
		panel.Style(
			s.Width(lightboxDialogWidth), s.MaxWidth(lightboxDialogWidth), s.Height(lightboxDialogHeight),
			s.Background(components.CardColor), s.Radius(components.RadiusCard),
			s.BorderWidth(1), s.BorderColor(components.StrokeColor), components.ShadowDialog,
			s.Padding(components.SpaceL), s.Gap(components.SpaceM), ui.Animate(trDialog),
		).Children(func() {
			ui.Dynamic(func() {
				lb := m.ImageLightbox.Get()
				if lb == nil {
					return
				}
				ui.Row().Style(components.HRow).Children(func() {
					ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
						ui.Text(lb.Name).Style(components.BodyStrongText, s.SingleLine(true))
						if lb.Subtitle != "" {
							ui.Text(lb.Subtitle).Style(components.MetaText)
						}
					})
					components.IconButton("关闭图片预览", components.IconDismiss, func() { open.Set(false) })
				})
				ui.Box().Style(s.Grow(1), s.MinHeight(0), s.Width(s.Fill), s.Background(components.WashColor),
					s.Radius(components.RadiusCard), s.Align(s.Center), s.Justify(s.Center), s.Overflow(s.Clip)).Children(func() {
					if lb.Bitmap != nil {
						ui.Image(lb.Bitmap).Fit(ui.Contain).Style(s.Width(s.Fill), s.Height(s.Fill))
					} else {
						components.Muted("正在加载图片…")
					}
				})
			})
		})
	})
}

func visionChoiceDialog(m *Model, a Actions) {
	open := ui.NewSignal(false)
	ui.Watch(func() *VisionChoiceState { return m.VisionChoice.Get() }, func(v, _ *VisionChoiceState) {
		open.Set(v != nil)
	})
	ui.Watch(func() bool { return open.Get() }, func(v, _ bool) {
		if !v && m.VisionChoice.Peek() != nil {
			m.VisionChoice.Set(nil)
		}
	})
	ui.DialogBase(open, func(backdrop, panel ui.Element) {
		backdrop.Style(s.Background(components.SmokeColor), ui.Animate(components.TrFade)).OnClick(func() { open.Set(false) })
		panel.Style(
			s.Width(dialogWidth), s.Background(components.CardColor), s.Radius(components.RadiusCard),
			s.BorderWidth(1), s.BorderColor(components.StrokeColor), components.ShadowDialog,
			s.Padding(components.SpaceXL), s.Gap(components.SpaceM), ui.Animate(trDialog),
		).Children(func() {
			ui.Dynamic(func() {
				vc := m.VisionChoice.Get()
				if vc == nil {
					return
				}
				ui.Text("当前模型不支持图片输入").Style(components.SubtitleText)
				ui.Text("当前模型（" + vc.TargetModel + "）为纯文本模型，无法直接读取图片。请选择如何继续，取消将保留完整草稿与图片。").Style(components.BodySecondaryText)

				if len(vc.VisionModels) > 0 {
					ui.Column().Style(s.Gap(components.SpaceXS)).Children(func() {
						ui.Text("切换到支持视觉的模型并发送").Style(components.CaptionText)
						for _, vm := range vc.VisionModels {
							opt := vm
							label := opt.Name
							if label == "" {
								label = opt.ID
							}
							components.ButtonOf(components.ButtonAccent, "改用 "+label+" 发送", components.IconSparkle, func() {
								m.VisionChoice.Set(nil)
								if vc.IsNewTask {
									req := vc.NewTaskReq
									req.Model = opt.ID
									if a.OnCreateTask != nil {
										a.OnCreateTask(req)
									}
								} else {
									req := vc.SubmitReq
									req.Model = opt.ID
									if a.OnSubmitFull != nil {
										a.OnSubmitFull(req)
									}
								}
							}).Style(s.Width(s.Fill))
						}
					})
				}

				ui.Row().Style(components.HRow, s.Gap(components.SpaceS), s.Justify(s.End)).Children(func() {
					components.ButtonOf(components.ButtonStandard, "仍附带图片发送", components.IconSparkle, func() {
						m.VisionChoice.Set(nil)
						if vc.IsNewTask {
							req := vc.NewTaskReq
							req.ImagePolicy = "force_images"
							if a.OnCreateTask != nil {
								a.OnCreateTask(req)
							}
						} else {
							req := vc.SubmitReq
							req.ImagePolicy = "force_images"
							if a.OnSubmitFull != nil {
								a.OnSubmitFull(req)
							}
						}
					})
					if vc.HasText {
						components.ButtonOf(components.ButtonStandard, "仅发文字（不含图片）", components.IconSend, func() {
							m.VisionChoice.Set(nil)
							if vc.IsNewTask {
								req := vc.NewTaskReq
								req.Images = nil
								req.ImagePolicy = "strip_images"
								if a.OnCreateTask != nil {
									a.OnCreateTask(req)
								}
							} else {
								req := vc.SubmitReq
								req.Images = nil
								req.ImagePolicy = "strip_images"
								if a.OnSubmitFull != nil {
									a.OnSubmitFull(req)
								}
							}
						})
					}
					components.ButtonOf(components.ButtonSubtle, "取消（保留草稿）", components.IconDismiss, func() {
						m.VisionChoice.Set(nil)
					})
				})
			})
		})
	})
}

func staleRefDialog(m *Model, a Actions) {
	open := ui.NewSignal(false)
	ui.Watch(func() *StaleRefNotice { return m.StaleRefChoice.Get() }, func(v, _ *StaleRefNotice) {
		open.Set(v != nil)
	})
	ui.Watch(func() bool { return open.Get() }, func(v, _ bool) {
		if !v && m.StaleRefChoice.Peek() != nil {
			m.StaleRefChoice.Set(nil)
		}
	})
	ui.DialogBase(open, func(backdrop, panel ui.Element) {
		backdrop.Style(s.Background(components.SmokeColor), ui.Animate(components.TrFade)).OnClick(func() { open.Set(false) })
		panel.Style(
			s.Width(dialogWidth), s.Background(components.CardColor), s.Radius(components.RadiusCard),
			s.BorderWidth(1), s.BorderColor(components.StrokeColor), components.ShadowDialog,
			s.Padding(components.SpaceXL), s.Gap(components.SpaceM), ui.Animate(trDialog),
		).Children(func() {
			ui.Dynamic(func() {
				sr := m.StaleRefChoice.Get()
				if sr == nil {
					return
				}
				ui.Text("引用的文件已发生变化").Style(components.SubtitleText)
				ui.Text(sr.Message).Style(components.BodySecondaryText)
				canReconfirm := true
				ui.Column().Style(s.Gap(components.SpaceXS), components.WashSurface, s.Padding(components.SpaceM)).Children(func() {
					for _, item := range sr.Items {
						if item.Reason == "deleted" || item.Reason == "range_out_of_bounds" {
							canReconfirm = false
						}
						ui.Text(item.Message).Style(components.BodyPlainText)
					}
				})
				ui.Row().Style(components.HRow, s.Gap(components.SpaceS), s.Justify(s.End)).Children(func() {
					components.ButtonOf(components.ButtonSubtle, "取消（保留草稿）", components.IconDismiss, func() {
						m.StaleRefChoice.Set(nil)
					})
					if canReconfirm {
						components.ButtonOf(components.ButtonAccent, "按最新内容重新确认并发送", components.IconCheck, func() {
							m.StaleRefChoice.Set(nil)
							if sr.IsNewTask {
								req := sr.NewTaskReq
								req.ConfirmStale = true
								if a.OnCreateTask != nil {
									a.OnCreateTask(req)
								}
							} else {
								req := sr.SubmitReq
								req.ConfirmStale = true
								if a.OnSubmitFull != nil {
									a.OnSubmitFull(req)
								}
							}
						})
					}
				})
			})
		})
	})
}
