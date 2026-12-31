package views

import (
	"context"
	"errors"
	"image"
	"image/color"
	"image/draw"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/office"
)

type samplePages struct{ calls atomic.Int32 }

func (*samplePages) PageCount() int { return 120 }
func (p *samplePages) Render(ctx context.Context, i, w int) (*image.RGBA, error) {
	p.calls.Add(1)
	img := image.NewRGBA(image.Rect(0, 0, w, w*4/3))
	draw.Draw(img, img.Bounds(), image.White, image.Point{}, draw.Src)
	for y := 80; y < w; y += 60 {
		draw.Draw(img, image.Rect(80, y, w-80, y+15), image.NewUniform(color.RGBA{30, 60, 100, 255}), image.Point{}, draw.Src)
	}
	return img, nil
}
func awaitDocument(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	for i := 0; i < 1500; i++ {
		runtime.Gosched()
		tt.Advance(10 * time.Millisecond)
		if tt.HasText(label) {
			tt.Advance(200 * time.Millisecond)
			return
		}
	}
	t.Fatalf("missing %q in %v", label, tt.Texts())
}
func TestDocumentDialogs(t *testing.T) {
	for _, ext := range []string{"pdf", "docx", "pptx", "doc"} {
		t.Run(ext, func(t *testing.T) {
			m := demoModel(StateReady)
			f := DocumentFile{ID: "doc", Name: "项目计划." + ext, Size: 4800, Version: 3}
			m.OpenArtifactPreview(&ArtifactPreviewState{ArtifactID: f.ID, Title: f.Name, SelectedVersion: 3, Binary: true, File: &f})
			pages := &samplePages{}
			closed := make(chan struct{})
			a := Actions{LoadDocument: func(ctx context.Context, got DocumentFile) (*DocumentContent, error) {
				if got != f {
					t.Errorf("wrong file %+v", got)
				}
				context.AfterFunc(ctx, func() { close(closed) })
				switch ext {
				case "pdf":
					return &DocumentContent{PDF: pages}, nil
				case "pptx":
					return &DocumentContent{Office: &office.Document{Width: 1600, Height: 900, Slides: [][]office.Shape{{{Text: "第一张幻灯片", X: 80, Y: 60, W: 1300, H: 200, Font: 80}, {X: 80, Y: 280, W: 1400, H: 500, Placeholder: "图表"}}, {{Text: "第二张幻灯片", W: 1400, H: 200, Font: 80}}}}}, nil
				case "docx":
					return &DocumentContent{Office: &office.Document{Blocks: []office.Block{{Text: "交付计划", Heading: 1}, {Text: "1. 确认文档范围"}, {Rows: [][][]office.Block{{{{Text: "里程碑"}}, {{Text: "日期"}}}, {{{Text: "发布"}}, {{Text: "1 月 6 日"}}}}}}}}, nil
				}
				return nil, errors.New("此文件需要外部应用")
			}, ExportDocument: func(DocumentFile, bool) (string, error) { t.Error("export without click"); return "", nil }}
			tt := openShellActions(t, m, false, 1320, 860, a)
			defer tt.Close()
			awaitDocument(t, tt, map[string]string{"pdf": "第 1 页", "docx": "里程碑", "pptx": "第一张幻灯片", "doc": "此文件需要外部应用"}[ext])
			for _, name := range []string{"另存为", "用默认应用打开"} {
				if !tt.HasText(name) {
					t.Error(name)
				}
			}
			if ext == "pdf" {
				for n := 0; n < 100; n++ {
					runtime.Gosched()
					tt.Advance(10 * time.Millisecond)
				}
				if n := pages.calls.Load(); n < 1 || n > 4 {
					t.Fatalf("rendered %d of 120 pages", n)
				}
			}
			writeShot(t, tt, "document-"+ext+".png")
			if ext == "pdf" || ext == "pptx" {
				if err := tt.Click("下一页"); err != nil {
					t.Fatal(err)
				}
				if ext == "pptx" {
					awaitDocument(t, tt, "第二张幻灯片")
				} else {
					awaitDocument(t, tt, "2 / 120")
					if err := tt.Click("放大"); err != nil {
						t.Fatal(err)
					}
					awaitDocument(t, tt, "125%")
					if err := tt.Click("适应宽度"); err != nil {
						t.Fatal(err)
					}
					awaitDocument(t, tt, "100%")
				}
			}
			if err := tt.Click("关闭产物预览"); err != nil {
				t.Fatal(err)
			}
			tt.Advance(time.Second)
			select {
			case <-closed:
			case <-time.After(time.Second):
				t.Fatal("document not disposed")
			}
			if len(tt.Untracked()) > 0 {
				t.Error(tt.Untracked())
			}
		})
	}
}
