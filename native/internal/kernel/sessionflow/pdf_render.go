package sessionflow

import (
	"bytes"
	"context"
	"fmt"
	"image/png"

	"agentfusion/native/internal/pdf"
)

func (v *Server) renderPDFPages(ctx context.Context, data []byte, startPage, endPage, width int) (int, [][]byte, error) {
	if v == nil || v.desktop == nil || v.root == "" {
		return 0, nil, fmt.Errorf("PDF 页面渲染仅在桌面宿主可用")
	}
	doc, err := pdf.Open(ctx, v.root, data)
	if err != nil {
		return 0, nil, err
	}
	defer doc.Close()
	total := doc.PageCount()
	if total <= 0 {
		return 0, nil, fmt.Errorf("PDF 不含可渲染页面")
	}
	if startPage < 1 {
		startPage = 1
	}
	if startPage > total {
		return 0, nil, fmt.Errorf("起始页 %d 超出 PDF 总页数 %d", startPage, total)
	}
	if endPage < startPage {
		endPage = startPage
	}
	if endPage > total {
		endPage = total
	}
	if endPage-startPage+1 > 4 {
		endPage = startPage + 3
	}
	if width < 320 || width > 2048 {
		width = 1280
	}
	out := make([][]byte, 0, endPage-startPage+1)
	for p := startPage; p <= endPage; p++ {
		img, err := doc.Render(ctx, p-1, width)
		if err != nil {
			return 0, nil, fmt.Errorf("渲染第 %d 页失败：%w", p, err)
		}
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			return 0, nil, fmt.Errorf("编码第 %d 页图像失败：%w", p, err)
		}
		out = append(out, buf.Bytes())
	}
	return total, out, nil
}
