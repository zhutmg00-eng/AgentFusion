// Package docread extracts bounded, readable text from local documents and
// archives (PDF, DOCX, PPTX, XLSX, ZIP) in pure Go without spawning external
// binaries or following external links.
package docread

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"path"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"

	"agentfusion/native/internal/office"
)

const (
	MaxFileBytes     = 64 << 20
	MaxZipEntries    = 4096
	MaxEntryBytes    = 32 << 20
	DefaultMaxChars  = 60_000
	defaultPDFPages  = 20
	defaultPPTPages  = 30
	defaultXLSXRows  = 2000
	maxXLSXPartBytes = 16 << 20
)

var (
	ErrUnsupported  = errors.New("不支持的文档格式")
	ErrPDFEncrypted = errors.New("PDF 已加密，无法直接提取文字；可改用 read_document 的 mode=\"render\" 渲染页面图像查看")
)

// Options controls bounded extraction and pagination.
type Options struct {
	StartPage int
	EndPage   int
	Entry     string
	MaxChars  int
}

// Result holds extracted text and pagination metadata.
type Result struct {
	Kind           string
	TotalPages     int
	StartPage      int
	EndPage        int
	Text           string
	Truncated      bool
	EmptyTextPages int
}

// IsDocumentExt reports whether ext (with or without leading dot) is handled by Extract.
func IsDocumentExt(ext string) bool {
	ext = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(ext), "."))
	switch ext {
	case "pdf", "docx", "pptx", "xlsx", "zip":
		return true
	}
	return false
}

// Extract parses data according to name's extension and returns bounded readable text.
func Extract(ctx context.Context, name string, data []byte, opt Options) (Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if len(data) == 0 {
		return Result{}, errors.New("文件为空")
	}
	if len(data) > MaxFileBytes {
		return Result{}, fmt.Errorf("文件超过 %d MiB 读取上限", MaxFileBytes>>20)
	}
	if opt.MaxChars <= 0 {
		opt.MaxChars = DefaultMaxChars
	}
	ext := strings.ToLower(strings.TrimPrefix(path.Ext(name), "."))
	switch ext {
	case "pdf":
		return extractPDF(ctx, data, opt)
	case "docx":
		return extractDOCX(ctx, data, opt)
	case "pptx":
		return extractPPTX(ctx, data, opt)
	case "xlsx":
		return extractXLSX(ctx, data, opt)
	case "zip":
		return extractZIP(ctx, data, opt, 0)
	default:
		return Result{}, ErrUnsupported
	}
}

func truncateText(s string, maxChars int) (string, bool) {
	if maxChars <= 0 || len(s) <= maxChars {
		return s, false
	}
	// Truncate cleanly at a UTF-8 rune boundary.
	out := strings.ToValidUTF8(s[:maxChars], "")
	if idx := strings.LastIndexByte(out, '\n'); idx > maxChars/2 {
		out = out[:idx]
	}
	return out, true
}

func decodeZipName(f *zip.File) string {
	if f == nil {
		return ""
	}
	name := f.Name
	if f.NonUTF8 || !utf8.ValidString(name) {
		if decoded, err := simplifiedchinese.GB18030.NewDecoder().String(name); err == nil && utf8.ValidString(decoded) && decoded != "" {
			name = decoded
		}
	}
	return strings.ReplaceAll(name, "\\", "/")
}

func safeZipEntryPath(p string) (string, bool) {
	p = strings.TrimPrefix(strings.ReplaceAll(p, "\\", "/"), "./")
	clean := path.Clean(p)
	if clean == "." || clean == "" || strings.HasPrefix(clean, "/") || strings.HasPrefix(clean, "../") || clean == ".." {
		return "", false
	}
	return clean, true
}

func extractZIP(ctx context.Context, data []byte, opt Options, depth int) (Result, error) {
	if depth > 1 {
		return Result{}, errors.New("不支持多层嵌套压缩包直接读取")
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return Result{}, fmt.Errorf("无法解析 ZIP 压缩包：%w", err)
	}
	if len(zr.File) > MaxZipEntries {
		return Result{}, fmt.Errorf("ZIP 条目过多（超过 %d）", MaxZipEntries)
	}

	type zipEntry struct {
		path string
		file *zip.File
	}
	entries := make([]zipEntry, 0, len(zr.File))
	for _, f := range zr.File {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		if f.FileInfo().IsDir() {
			continue
		}
		decoded := decodeZipName(f)
		clean, ok := safeZipEntryPath(decoded)
		if !ok {
			continue
		}
		entries = append(entries, zipEntry{path: clean, file: f})
	}
	sort.Slice(entries, func(i, j int) bool {
		return strings.ToLower(entries[i].path) < strings.ToLower(entries[j].path)
	})

	if want := strings.TrimSpace(opt.Entry); want != "" {
		wantClean, ok := safeZipEntryPath(want)
		if !ok {
			return Result{}, errors.New("压缩包内条目路径无效")
		}
		var target *zipEntry
		for i := range entries {
			if entries[i].path == wantClean {
				target = &entries[i]
				break
			}
		}
		if target == nil {
			for i := range entries {
				if strings.EqualFold(entries[i].path, wantClean) || strings.EqualFold(path.Base(entries[i].path), wantClean) {
					target = &entries[i]
					break
				}
			}
		}
		if target == nil {
			return Result{}, fmt.Errorf("ZIP 中未找到条目：%s", want)
		}
		if target.file.UncompressedSize64 > MaxEntryBytes {
			return Result{}, fmt.Errorf("ZIP 条目 %s 超过 %d MiB 读取限制", target.path, MaxEntryBytes>>20)
		}
		rc, err := target.file.Open()
		if err != nil {
			return Result{}, fmt.Errorf("无法打开 ZIP 条目 %s：%w", target.path, err)
		}
		body, readErr := io.ReadAll(io.LimitReader(rc, MaxEntryBytes+1))
		rc.Close()
		if readErr != nil {
			return Result{}, fmt.Errorf("读取 ZIP 条目 %s 失败：%w", target.path, readErr)
		}
		if len(body) > MaxEntryBytes {
			return Result{}, fmt.Errorf("ZIP 条目 %s 解压后超过 %d MiB 限制", target.path, MaxEntryBytes>>20)
		}
		ext := strings.ToLower(strings.TrimPrefix(path.Ext(target.path), "."))
		if ext == "zip" {
			return extractZIP(ctx, body, Options{MaxChars: opt.MaxChars}, depth+1)
		}
		if IsDocumentExt(ext) {
			subOpt := opt
			subOpt.Entry = ""
			res, err := Extract(ctx, target.path, body, subOpt)
			if err != nil {
				return Result{}, err
			}
			res.Text = fmt.Sprintf("[ZIP 内文件：%s]\n\n%s", target.path, res.Text)
			return res, nil
		}
		if bytes.IndexByte(body[:min(len(body), 4096)], 0) >= 0 {
			return Result{}, fmt.Errorf("ZIP 条目 %s 为不支持的二进制格式（%d 字节）", target.path, len(body))
		}
		text := string(body)
		if !utf8.Valid(body) {
			if decoded, derr := simplifiedchinese.GB18030.NewDecoder().String(text); derr == nil {
				text = decoded
			} else {
				text = strings.ToValidUTF8(text, "\ufffd")
			}
		}
		text, trunc := truncateText(text, opt.MaxChars)
		return Result{
			Kind:       "zip",
			TotalPages: 1,
			StartPage:  1,
			EndPage:    1,
			Text:       fmt.Sprintf("[ZIP 内文本文件：%s（%d 字节）]\n\n%s", target.path, len(body), text),
			Truncated:  trunc,
		}, nil
	}

	var b strings.Builder
	fmt.Fprintf(&b, "ZIP 压缩包共 %d 个文件：\n", len(entries))
	for i, e := range entries {
		fmt.Fprintf(&b, "%3d. %s (%s)\n", i+1, e.path, formatSize(e.file.UncompressedSize64))
	}
	b.WriteString("\n提示：调用 read_document 并传入 entry=\"条目路径\" 可直接读取其中的文本、PDF、PPTX、DOCX 或 XLSX 文件。")
	text, trunc := truncateText(b.String(), opt.MaxChars)
	return Result{
		Kind:       "zip",
		TotalPages: len(entries),
		StartPage:  1,
		EndPage:    len(entries),
		Text:       text,
		Truncated:  trunc,
	}, nil
}

// ExtractEntryRaw reads the raw uncompressed bytes of one entry from a ZIP
// archive (with GBK filename decoding and strict path/size limits).
func ExtractEntryRaw(ctx context.Context, data []byte, want string) (string, []byte, error) {
	if ctx != nil && ctx.Err() != nil {
		return "", nil, ctx.Err()
	}
	wantClean, ok := safeZipEntryPath(strings.TrimSpace(want))
	if !ok {
		return "", nil, errors.New("压缩包内条目路径无效")
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", nil, fmt.Errorf("无法解析 ZIP 压缩包：%w", err)
	}
	if len(zr.File) > MaxZipEntries {
		return "", nil, fmt.Errorf("ZIP 条目过多（超过 %d）", MaxZipEntries)
	}
	var exact, fallback *zip.File
	var exactPath, fallbackPath string
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		clean, valid := safeZipEntryPath(decodeZipName(f))
		if !valid {
			continue
		}
		if clean == wantClean {
			exact, exactPath = f, clean
			break
		}
		if fallback == nil && (strings.EqualFold(clean, wantClean) || strings.EqualFold(path.Base(clean), wantClean)) {
			fallback, fallbackPath = f, clean
		}
	}
	target, targetPath := exact, exactPath
	if target == nil {
		target, targetPath = fallback, fallbackPath
	}
	if target == nil {
		return "", nil, fmt.Errorf("ZIP 中未找到条目：%s", want)
	}
	if target.UncompressedSize64 > MaxEntryBytes {
		return "", nil, fmt.Errorf("ZIP 条目 %s 超过 %d MiB 读取限制", targetPath, MaxEntryBytes>>20)
	}
	rc, err := target.Open()
	if err != nil {
		return "", nil, fmt.Errorf("无法打开 ZIP 条目 %s：%w", targetPath, err)
	}
	body, readErr := io.ReadAll(io.LimitReader(rc, MaxEntryBytes+1))
	rc.Close()
	if readErr != nil {
		return "", nil, fmt.Errorf("读取 ZIP 条目 %s 失败：%w", targetPath, readErr)
	}
	if len(body) > MaxEntryBytes {
		return "", nil, fmt.Errorf("ZIP 条目 %s 解压后超过 %d MiB 限制", targetPath, MaxEntryBytes>>20)
	}
	return targetPath, body, nil
}

func formatSize(n uint64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

func extractDOCX(ctx context.Context, data []byte, opt Options) (Result, error) {
	doc, err := office.Parse(ctx, data, "docx")
	if err != nil {
		return Result{}, err
	}
	var b strings.Builder
	renderWordBlocks(&b, doc.Blocks)
	full := strings.TrimSpace(b.String())
	if full == "" {
		full = "（DOCX 文档未包含可提取文本）"
	}
	text, trunc := truncateText(full, opt.MaxChars)
	if trunc {
		text += "\n\n[DOCX 文本已达单次输出上限，可用 read 配合 offset/limit 分段继续阅读]"
	}
	return Result{
		Kind:       "docx",
		TotalPages: 1,
		StartPage:  1,
		EndPage:    1,
		Text:       text,
		Truncated:  trunc,
	}, nil
}

func renderWordBlocks(b *strings.Builder, blocks []office.Block) {
	for _, blk := range blocks {
		if len(blk.Rows) > 0 {
			for rIdx, row := range blk.Rows {
				cells := make([]string, len(row))
				for cIdx, cellBlocks := range row {
					var cb strings.Builder
					for _, sub := range cellBlocks {
						if t := strings.TrimSpace(sub.Text); t != "" {
							if cb.Len() > 0 {
								cb.WriteString(" ")
							}
							cb.WriteString(strings.ReplaceAll(t, "\n", " "))
						}
					}
					cells[cIdx] = strings.ReplaceAll(cb.String(), "|", "\\|")
				}
				b.WriteString("| ")
				b.WriteString(strings.Join(cells, " | "))
				b.WriteString(" |\n")
				if rIdx == 0 {
					seps := make([]string, len(cells))
					for i := range seps {
						seps[i] = "---"
					}
					b.WriteString("| ")
					b.WriteString(strings.Join(seps, " | "))
					b.WriteString(" |\n")
				}
			}
			b.WriteByte('\n')
			continue
		}
		if blk.Image != "" {
			fmt.Fprintf(b, "[图片: %s]\n\n", path.Base(blk.Image))
			continue
		}
		t := strings.TrimSpace(blk.Text)
		if t == "" {
			continue
		}
		if blk.Heading > 0 {
			lvl := min(6, blk.Heading)
			b.WriteString(strings.Repeat("#", lvl))
			b.WriteByte(' ')
			b.WriteString(t)
			b.WriteString("\n\n")
		} else {
			if blk.Indent > 0 {
				b.WriteString(strings.Repeat("  ", min(6, blk.Indent)))
			}
			b.WriteString(t)
			b.WriteString("\n\n")
		}
	}
}

func extractPPTX(ctx context.Context, data []byte, opt Options) (Result, error) {
	doc, err := office.Parse(ctx, data, "pptx")
	if err != nil {
		return Result{}, err
	}
	total := len(doc.Slides)
	if total == 0 {
		return Result{Kind: "pptx", Text: "（PPTX 演示文稿为空）"}, nil
	}
	start, end := pageRange(opt.StartPage, opt.EndPage, total, defaultPPTPages)
	slideTables, slideNotes := extractPPTXExtras(ctx, data)

	var b strings.Builder
	fmt.Fprintf(&b, "PPTX 共 %d 页（当前显示第 %d–%d 页）\n\n", total, start, end)
	truncated := end < total
	lastRendered := start - 1
	for p := start; p <= end; p++ {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		var pageBuf strings.Builder
		fmt.Fprintf(&pageBuf, "## 第 %d 页\n", p)
		shapes := append([]office.Shape(nil), doc.Slides[p-1]...)
		sort.SliceStable(shapes, func(i, j int) bool {
			if abs32(shapes[i].Y-shapes[j].Y) > doc.Height*0.03 {
				return shapes[i].Y < shapes[j].Y
			}
			return shapes[i].X < shapes[j].X
		})
		hasText := false
		for _, sh := range shapes {
			if t := strings.TrimSpace(sh.Text); t != "" {
				pageBuf.WriteString(t)
				pageBuf.WriteString("\n\n")
				hasText = true
			} else if sh.Placeholder != "" && sh.Placeholder != "表格" {
				fmt.Fprintf(&pageBuf, "[%s]\n\n", sh.Placeholder)
			} else if sh.Image != "" {
				fmt.Fprintf(&pageBuf, "[图片: %s]\n\n", path.Base(sh.Image))
			}
		}
		if tbls := slideTables[p]; len(tbls) > 0 {
			for _, tbl := range tbls {
				pageBuf.WriteString(tbl)
				pageBuf.WriteByte('\n')
				hasText = true
			}
		}
		if note := strings.TrimSpace(slideNotes[p]); note != "" {
			fmt.Fprintf(&pageBuf, "> 演讲者备注：%s\n\n", strings.ReplaceAll(note, "\n", "\n> "))
			hasText = true
		}
		if !hasText {
			pageBuf.WriteString("（本页无可提取文字，可能以图片为主）\n\n")
		}
		if lastRendered >= start && b.Len()+pageBuf.Len() > opt.MaxChars {
			truncated = true
			break
		}
		b.WriteString(pageBuf.String())
		lastRendered = p
	}
	if lastRendered < total {
		fmt.Fprintf(&b, "[已显示第 %d–%d 页（共 %d 页）。继续阅读请指定 start_page=%d, end_page=%d]", start, lastRendered, total, lastRendered+1, min(total, lastRendered+defaultPPTPages))
	}
	return Result{
		Kind:       "pptx",
		TotalPages: total,
		StartPage:  start,
		EndPage:    max(start, lastRendered),
		Text:       strings.TrimSpace(b.String()),
		Truncated:  truncated || lastRendered < total,
	}, nil
}

func abs32(v float32) float32 {
	if v < 0 {
		return -v
	}
	return v
}

// extractPPTXExtras reads slide tables (<a:tbl>) and speaker notes (<p:notes>)
// from the same OOXML zip, supplementing office.Parse's shape texts.
func extractPPTXExtras(ctx context.Context, data []byte) (tables map[int][]string, notes map[int]string) {
	tables = map[int][]string{}
	notes = map[int]string{}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return
	}
	byName := make(map[string]*zip.File, len(zr.File))
	for _, f := range zr.File {
		byName[f.Name] = f
	}
	readPart := func(name string) []byte {
		f := byName[name]
		if f == nil || f.UncompressedSize64 > maxXLSXPartBytes {
			return nil
		}
		rc, err := f.Open()
		if err != nil {
			return nil
		}
		defer rc.Close()
		b, _ := io.ReadAll(io.LimitReader(rc, maxXLSXPartBytes+1))
		if len(b) > maxXLSXPartBytes {
			return nil
		}
		return b
	}
	relsMap := func(part string) map[string]string {
		out := map[string]string{}
		relPart := path.Join(path.Dir(part), "_rels", path.Base(part)+".rels")
		raw := readPart(relPart)
		if len(raw) == 0 {
			return out
		}
		type rel struct {
			ID     string `xml:"Id,attr"`
			Target string `xml:"Target,attr"`
			Type   string `xml:"Type,attr"`
			Mode   string `xml:"TargetMode,attr"`
		}
		var doc struct {
			Rels []rel `xml:"Relationship"`
		}
		if xml.Unmarshal(raw, &doc) != nil {
			return out
		}
		for _, r := range doc.Rels {
			if strings.EqualFold(r.Mode, "External") || r.Target == "" {
				continue
			}
			tgt := path.Join(path.Dir(part), r.Target)
			if strings.HasPrefix(r.Target, "/") {
				tgt = path.Clean(r.Target[1:])
			}
			out[r.ID] = tgt
			if strings.HasSuffix(r.Type, "/notesSlide") {
				out["__notes__"] = tgt
			}
		}
		return out
	}
	pres := readPart("ppt/presentation.xml")
	if len(pres) == 0 {
		return
	}
	pRels := relsMap("ppt/presentation.xml")
	dec := xml.NewDecoder(bytes.NewReader(pres))
	slideIdx := 0
	for {
		if ctx.Err() != nil {
			return
		}
		tok, err := dec.Token()
		if err != nil {
			break
		}
		se, ok := tok.(xml.StartElement)
		if !ok || se.Name.Local != "sldId" {
			continue
		}
		var rid string
		for _, a := range se.Attr {
			if a.Name.Local == "id" && a.Name.Space != "" {
				rid = a.Value
				break
			}
		}
		if rid == "" {
			continue
		}
		slideIdx++
		slidePart := pRels[rid]
		if slidePart == "" {
			continue
		}
		if raw := readPart(slidePart); len(raw) > 0 {
			if ts := parseDrawingTables(raw); len(ts) > 0 {
				tables[slideIdx] = ts
			}
		}
		sRels := relsMap(slidePart)
		if notePart := sRels["__notes__"]; notePart != "" {
			if raw := readPart(notePart); len(raw) > 0 {
				if nt := extractXMLTextTokens(raw); nt != "" {
					notes[slideIdx] = nt
				}
			}
		}
	}
	return
}

func parseDrawingTables(raw []byte) []string {
	dec := xml.NewDecoder(bytes.NewReader(raw))
	var out []string
	var inTbl, inRow, inCell, inText bool
	var rows [][]string
	var curRow []string
	var cellBuf strings.Builder
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "tbl":
				inTbl = true
				rows = nil
			case "tr":
				if inTbl {
					inRow = true
					curRow = nil
				}
			case "tc":
				if inRow {
					inCell = true
					cellBuf.Reset()
				}
			case "t":
				if inCell {
					inText = true
				}
			case "br":
				if inCell {
					cellBuf.WriteByte(' ')
				}
			}
		case xml.CharData:
			if inText {
				cellBuf.Write(t)
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				inText = false
			case "p":
				if inCell && cellBuf.Len() > 0 && !strings.HasSuffix(cellBuf.String(), " ") {
					cellBuf.WriteByte(' ')
				}
			case "tc":
				if inCell {
					inCell = false
					txt := strings.TrimSpace(cellBuf.String())
					txt = strings.ReplaceAll(txt, "|", "\\|")
					curRow = append(curRow, txt)
				}
			case "tr":
				if inRow {
					inRow = false
					if len(curRow) > 0 {
						rows = append(rows, curRow)
					}
				}
			case "tbl":
				if inTbl {
					inTbl = false
					if len(rows) > 0 {
						var b strings.Builder
						for i, row := range rows {
							b.WriteString("| ")
							b.WriteString(strings.Join(row, " | "))
							b.WriteString(" |\n")
							if i == 0 {
								seps := make([]string, len(row))
								for j := range seps {
									seps[j] = "---"
								}
								b.WriteString("| ")
								b.WriteString(strings.Join(seps, " | "))
								b.WriteString(" |\n")
							}
						}
						out = append(out, b.String())
					}
				}
			}
		}
	}
	return out
}

func extractXMLTextTokens(raw []byte) string {
	dec := xml.NewDecoder(bytes.NewReader(raw))
	var b strings.Builder
	var inBody, inT bool
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "txBody":
				inBody = true
			case "t":
				if inBody {
					inT = true
				}
			case "br":
				if inBody {
					b.WriteByte('\n')
				}
			}
		case xml.CharData:
			if inT {
				b.Write(t)
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				inT = false
			case "p":
				if inBody {
					b.WriteByte('\n')
				}
			case "txBody":
				inBody = false
			}
		}
	}
	lines := strings.Split(b.String(), "\n")
	clean := make([]string, 0, len(lines))
	for _, l := range lines {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		// Skip standalone slide-number placeholder text in notes.
		if _, err := strconv.Atoi(l); err == nil && len(lines) <= 4 {
			continue
		}
		clean = append(clean, l)
	}
	return strings.Join(clean, "\n")
}

func extractXLSX(ctx context.Context, data []byte, opt Options) (Result, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return Result{}, errors.New("XLSX 文件损坏或不是有效的压缩包")
	}
	if len(zr.File) > MaxZipEntries {
		return Result{}, errors.New("XLSX 结构过于复杂")
	}
	byName := make(map[string]*zip.File, len(zr.File))
	for _, f := range zr.File {
		byName[f.Name] = f
	}
	readPart := func(name string) ([]byte, error) {
		f := byName[name]
		if f == nil {
			return nil, nil
		}
		if f.UncompressedSize64 > maxXLSXPartBytes {
			return nil, errors.New("XLSX 工作表超过单表大小限制")
		}
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		defer rc.Close()
		b, err := io.ReadAll(io.LimitReader(rc, maxXLSXPartBytes+1))
		if err != nil {
			return nil, err
		}
		if len(b) > maxXLSXPartBytes {
			return nil, errors.New("XLSX 工作表超过单表大小限制")
		}
		return b, nil
	}

	// Parse shared strings table if present.
	var shared []string
	if raw, err := readPart("xl/sharedStrings.xml"); err == nil && len(raw) > 0 {
		dec := xml.NewDecoder(bytes.NewReader(raw))
		var inSI, inT bool
		var sb strings.Builder
		for {
			tok, err := dec.Token()
			if err != nil {
				break
			}
			switch t := tok.(type) {
			case xml.StartElement:
				if t.Name.Local == "si" {
					inSI = true
					sb.Reset()
				} else if inSI && t.Name.Local == "t" {
					inT = true
				}
			case xml.CharData:
				if inT {
					sb.Write(t)
				}
			case xml.EndElement:
				if t.Name.Local == "t" {
					inT = false
				} else if t.Name.Local == "si" && inSI {
					inSI = false
					shared = append(shared, sb.String())
				}
			}
		}
	}

	// Resolve workbook sheets & targets.
	rels := map[string]string{}
	if raw, err := readPart("xl/_rels/workbook.xml.rels"); err == nil && len(raw) > 0 {
		var rdoc struct {
			Rels []struct {
				ID     string `xml:"Id,attr"`
				Target string `xml:"Target,attr"`
			} `xml:"Relationship"`
		}
		if xml.Unmarshal(raw, &rdoc) == nil {
			for _, r := range rdoc.Rels {
				tgt := path.Join("xl", r.Target)
				if strings.HasPrefix(r.Target, "/") {
					tgt = path.Clean(r.Target[1:])
				}
				rels[r.ID] = tgt
			}
		}
	}
	type sheetInfo struct {
		name string
		part string
	}
	var sheets []sheetInfo
	if raw, err := readPart("xl/workbook.xml"); err == nil && len(raw) > 0 {
		dec := xml.NewDecoder(bytes.NewReader(raw))
		for {
			tok, err := dec.Token()
			if err != nil {
				break
			}
			se, ok := tok.(xml.StartElement)
			if !ok || se.Name.Local != "sheet" {
				continue
			}
			var name, rid string
			for _, a := range se.Attr {
				if a.Name.Local == "name" {
					name = a.Value
				} else if a.Name.Local == "id" && a.Name.Space != "" {
					rid = a.Value
				}
			}
			if part := rels[rid]; part != "" {
				sheets = append(sheets, sheetInfo{name: name, part: part})
			}
		}
	}
	if len(sheets) == 0 {
		return Result{}, errors.New("XLSX 缺少可读的工作表")
	}

	total := len(sheets)
	start, end := pageRange(opt.StartPage, opt.EndPage, total, total)
	if want := strings.TrimSpace(opt.Entry); want != "" {
		found := -1
		for i, sh := range sheets {
			if strings.EqualFold(sh.name, want) {
				found = i + 1
				break
			}
		}
		if found < 0 {
			return Result{}, fmt.Errorf("XLSX 中未找到工作表：%s", want)
		}
		start, end = found, found
	}

	var b strings.Builder
	fmt.Fprintf(&b, "XLSX 共 %d 个工作表（当前显示第 %d–%d 个）\n\n", total, start, end)
	truncated := end < total
	for idx := start; idx <= end; idx++ {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		sh := sheets[idx-1]
		raw, err := readPart(sh.part)
		if err != nil || len(raw) == 0 {
			fmt.Fprintf(&b, "## 工作表 %d：%s\n（无法读取）\n\n", idx, sh.name)
			continue
		}
		rows, rowsCut := parseWorksheetRows(raw, shared, defaultXLSXRows)
		fmt.Fprintf(&b, "## 工作表 %d：%s\n", idx, sh.name)
		if len(rows) == 0 {
			b.WriteString("（空工作表）\n\n")
			continue
		}
		maxCols := 0
		for _, r := range rows {
			if len(r) > maxCols {
				maxCols = len(r)
			}
		}
		if maxCols > 64 {
			maxCols = 64
		}
		for rIdx, r := range rows {
			if b.Len() > opt.MaxChars {
				truncated = true
				break
			}
			cols := make([]string, maxCols)
			for c := 0; c < maxCols; c++ {
				if c < len(r) {
					cols[c] = strings.ReplaceAll(strings.ReplaceAll(r[c], "\n", " "), "|", "\\|")
				}
			}
			b.WriteString("| ")
			b.WriteString(strings.Join(cols, " | "))
			b.WriteString(" |\n")
			if rIdx == 0 {
				seps := make([]string, maxCols)
				for c := range seps {
					seps[c] = "---"
				}
				b.WriteString("| ")
				b.WriteString(strings.Join(seps, " | "))
				b.WriteString(" |\n")
			}
		}
		if rowsCut {
			fmt.Fprintf(&b, "\n[仅显示前 %d 行]\n", defaultXLSXRows)
			truncated = true
		}
		b.WriteByte('\n')
		if b.Len() > opt.MaxChars {
			truncated = true
			break
		}
	}
	text, cut := truncateText(strings.TrimSpace(b.String()), opt.MaxChars)
	return Result{
		Kind:       "xlsx",
		TotalPages: total,
		StartPage:  start,
		EndPage:    end,
		Text:       text,
		Truncated:  truncated || cut,
	}, nil
}

func parseWorksheetRows(raw []byte, shared []string, maxRows int) ([][]string, bool) {
	dec := xml.NewDecoder(bytes.NewReader(raw))
	var rows [][]string
	var cur []string
	var inRow, inCell, inV, inIS, inT bool
	var cellType string
	var cellCol int
	var valBuf strings.Builder
	truncated := false

	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "row":
				if len(rows) >= maxRows {
					truncated = true
					return rows, truncated
				}
				inRow = true
				cur = nil
			case "c":
				if inRow {
					inCell = true
					cellType = ""
					cellCol = len(cur)
					valBuf.Reset()
					for _, a := range t.Attr {
						if a.Name.Local == "t" {
							cellType = a.Value
						} else if a.Name.Local == "r" {
							if col := xlsxColIndex(a.Value); col >= 0 {
								cellCol = col
							}
						}
					}
				}
			case "v":
				if inCell {
					inV = true
				}
			case "is":
				if inCell {
					inIS = true
				}
			case "t":
				if inIS {
					inT = true
				}
			}
		case xml.CharData:
			if inV || inT {
				valBuf.Write(t)
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "v":
				inV = false
			case "t":
				inT = false
			case "is":
				inIS = false
			case "c":
				if inCell {
					inCell = false
					val := valBuf.String()
					switch cellType {
					case "s":
						if idx, err := strconv.Atoi(strings.TrimSpace(val)); err == nil && idx >= 0 && idx < len(shared) {
							val = shared[idx]
						}
					case "b":
						if val == "1" {
							val = "TRUE"
						} else if val == "0" {
							val = "FALSE"
						}
					}
					if cellCol >= 0 && cellCol < 128 {
						for len(cur) <= cellCol {
							cur = append(cur, "")
						}
						cur[cellCol] = strings.TrimSpace(val)
					}
				}
			case "row":
				if inRow {
					inRow = false
					// Trim trailing empty cells.
					for len(cur) > 0 && cur[len(cur)-1] == "" {
						cur = cur[:len(cur)-1]
					}
					if len(cur) > 0 {
						rows = append(rows, cur)
					}
				}
			}
		}
	}
	return rows, truncated
}

func xlsxColIndex(ref string) int {
	col := 0
	found := false
	for i := 0; i < len(ref); i++ {
		ch := ref[i]
		if ch >= 'A' && ch <= 'Z' {
			col = col*26 + int(ch-'A'+1)
			found = true
		} else if ch >= 'a' && ch <= 'z' {
			col = col*26 + int(ch-'a'+1)
			found = true
		} else {
			break
		}
	}
	if !found {
		return -1
	}
	return col - 1
}

func pageRange(start, end, total, defaultSpan int) (int, int) {
	if total <= 0 {
		return 0, 0
	}
	if start < 1 {
		start = 1
	}
	if start > total {
		start = total
	}
	if end < start {
		end = min(total, start+defaultSpan-1)
	}
	if end > total {
		end = total
	}
	return start, end
}
