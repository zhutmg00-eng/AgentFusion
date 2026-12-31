package views

import (
	"context"
	"sync"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/components"
)

const pageBudget = 96 << 20

type frameKey struct{ index, width int }
type frame struct {
	bitmap *ui.Bitmap
	reason string
}
type pageCache struct {
	mu    sync.Mutex
	order []frameKey
	pages map[frameKey]*ui.Bitmap
	bytes int
}

func bitmapBytes(b *ui.Bitmap) int { w, h := b.Size(); return w * h * 4 }

func (c *pageCache) fetch(ctx, lifetime context.Context, doc PageSource, k frameKey) frame {
	// Serialize the pipe and drop queued work belonging to disposed rows.
	// Scrolling away must not cancel a frame midway through an IPC message.
	c.mu.Lock()
	defer c.mu.Unlock()
	if ctx.Err() != nil || lifetime.Err() != nil {
		return frame{}
	}
	if img := c.pages[k]; img != nil {
		for i, old := range c.order {
			if old == k {
				copy(c.order[i:], c.order[i+1:])
				c.order[len(c.order)-1] = k
				break
			}
		}
		return frame{bitmap: img}
	}
	img, err := doc.Render(lifetime, k.index, k.width)
	if err != nil {
		return frame{reason: "页面渲染失败，文件可能损坏或超出资源限制"}
	}
	bmp := ui.NewBitmap(img)
	c.bytes += bitmapBytes(bmp)
	c.pages[k] = bmp
	c.order = append(c.order, k)
	for c.bytes > pageBudget {
		oldest := c.order[0]
		c.bytes -= bitmapBytes(c.pages[oldest])
		delete(c.pages, oldest)
		c.order = c.order[1:]
	}
	return frame{bitmap: bmp}
}

func pdfView(lifetime context.Context, doc PageSource) {
	cache := &pageCache{pages: map[frameKey]*ui.Bitmap{}}
	pages := make([]int, doc.PageCount())
	for i := range pages {
		pages[i] = i
	}
	page, zoom := ui.NewSignal(0), ui.NewSignal(100)
	var list *ui.ListElement[int, int]
	ui.Row().Style(components.HRow, s.Wrap(true), s.Gap(components.SpaceXS)).Children(func() {
		pageButtons(page, len(pages), func(i int) {
			if list != nil {
				list.ScrollTo(i, s.Start)
			}
		})
		ui.Row().Style(s.Grow(1))
		components.SubtleButton("缩小", func() { zoom.Set(max(50, zoom.Peek()-25)) }).Disabled(func() bool { return zoom.Get() <= 50 })
		components.Caption(func() string { return itoa(zoom.Get()) + "%" }).Style(components.NumericText)
		components.SubtleButton("放大", func() { zoom.Set(min(250, zoom.Peek()+25)) }).Disabled(func() bool { return zoom.Get() >= 250 })
		components.SubtleButton("适应宽度", func() { zoom.Set(100) })
	})
	box := ui.Column().Style(s.Width(s.Fill), s.Grow(1), s.MinHeight(0), s.MinWidth(0))
	size := box.Size()
	box.Children(func() {
		ui.Dynamic(func() {
			viewport := size.Get().Width
			if viewport <= 0 {
				return
			}
			width := max(1, (viewport-components.SpaceM)*float32(zoom.Get())/100)
			pixels := min(2800, max(128, int(width*1.6)))
			keep := page.Peek()
			list = ui.List(pages, func(i int) int { return i }, func(i int, _ ui.ListRow) {
				ui.Column().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(components.SpaceXS), s.PaddingY(components.SpaceXS)).Children(func() {
					components.Caption("第 " + itoa(i+1) + " 页")
					request := ui.NewAsync[struct{}](nil, func(ctx context.Context, _ struct{}) (frame, error) {
						return cache.fetch(ctx, lifetime, doc, frameKey{i, pixels}), nil
					})
					ui.Loading(func() {
						ui.Column().Style(s.Height(width*1.3), s.Width(width), s.Background(components.CardColor), s.Align(s.Center), s.Justify(s.Center)).Children(func() { components.Muted("正在渲染…") })
					}, func() {
						ui.Dynamic(func() {
							result := request.Get()
							if result.bitmap == nil {
								components.Muted(result.reason)
								return
							}
							w, h := result.bitmap.Size()
							ui.Image(result.bitmap).Fit(ui.Contain).Style(s.Width(width), s.Height(width*float32(h)/float32(w)))
						})
					})
				})
			}).Label("PDF 页面").EstimatedRowHeight(width*1.3).Overscan(1).RowWidth(max(width, viewport)).Style(s.Grow(1), s.MinWidth(0), s.MinHeight(0))
			if keep > 0 {
				list.ScrollTo(keep, s.Start)
			}
			ui.AfterFrame(func() {
				first, last := list.Visible()
				if last > first {
					page.Set(first)
				}
			})
		})
	})
}
