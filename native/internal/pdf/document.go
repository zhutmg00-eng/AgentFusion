// Package pdf exchanges bounded, uncompressed RGBA frames with a sandboxed worker.
package pdf

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"io"
	"os"
	"sync"
	"time"
)

const (
	WorkerFlag = "--native-pdf-worker"
	MaxBytes   = 64 << 20
	maxPixels  = 6_000_000
	maxPages   = 10000
	maxSide    = 4096
)

type Document struct {
	Pages   int
	in, out *os.File
	stop    func()
	once    sync.Once
	mu      sync.Mutex
}

func (d *Document) PageCount() int { return d.Pages }

func (d *Document) Close() {
	d.once.Do(func() {
		d.stop()
		d.in.Close()
		d.out.Close()
	})
}

func (d *Document) exchange(ctx context.Context, fn func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	limit, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	stop := context.AfterFunc(limit, d.Close)
	err := fn()
	stop()
	if limit.Err() != nil {
		return limit.Err()
	}
	if err != nil {
		d.Close()
	}
	return err
}

func Open(ctx context.Context, root string, b []byte) (*Document, error) {
	if len(b) == 0 || len(b) > MaxBytes {
		return nil, errors.New("PDF 为空或超过 64 MiB")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	d, err := launch(root)
	if err != nil {
		return nil, fmt.Errorf("无法启动 PDF 沙箱：%w", err)
	}
	if err := d.load(ctx, b); err != nil {
		d.Close()
		return nil, err
	}
	return d, nil
}

func (d *Document) load(ctx context.Context, b []byte) error {
	return d.exchange(ctx, func() error {
		if err := binary.Write(d.in, binary.LittleEndian, uint32(len(b))); err != nil {
			return err
		}
		if _, err := d.in.Write(b); err != nil {
			return err
		}
		var pages uint32
		if err := binary.Read(d.out, binary.LittleEndian, &pages); err != nil {
			return fmt.Errorf("PDF 解码器未响应：%w", err)
		}
		if pages == 0 || pages > maxPages {
			return errors.New("PDF 已加密、损坏或页数超限")
		}
		d.Pages = int(pages)
		return nil
	})
}

func (d *Document) Render(ctx context.Context, index, width int) (*image.RGBA, error) {
	if index < 0 || index >= d.Pages || width < 1 || width > maxSide {
		return nil, errors.New("页码或宽度无效")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	var img *image.RGBA
	err := d.exchange(ctx, func() error {
		if err := binary.Write(d.in, binary.LittleEndian, [2]uint32{uint32(index), uint32(width)}); err != nil {
			return err
		}
		var size [2]uint32
		if err := binary.Read(d.out, binary.LittleEndian, &size); err != nil {
			return err
		}
		w, h := size[0], size[1]
		if w == 0 || h == 0 || w > maxSide || h > maxSide || w*h > maxPixels {
			return errors.New("PDF 页面尺寸无效或无法渲染")
		}
		img = image.NewRGBA(image.Rect(0, 0, int(w), int(h)))
		_, err := io.ReadFull(d.out, img.Pix)
		return err
	})
	if err != nil {
		return nil, err
	}
	return img, nil
}
