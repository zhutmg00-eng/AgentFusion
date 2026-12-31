package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/office"
	"agentfusion/native/internal/pdf"
	"agentfusion/native/internal/views"
)

func (c *Controller) copyDocument(ctx context.Context, f views.DocumentFile, dst io.Writer, bounded bool) error {
	c.mu.Lock()
	api := c.api
	c.mu.Unlock()
	if api == nil {
		return errors.New("服务未连接")
	}
	if f.Session == "" && f.Version <= 0 {
		return errors.New("未能确定产物版本")
	}
	body, err := api.PreviewStream(ctx, f.Session, f.ID, f.Version)
	if err != nil {
		return errors.New("无法读取原文件，文件可能已移除")
	}
	defer body.Close()
	var reader io.Reader = body
	if bounded {
		reader = io.LimitReader(body, pdf.MaxBytes+1)
	}
	h := sha256.New()
	size, err := io.Copy(io.MultiWriter(dst, h), reader)
	if err != nil {
		return errors.New("文件传输中断或写入失败")
	}
	if bounded && size > pdf.MaxBytes {
		return errors.New("文件超过 64 MiB 预览上限")
	}
	if size != f.Size || (f.Hash != "" && !strings.EqualFold(fmt.Sprintf("%x", h.Sum(nil)), f.Hash)) {
		return errors.New("文件已变更，请重新打开预览")
	}
	return nil
}

func (c *Controller) loadDocument(ctx context.Context, f views.DocumentFile) (*views.DocumentContent, error) {
	ext := f.Extension()
	switch ext {
	case "pdf", "docx", "pptx":
	case "doc", "ppt":
		return nil, errors.New("旧版 Office 格式需要用本机应用打开")
	default:
		return nil, errors.New("暂不支持此格式的原生预览")
	}
	if f.Size > pdf.MaxBytes {
		return nil, errors.New("文件超过 64 MiB 预览上限")
	}
	var buf bytes.Buffer
	readCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	if err := c.copyDocument(readCtx, f, &buf, true); err != nil {
		return nil, err
	}
	if ext == "pdf" {
		doc, err := c.openPDF(ctx, buf.Bytes())
		if err != nil {
			return nil, err
		}
		return &views.DocumentContent{PDF: doc}, nil
	}
	doc, err := office.Parse(ctx, buf.Bytes(), ext)
	if err != nil {
		return nil, err
	}
	images := map[string]*ui.Bitmap{}
	for name, img := range doc.Images {
		images[name] = ui.NewBitmap(img)
	}
	doc.Images = nil
	return &views.DocumentContent{Office: doc, Images: images}, nil
}

// Close waits for profile removal too, including when the window closes
// while a worker is still starting.
func (c *Controller) openPDF(ctx context.Context, data []byte) (*pdf.Document, error) {
	c.mu.Lock()
	if c.dead {
		c.mu.Unlock()
		return nil, context.Canceled
	}
	base := c.previewCtx
	c.previewWorkers.Add(1)
	c.mu.Unlock()
	life, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(base, cancel)
	release := func() { stop(); cancel(); c.previewWorkers.Done() }
	doc, err := pdf.Open(life, c.opts.DataRoot, data)
	if err != nil {
		release()
		return nil, err
	}
	context.AfterFunc(life, func() { doc.Close(); release() })
	return doc, nil
}

func removePreviewCopy(path string) {
	os.Remove(path)
	os.Remove(filepath.Dir(path))
}

// Shell.OpenPath can execute scripts, installers and shortcuts. Only hand a
// document extension to the shell. Unknown files keep their bytes as .bin.
func openName(ext string) string {
	switch ext {
	case "pdf", "doc", "docx", "ppt", "pptx", "xls", "xlsx", "odt", "ods", "odp", "rtf", "csv", "txt", "md", "png", "jpg", "jpeg", "gif", "webp", "bmp", "tif", "tiff", "mp3", "wav", "mp4", "mov", "mkv", "avi", "zip", "rar", "7z", "epub":
		return "预览." + ext
	}
	return "预览.bin"
}

func (c *Controller) exportDocument(f views.DocumentFile, open bool) (string, error) {
	var path string
	var err error
	if open {
		if c.opts.OpenPreview == nil || !filepath.IsAbs(c.opts.DataRoot) {
			return "", errors.New("无法打开默认应用")
		}
		dir, err := os.MkdirTemp(c.opts.DataRoot, ".open-")
		if err != nil {
			return "", errors.New("无法创建临时目录")
		}
		path = filepath.Join(dir, openName(f.Extension()))
	} else {
		if c.opts.SavePreview == nil {
			return "", errors.New("保存对话框不可用")
		}
		name := filepath.Base(f.Name)
		if !filepath.IsLocal(name) || strings.ContainsAny(name, "<>:\"/\\|?*") {
			name = "文件.bin"
		}
		path, err = c.opts.SavePreview(name)
		if err != nil {
			return "", errors.New("无法打开保存对话框")
		}
		if path == "" {
			return "", nil
		}
	}
	keep := false
	defer func() {
		if open && !keep {
			removePreviewCopy(path)
		}
	}()
	tmp, err := os.CreateTemp(filepath.Dir(path), ".save-*")
	if err != nil {
		return "", errors.New("无法在目标目录创建文件")
	}
	defer os.Remove(tmp.Name())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	err = c.copyDocument(ctx, f, tmp, false)
	closeErr := tmp.Close()
	if err != nil {
		return "", err
	}
	if closeErr != nil || os.Rename(tmp.Name(), path) != nil {
		return "", errors.New("无法保存文件，请检查权限或文件占用")
	}
	if !open {
		return "已保存", nil
	}
	if c.opts.OpenPreview(path) != nil {
		return "", errors.New("系统没有可用的默认应用，请另存为")
	}
	c.mu.Lock()
	if !c.dead {
		c.openedCopies = append(c.openedCopies, path)
		keep = true
	}
	c.mu.Unlock()
	return "已打开临时副本", nil
}
