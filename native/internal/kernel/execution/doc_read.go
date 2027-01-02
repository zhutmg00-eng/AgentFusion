package execution

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"agentfusion/native/internal/kernel/docread"
)

func (x *Executor) readDocument(ctx context.Context, r Request, rel, abs, shown string) M {
	f, e := x.root.Open(rel)
	if e != nil {
		return x.ioerror(r, e, shown)
	}
	defer f.Close()
	st, e := f.Stat()
	if e != nil {
		return x.ioerror(r, e, shown)
	}
	if !st.Mode().IsRegular() {
		return failure(r, "arguments", "不是普通文件："+shown, true)
	}
	if !singleLink(f, st) {
		return denied(r, "permission", "文件有多个链接或无法确认归属，拒绝读取。")
	}
	raw, e := io.ReadAll(io.LimitReader(f, docread.MaxFileBytes+1))
	if e != nil {
		return x.ioerror(r, e, shown)
	}
	if len(raw) > docread.MaxFileBytes {
		return failure(r, "environment", fmt.Sprintf("文件超过 %d MiB 读取限制", docread.MaxFileBytes>>20), true)
	}
	if ctx.Err() != nil {
		return cancelled(r)
	}

	mode, _ := r.Args["mode"].(string)
	if mode == "" {
		mode = "text"
	}
	startPage, _ := r.Args["start_page"].(int)
	endPage, _ := r.Args["end_page"].(int)
	entry, _ := r.Args["entry"].(string)
	ext := strings.ToLower(filepath.Ext(rel))

	if mode == "render" {
		pdfData := raw
		displayName := shown
		if ext == ".zip" {
			if strings.TrimSpace(entry) == "" {
				return failure(r, "arguments", "渲染 ZIP 内的 PDF 需要提供 entry 参数指定内部 PDF 路径。", false)
			}
			innerPath, innerBytes, err := docread.ExtractEntryRaw(ctx, raw, entry)
			if err != nil {
				return failure(r, "arguments", err.Error(), true)
			}
			if !strings.EqualFold(path.Ext(innerPath), ".pdf") {
				return failure(r, "arguments", "mode=\"render\" 仅支持 PDF 文件："+innerPath, false)
			}
			pdfData = innerBytes
			displayName = shown + "::" + innerPath
		} else if ext != ".pdf" {
			return failure(r, "arguments", "mode=\"render\" 仅支持 PDF 文件，当前文件为 "+shown+"；请改用默认 mode=\"text\"。", false)
		}
		if x.cfg.RenderPDF == nil {
			return failure(r, "environment", "当前运行环境不支持 PDF 页面图像渲染，请使用默认 mode=\"text\" 提取文字。", false)
		}
		if startPage < 1 {
			startPage = 1
		}
		if endPage < startPage {
			endPage = startPage + 3
		}
		if endPage-startPage+1 > 4 {
			endPage = startPage + 3
		}
		total, pngs, err := x.cfg.RenderPDF(ctx, pdfData, startPage, endPage, 1280)
		if err != nil {
			return failure(r, "execution", "渲染 PDF 页面失败："+err.Error(), true)
		}
		actualEnd := startPage + len(pngs) - 1
		summary := fmt.Sprintf("已将 %s 第 %d–%d 页（共 %d 页）渲染为图像供视觉阅读。", displayName, startPage, actualEnd, total)
		if actualEnd < total {
			summary += fmt.Sprintf(" 后续页可继续调用 read_document(mode=\"render\", start_page=%d, end_page=%d)。", actualEnd+1, min(total, actualEnd+4))
		}
		blocks := make([]any, 0, len(pngs)+1)
		blocks = append(blocks, M{"type": "text", "text": summary})
		for _, p := range pngs {
			blocks = append(blocks, M{
				"type":     "image",
				"mimeType": "image/png",
				"data":     base64.StdEncoding.EncodeToString(p),
			})
		}
		out := M{"toolCallId": r.CallID, "toolName": r.Name, "isError": false, "content": blocks}
		out["details"] = M{"path": abs, "kind": "pdf", "mode": "render", "totalPages": total, "startPage": startPage, "endPage": actualEnd, "images": len(pngs)}
		return out
	}

	if docread.IsDocumentExt(ext) {
		res, err := docread.Extract(ctx, filepath.Base(rel), raw, docread.Options{
			StartPage: startPage,
			EndPage:   endPage,
			Entry:     entry,
		})
		if err != nil {
			return failure(r, "execution", "解析文档失败："+err.Error(), true)
		}
		out := result(r.CallID, r.Name, res.Text)
		out["details"] = M{
			"path":           abs,
			"kind":           res.Kind,
			"totalPages":     res.TotalPages,
			"startPage":      res.StartPage,
			"endPage":        res.EndPage,
			"truncated":      res.Truncated,
			"emptyTextPages": res.EmptyTextPages,
		}
		return out
	}

	// Plain UTF-8 text fallback if model calls read_document on a text/markdown/csv file.
	if bytes.IndexByte(raw[:min(len(raw), 4096)], 0) >= 0 || !utf8.Valid(raw) {
		return failure(r, "arguments", "暂不支持直接读取该二进制格式："+shown+"（内置支持 PDF、DOCX、PPTX、XLSX、ZIP 及纯文本）。", true)
	}
	text := string(raw)
	truncated := false
	if len(text) > docread.DefaultMaxChars {
		text = strings.ToValidUTF8(text[:docread.DefaultMaxChars], "") + "\n\n[文本已截断，请使用 read 工具按行分页阅读]"
		truncated = true
	}
	out := result(r.CallID, r.Name, text)
	out["details"] = M{"path": abs, "kind": "text", "truncated": truncated}
	return out
}
