package views

import (
	"context"
	"fmt"
	"image"
	"path/filepath"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/components"
	"agentfusion/native/internal/office"
)

// DocumentFile is an authenticated source identifier. Name is for display
// and format selection only. It is never a local path to read.
type DocumentFile struct {
	Session, ID, Name, Hash string
	Version                 int
	Size                    int64
}

func (f DocumentFile) Extension() string {
	return strings.ToLower(strings.TrimPrefix(filepath.Ext(f.Name), "."))
}

type PageSource interface {
	PageCount() int
	Render(context.Context, int, int) (*image.RGBA, error)
}
type DocumentContent struct {
	PDF    PageSource
	Office *office.Document
	Images map[string]*ui.Bitmap
}

func documentPane(a Actions, f DocumentFile, inline bool) {
	box := ui.Column().Style(s.Width(s.Fill), s.MinHeight(0), s.MinWidth(0), s.Gap(components.SpaceS))
	if inline {
		box.Style(s.Height(420))
	} else {
		box.Style(s.Grow(1))
	}
	box.Children(func() {
		// NewAsync stops its request context on success. This separate lifetime
		// owns the worker until the dialog, file or version is actually removed.
		lifetime, cancel := context.WithCancel(context.Background())
		ui.OnCleanup(cancel)
		status := ui.NewSignal("")
		busy := ui.NewSignal(false)
		export := func(open bool) {
			if busy.Peek() || a.ExportDocument == nil {
				return
			}
			busy.Set(true)
			status.Set("正在读取原文件…")
			go func() {
				msg, err := a.ExportDocument(f, open)
				if err != nil {
					msg = err.Error()
				}
				a.post(func() {
					if lifetime.Err() == nil {
						busy.Set(false)
						status.Set(msg)
					}
				})
			}()
		}
		ui.Row().Style(components.HRow, s.Wrap(true)).Children(func() {
			ext := strings.ToUpper(f.Extension())
			if ext == "" {
				ext = "未知格式"
			}
			size := FileItem{Size: f.Size}.SizeLabel()
			if size == "" {
				size = "0 B"
			}
			label := ext + " · " + size
			if ext == "DOCX" {
				label += " · 语义预览"
			} else if ext == "PPTX" {
				label += " · 简化版式"
			}
			components.Caption(label).Style(s.Grow(1), s.TextColor(components.Text2Color))
			if a.ExportDocument != nil {
				components.SubtleButton("另存为", func() { export(false) }).Disabled(busy)
				components.SubtleButton("用默认应用打开", func() { export(true) }).Disabled(busy)
			}
		})
		ui.Show(func() bool { return status.Get() != "" }, func() { components.Caption(status.Get) })
		if a.LoadDocument == nil {
			components.Muted("此格式暂不支持预览")
			return
		}
		type result struct {
			content *DocumentContent
			err     error
		}
		pending := ui.NewAsync[struct{}](nil, func(context.Context, struct{}) (result, error) {
			doc, err := a.LoadDocument(lifetime, f)
			return result{doc, err}, nil
		})
		ui.Loading(func() { components.Muted("正在准备预览…") }, func() {
			ui.Dynamic(func() {
				r := pending.Get()
				if r.err != nil {
					components.EmptyStateCompact(components.IconWarn, "无法预览", r.err.Error(), nil)
					return
				}
				d := r.content
				switch {
				case d == nil:
					components.Muted("没有可预览的内容")
				case d.PDF != nil:
					pdfView(lifetime, d.PDF)
				case d.Office != nil && len(d.Office.Slides) > 0:
					slideView(d)
				case d.Office != nil:
					ui.ScrollView().Style(s.Grow(1), s.MinHeight(0), s.Width(s.Fill)).Children(func() {
						ui.Column().Style(s.Gap(components.SpaceM), s.Padding(components.SpaceM), s.MinWidth(0), s.Width(s.Fill)).Children(func() { wordBlocks(d, d.Office.Blocks) })
					})
				}
			})
		})
	})
}

func wordBlocks(d *DocumentContent, blocks []office.Block) {
	for _, b := range blocks {
		switch {
		case b.Image != "":
			if img := d.Images[b.Image]; img != nil {
				w, h := img.Size()
				ui.Image(img).Fit(ui.Contain).Style(s.Width(s.Fill), s.MaxWidth(float32(w)), s.Height(min(360, float32(h))))
			}
		case len(b.Rows) > 0:
			ui.Column().Style(s.Width(s.Fill), s.Gap(1), s.Background(components.DividerColor), s.Padding(1)).Children(func() {
				for _, row := range b.Rows {
					ui.Row().Style(s.Gap(1), s.Width(s.Fill), s.Align(s.Stretch)).Children(func() {
						for _, cell := range row {
							ui.Column().Style(s.Grow(1), s.Width(0), s.MinWidth(0), s.Background(components.CardColor), s.Padding(components.SpaceS), s.Gap(components.SpaceXS)).Children(func() { wordBlocks(d, cell) })
						}
					})
				}
			})
		default:
			style := components.ReadingText
			switch b.Heading {
			case 0:
			case 1:
				style = components.TitleText
			case 2:
				style = components.SubtitleText
			default:
				style = components.HeadingText
			}
			ui.Text(b.Text).Selectable().Style(style, s.MinWidth(0), s.Width(s.Fill), s.PaddingLeft(float32(b.Indent)*components.SpaceM))
		}
	}
}

func pageButtons(page *ui.Signal[int], count int, goTo func(int)) {
	components.SubtleButton("上一页", func() { goTo(max(0, page.Peek()-1)) }).Disabled(func() bool { return page.Get() == 0 })
	components.Caption(func() string { return fmt.Sprintf("%d / %d", page.Get()+1, count) }).Style(components.NumericText)
	components.SubtleButton("下一页", func() { goTo(min(count-1, page.Peek()+1)) }).Disabled(func() bool { return page.Get() >= count-1 })
}

func slideView(d *DocumentContent) {
	page := ui.NewSignal(0)
	ui.Row().Style(components.HRow).Children(func() { pageButtons(page, len(d.Office.Slides), func(i int) { page.Set(i) }) })
	box := ui.Column().Style(s.Grow(1), s.MinWidth(0), s.MinHeight(0), s.Width(s.Fill), s.Align(s.Center), s.Justify(s.Center))
	size := box.Size()
	box.Children(func() {
		ui.Dynamic(func() {
			bounds := size.Get()
			doc := d.Office
			scale := min(bounds.Width/doc.Width, bounds.Height/doc.Height)
			if scale <= 0 {
				return
			}
			slide := doc.Slides[page.Get()]
			ui.Column().Label("幻灯片").Style(s.Width(scale*doc.Width), s.Height(scale*doc.Height), s.Background(components.CardColor), s.Overflow(s.Clip)).Children(func() {
				for _, sh := range slide {
					ui.Column().Style(s.Position(s.Absolute), s.Left(sh.X*scale), s.Top(sh.Y*scale), s.Width(sh.W*scale), s.Height(sh.H*scale), s.Overflow(s.Clip), s.Justify(s.Center)).Children(func() {
						switch {
						case sh.Image != "":
							if img := d.Images[sh.Image]; img != nil {
								ui.Image(img).Fit(ui.Contain).Style(s.Width(s.Fill), s.Height(s.Fill))
							}
						case sh.Placeholder != "":
							ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.BorderWidth(1), s.BorderColor(components.DividerColor), s.Align(s.Center), s.Justify(s.Center), s.Background(components.LayerColor)).Children(func() { components.Muted("〔" + sh.Placeholder + "〕") })
						default:
							font := max(float32(5), min(sh.Font*scale, bounds.Height))
							ui.Text(sh.Text).Selectable().Style(components.BodyPlainText, s.FontSize(font), s.FixedLineHeight(font*1.2), s.Width(s.Fill))
						}
					})
				}
			})
		})
	})
}
