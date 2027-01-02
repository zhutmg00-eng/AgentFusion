package docread

import (
	"bytes"
	"compress/flate"
	"compress/zlib"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"

	"golang.org/x/text/encoding/simplifiedchinese"
)

const (
	maxPDFStreamBytes = 32 << 20
	maxPDFPages       = 2000
	maxPDFObjDepth    = 24
	maxFormDepth      = 8
)

// extractPDF extracts UTF-8 text from PDF pages in pure Go, supporting classic
// xref tables, PDF 1.5+ xref streams, compressed object streams (ObjStm),
// FlateDecode (including PNG/TIFF predictors), Type0/CIDFont ToUnicode CMaps
// (beginbfchar & beginbfrange for Chinese/CJK PDFs), and Form XObjects.
func extractPDF(ctx context.Context, data []byte, opt Options) (Result, error) {
	doc, err := parsePDF(ctx, data)
	if err != nil {
		return Result{}, err
	}
	total := len(doc.pages)
	if total == 0 {
		return Result{}, errors.New("PDF 中未找到可读页面")
	}
	start, end := pageRange(opt.StartPage, opt.EndPage, total, defaultPDFPages)
	var b strings.Builder
	fmt.Fprintf(&b, "PDF 共 %d 页（当前显示第 %d–%d 页）\n\n", total, start, end)
	truncated := end < total
	lastPage := start - 1
	emptyPages, lossyPages := 0, 0
	for p := start; p <= end; p++ {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		before := doc.droppedRuns()
		pageText := strings.TrimSpace(doc.extractPageText(ctx, doc.pages[p-1]))
		lossy := doc.droppedRuns() > before
		if lossy {
			lossyPages++
		}
		var pageBuf strings.Builder
		fmt.Fprintf(&pageBuf, "## 第 %d 页\n", p)
		if pageText == "" && lossy {
			emptyPages++
			pageBuf.WriteString("（本页文字使用了没有 Unicode 映射的嵌入字体，无法可靠提取，已略去乱码；请用 mode=\"render\" 查看页面图像）\n\n")
		} else if pageText == "" {
			emptyPages++
			pageBuf.WriteString("（本页未提取到可选中文字，可能是扫描件或公式图片；如需查看画面可调用 read_document 并设置 mode=\"render\"）\n\n")
		} else {
			pageBuf.WriteString(pageText)
			pageBuf.WriteString("\n\n")
		}
		if lastPage >= start && b.Len()+pageBuf.Len() > opt.MaxChars {
			truncated = true
			break
		}
		b.WriteString(pageBuf.String())
		lastPage = p
	}
	if lossyPages > 0 {
		fmt.Fprintf(&b, "[提示：%d 页含无法映射到 Unicode 的字体（常见于 XeTeX/LaTeX 课件），这些文字已略去而不是输出乱码。可用 read_document(mode=\"render\") 看页面图像；或用 shell 运行 Python 的 PyMuPDF（pymupdf）提取，它能从嵌入字体恢复更多文字。]\n", lossyPages)
	}
	if lastPage < total {
		fmt.Fprintf(&b, "[已显示第 %d–%d 页（共 %d 页）。继续阅读请指定 start_page=%d, end_page=%d]", start, lastPage, total, lastPage+1, min(total, lastPage+defaultPDFPages))
	} else if emptyPages > 0 {
		fmt.Fprintf(&b, "[提示：有 %d 页缺少可选中文字；对公式/图表/扫描页可调用 read_document(path=..., mode=\"render\", start_page=..., end_page=...) 渲染页面图像查看]", emptyPages)
	}
	text, cut := truncateText(strings.TrimSpace(b.String()), opt.MaxChars)
	return Result{
		Kind:           "pdf",
		TotalPages:     total,
		StartPage:      start,
		EndPage:        max(start, lastPage),
		Text:           text,
		Truncated:      truncated || cut || lastPage < total,
		EmptyTextPages: emptyPages,
	}, nil
}

// --- PDF object representation ---

type pdfRef struct{ num, gen int }
type pdfName string
type pdfDict map[string]any
type pdfStream struct {
	dict pdfDict
	raw  []byte
}
type pdfXrefEntry struct {
	kind   int // 1 = offset, 2 = compressed in objstm
	offset int64
	index  int
}
type pdfPage struct {
	dict      pdfDict
	resources pdfDict
}
type pdfDoc struct {
	data      []byte
	xref      map[int]pdfXrefEntry
	trailer   pdfDict
	cache     map[int]any
	objStm    map[int]map[int]any
	fontCache map[string]*pdfFont
	pages     []pdfPage
}

func parsePDF(ctx context.Context, data []byte) (*pdfDoc, error) {
	hdr := bytes.Index(data[:min(len(data), 1024)], []byte("%PDF-"))
	if hdr < 0 {
		return nil, errors.New("不是有效的 PDF 文件")
	}
	if hdr > 0 {
		data = data[hdr:]
	}
	d := &pdfDoc{
		data:      data,
		xref:      map[int]pdfXrefEntry{},
		cache:     map[int]any{},
		objStm:    map[int]map[int]any{},
		fontCache: map[string]*pdfFont{},
	}
	if err := d.loadXRef(ctx); err != nil || len(d.xref) == 0 {
		d.scanObjectsFallback()
	}
	if d.trailer != nil && d.trailer["Encrypt"] != nil {
		return nil, ErrPDFEncrypted
	}
	d.collectPages(ctx)
	return d, nil
}

func (d *pdfDoc) loadXRef(ctx context.Context) error {
	tailStart := max(0, len(d.data)-2048)
	idx := bytes.LastIndex(d.data[tailStart:], []byte("startxref"))
	if idx < 0 {
		return errors.New("missing startxref")
	}
	pos := tailStart + idx + len("startxref")
	lx := newPDFLexer(d.data, pos)
	offTok, ok := lx.nextToken()
	if !ok {
		return errors.New("invalid startxref")
	}
	off, ok := asInt(offTok)
	if !ok || off < 0 || int(off) >= len(d.data) {
		return errors.New("startxref out of range")
	}
	visited := map[int64]bool{}
	return d.readXRefAt(ctx, int64(off), visited)
}

func (d *pdfDoc) readXRefAt(ctx context.Context, offset int64, visited map[int64]bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if offset < 0 || int(offset) >= len(d.data) || visited[offset] || len(visited) > 32 {
		return nil
	}
	visited[offset] = true
	lx := newPDFLexer(d.data, int(offset))
	lx.skipWS()
	if bytes.HasPrefix(d.data[lx.pos:], []byte("xref")) {
		lx.pos += 4
		for {
			lx.skipWS()
			if bytes.HasPrefix(d.data[lx.pos:], []byte("trailer")) {
				lx.pos += 7
				break
			}
			firstTok, ok1 := lx.nextToken()
			countTok, ok2 := lx.nextToken()
			firstNum, i1 := asInt(firstTok)
			count, i2 := asInt(countTok)
			if !ok1 || !ok2 || !i1 || !i2 || count < 0 || count > 2_000_000 {
				break
			}
			for i := 0; i < count; i++ {
				offT, okA := lx.nextToken()
				_, okB := lx.nextToken()
				flagT, okC := lx.nextToken()
				if !okA || !okB || !okC {
					break
				}
				offVal, _ := asInt(offT)
				if flagS, ok := flagT.(string); ok && flagS == "n" {
					objNum := firstNum + i
					if _, exists := d.xref[objNum]; !exists && offVal > 0 {
						d.xref[objNum] = pdfXrefEntry{kind: 1, offset: int64(offVal)}
					}
				}
			}
		}
		trObj := lx.parseValue(0)
		tr, _ := trObj.(pdfDict)
		if tr != nil {
			if d.trailer == nil {
				d.trailer = tr
			}
			if xrefStm, ok := asInt(tr["XRefStm"]); ok && xrefStm > 0 {
				_ = d.readXRefAt(ctx, int64(xrefStm), visited)
			}
			if prev, ok := asInt(tr["Prev"]); ok && prev > 0 {
				_ = d.readXRefAt(ctx, int64(prev), visited)
			}
		}
		return nil
	}

	// PDF 1.5+ Cross-Reference Stream: indirect object N G obj << /Type /XRef ... >> stream ...
	_, _, val, ok := lx.parseIndirectObject()
	if !ok {
		return errors.New("invalid xref stream object")
	}
	stm, ok := val.(pdfStream)
	if !ok {
		return errors.New("expected xref stream")
	}
	if d.trailer == nil {
		d.trailer = stm.dict
	}
	raw, err := d.decodeStream(stm)
	if err != nil {
		return err
	}
	wArr, _ := stm.dict["W"].([]any)
	if len(wArr) != 3 {
		return errors.New("invalid xref W array")
	}
	w0, _ := asInt(wArr[0])
	w1, _ := asInt(wArr[1])
	w2, _ := asInt(wArr[2])
	stride := w0 + w1 + w2
	if stride <= 0 || stride > 32 {
		return errors.New("invalid xref W stride")
	}
	size, _ := asInt(stm.dict["Size"])
	var ranges [][2]int
	if idxArr, ok := stm.dict["Index"].([]any); ok && len(idxArr) >= 2 {
		for i := 0; i+1 < len(idxArr); i += 2 {
			st, _ := asInt(idxArr[i])
			cnt, _ := asInt(idxArr[i+1])
			ranges = append(ranges, [2]int{st, cnt})
		}
	} else if size > 0 {
		ranges = append(ranges, [2]int{0, size})
	}
	cursor := 0
	readField := func(w int) int64 {
		var v int64
		for i := 0; i < w && cursor < len(raw); i++ {
			v = (v << 8) | int64(raw[cursor])
			cursor++
		}
		return v
	}
	for _, rg := range ranges {
		for i := 0; i < rg[1] && cursor+stride <= len(raw); i++ {
			typ := int64(1)
			if w0 > 0 {
				typ = readField(w0)
			}
			f2 := readField(w1)
			f3 := readField(w2)
			objNum := rg[0] + i
			if _, exists := d.xref[objNum]; exists {
				continue
			}
			switch typ {
			case 1:
				if f2 > 0 {
					d.xref[objNum] = pdfXrefEntry{kind: 1, offset: f2}
				}
			case 2:
				d.xref[objNum] = pdfXrefEntry{kind: 2, offset: f2, index: int(f3)}
			}
		}
	}
	if prev, ok := asInt(stm.dict["Prev"]); ok && prev > 0 {
		_ = d.readXRefAt(ctx, int64(prev), visited)
	}
	return nil
}

var objHeaderRe = regexp.MustCompile(`(?m)(?:^|[\r\n])\s*(\d+)\s+(\d+)\s+obj\b`)

func (d *pdfDoc) scanObjectsFallback() {
	matches := objHeaderRe.FindAllSubmatchIndex(d.data, -1)
	for _, m := range matches {
		num, err := strconv.Atoi(string(d.data[m[2]:m[3]]))
		if err != nil {
			continue
		}
		d.xref[num] = pdfXrefEntry{kind: 1, offset: int64(m[2])}
	}
	if d.trailer == nil {
		if idx := bytes.LastIndex(d.data, []byte("trailer")); idx >= 0 {
			lx := newPDFLexer(d.data, idx+len("trailer"))
			if tr, ok := lx.parseValue(0).(pdfDict); ok {
				d.trailer = tr
			}
		}
	}
}

func (d *pdfDoc) resolve(v any) any {
	return d.resolveDepth(v, 0)
}

func (d *pdfDoc) resolveDepth(v any, depth int) any {
	if depth > maxPDFObjDepth {
		return nil
	}
	ref, ok := v.(pdfRef)
	if !ok {
		return v
	}
	if cached, hit := d.cache[ref.num]; hit {
		return cached
	}
	entry, ok := d.xref[ref.num]
	if !ok {
		return nil
	}
	var val any
	switch entry.kind {
	case 1:
		if entry.offset < 0 || int(entry.offset) >= len(d.data) {
			return nil
		}
		lx := newPDFLexer(d.data, int(entry.offset))
		_, _, parsed, ok := lx.parseIndirectObject()
		if !ok {
			return nil
		}
		val = parsed
	case 2:
		stmNum := int(entry.offset)
		objs := d.loadObjStm(stmNum, depth+1)
		val = objs[ref.num]
	}
	d.cache[ref.num] = val
	return val
}

func (d *pdfDoc) loadObjStm(stmNum, depth int) map[int]any {
	if cached, ok := d.objStm[stmNum]; ok {
		return cached
	}
	out := map[int]any{}
	d.objStm[stmNum] = out
	rawObj := d.resolveDepth(pdfRef{num: stmNum}, depth+1)
	stm, ok := rawObj.(pdfStream)
	if !ok {
		return out
	}
	data, err := d.decodeStream(stm)
	if err != nil {
		return out
	}
	n, _ := asInt(stm.dict["N"])
	first, _ := asInt(stm.dict["First"])
	if n <= 0 || first < 0 || first > len(data) || n > 100_000 {
		return out
	}
	lx := newPDFLexer(data, 0)
	type pair struct{ num, off int }
	pairs := make([]pair, 0, n)
	for i := 0; i < n; i++ {
		nt, ok1 := lx.nextToken()
		ot, ok2 := lx.nextToken()
		num, i1 := asInt(nt)
		off, i2 := asInt(ot)
		if !ok1 || !ok2 || !i1 || !i2 {
			break
		}
		pairs = append(pairs, pair{num, off})
	}
	for _, p := range pairs {
		pos := first + p.off
		if pos < first || pos >= len(data) {
			continue
		}
		olx := newPDFLexer(data, pos)
		out[p.num] = olx.parseValue(0)
	}
	return out
}

func (d *pdfDoc) dictOf(v any) pdfDict {
	switch x := d.resolve(v).(type) {
	case pdfDict:
		return x
	case pdfStream:
		return x.dict
	}
	return nil
}

func (d *pdfDoc) collectPages(ctx context.Context) {
	var root pdfDict
	if d.trailer != nil {
		root = d.dictOf(d.trailer["Root"])
	}
	if root == nil {
		// Fallback: locate /Type /Catalog directly.
		for num := range d.xref {
			if dt := d.dictOf(pdfRef{num: num}); dt != nil && nameOf(dt["Type"]) == "Catalog" {
				root = dt
				break
			}
		}
	}
	if root == nil {
		return
	}
	pagesRoot := d.dictOf(root["Pages"])
	if pagesRoot == nil {
		return
	}
	seen := map[int]bool{}
	var walk func(node any, inheritedRes pdfDict, depth int)
	walk = func(node any, inheritedRes pdfDict, depth int) {
		if ctx.Err() != nil || depth > 40 || len(d.pages) >= maxPDFPages {
			return
		}
		if ref, ok := node.(pdfRef); ok {
			if seen[ref.num] {
				return
			}
			seen[ref.num] = true
		}
		dt := d.dictOf(node)
		if dt == nil {
			return
		}
		res := inheritedRes
		if own := d.dictOf(dt["Resources"]); own != nil {
			res = mergeDict(inheritedRes, own)
		}
		typ := nameOf(dt["Type"])
		if typ == "Page" || (typ == "" && dt["Kids"] == nil && dt["Contents"] != nil) {
			d.pages = append(d.pages, pdfPage{dict: dt, resources: res})
			return
		}
		if kids, ok := d.resolve(dt["Kids"]).([]any); ok {
			for _, k := range kids {
				walk(k, res, depth+1)
			}
		}
	}
	walk(root["Pages"], nil, 0)
}

func mergeDict(base, top pdfDict) pdfDict {
	if base == nil {
		return top
	}
	out := pdfDict{}
	for k, v := range base {
		out[k] = v
	}
	for k, v := range top {
		out[k] = v
	}
	return out
}

// --- Stream Decoding ---

func (d *pdfDoc) decodeStream(s pdfStream) ([]byte, error) {
	data := s.raw
	filterVal := d.resolve(s.dict["Filter"])
	if filterVal == nil {
		return data, nil
	}
	var filters []string
	switch f := filterVal.(type) {
	case pdfName:
		filters = []string{string(f)}
	case []any:
		for _, item := range f {
			if n := nameOf(d.resolve(item)); n != "" {
				filters = append(filters, n)
			}
		}
	}
	parmsVal := d.resolve(s.dict["DecodeParms"])
	var parmsList []pdfDict
	switch p := parmsVal.(type) {
	case pdfDict:
		parmsList = []pdfDict{p}
	case []any:
		for _, item := range p {
			parmsList = append(parmsList, d.dictOf(item))
		}
	}
	var err error
	for i, f := range filters {
		var parm pdfDict
		if i < len(parmsList) {
			parm = parmsList[i]
		}
		switch f {
		case "FlateDecode", "Fl":
			data, err = inflatePDF(data)
			if err != nil {
				return nil, err
			}
			if parm != nil {
				data = applyPredictor(data, parm)
			}
		case "ASCIIHexDecode", "AHx":
			data = decodeASCIIHex(data)
		case "ASCII85Decode", "A85":
			data = decodeASCII85(data)
		default:
			return nil, fmt.Errorf("不支持的 PDF 压缩滤镜：%s", f)
		}
	}
	return data, nil
}

func inflatePDF(raw []byte) ([]byte, error) {
	trimmed := bytes.TrimLeft(raw, "\r\n")
	zr, err := zlib.NewReader(bytes.NewReader(trimmed))
	if err == nil {
		defer zr.Close()
		out, rerr := io.ReadAll(io.LimitReader(zr, maxPDFStreamBytes+1))
		if rerr == nil || (errors.Is(rerr, io.ErrUnexpectedEOF) && len(out) > 0) {
			if len(out) > maxPDFStreamBytes {
				return nil, errors.New("PDF 流解压超过大小限制")
			}
			return out, nil
		}
	}
	// Fallback: raw deflate stream (skip 2-byte zlib header if present).
	body := trimmed
	if len(body) > 2 && (body[0]&0x0f) == 8 {
		body = body[2:]
	}
	fr := flate.NewReader(bytes.NewReader(body))
	defer fr.Close()
	out, rerr := io.ReadAll(io.LimitReader(fr, maxPDFStreamBytes+1))
	if rerr != nil && len(out) == 0 {
		return nil, rerr
	}
	if len(out) > maxPDFStreamBytes {
		return nil, errors.New("PDF 流解压超过大小限制")
	}
	return out, nil
}

func applyPredictor(data []byte, parm pdfDict) []byte {
	pred, _ := asInt(parm["Predictor"])
	if pred <= 1 {
		return data
	}
	cols, ok := asInt(parm["Columns"])
	if !ok || cols <= 0 {
		cols = 1
	}
	colors, ok := asInt(parm["Colors"])
	if !ok || colors <= 0 {
		colors = 1
	}
	bpc, ok := asInt(parm["BitsPerComponent"])
	if !ok || bpc <= 0 {
		bpc = 8
	}
	bpp := max(1, (colors*bpc+7)/8)
	rowBytes := (cols*colors*bpc + 7) / 8
	if rowBytes <= 0 {
		return data
	}
	if pred == 2 {
		// TIFF Predictor 2 (8-bit horizontal differencing)
		if bpc != 8 {
			return data
		}
		out := append([]byte(nil), data...)
		for off := 0; off+rowBytes <= len(out); off += rowBytes {
			for i := bpp; i < rowBytes; i++ {
				out[off+i] += out[off+i-bpp]
			}
		}
		return out
	}
	if pred >= 10 && pred <= 15 {
		stride := rowBytes + 1
		if stride <= 1 || len(data) < stride {
			return data
		}
		rows := len(data) / stride
		out := make([]byte, 0, rows*rowBytes)
		prev := make([]byte, rowBytes)
		cur := make([]byte, rowBytes)
		for r := 0; r < rows; r++ {
			base := r * stride
			filter := data[base]
			src := data[base+1 : base+stride]
			for i := 0; i < rowBytes; i++ {
				var left, up, upLeft byte
				if i >= bpp {
					left = cur[i-bpp]
					upLeft = prev[i-bpp]
				}
				up = prev[i]
				switch filter {
				case 0:
					cur[i] = src[i]
				case 1:
					cur[i] = src[i] + left
				case 2:
					cur[i] = src[i] + up
				case 3:
					cur[i] = src[i] + byte((int(left)+int(up))/2)
				case 4:
					cur[i] = src[i] + paeth(left, up, upLeft)
				default:
					cur[i] = src[i]
				}
			}
			out = append(out, cur...)
			copy(prev, cur)
		}
		return out
	}
	return data
}

func paeth(a, b, c byte) byte {
	p := int(a) + int(b) - int(c)
	pa := p - int(a)
	if pa < 0 {
		pa = -pa
	}
	pb := p - int(b)
	if pb < 0 {
		pb = -pb
	}
	pc := p - int(c)
	if pc < 0 {
		pc = -pc
	}
	if pa <= pb && pa <= pc {
		return a
	}
	if pb <= pc {
		return b
	}
	return c
}

func decodeASCIIHex(raw []byte) []byte {
	var clean []byte
	for _, b := range raw {
		if b == '>' {
			break
		}
		if (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F') {
			clean = append(clean, b)
		}
	}
	if len(clean)%2 == 1 {
		clean = append(clean, '0')
	}
	out := make([]byte, len(clean)/2)
	_, _ = hex.Decode(out, clean)
	return out
}

func decodeASCII85(raw []byte) []byte {
	var out []byte
	var tuple uint32
	count := 0
	for i := 0; i < len(raw); i++ {
		b := raw[i]
		if b == '~' {
			break
		}
		if isPDFWS(b) {
			continue
		}
		if b == 'z' && count == 0 {
			out = append(out, 0, 0, 0, 0)
			continue
		}
		if b < '!' || b > 'u' {
			continue
		}
		tuple = tuple*85 + uint32(b-'!')
		count++
		if count == 5 {
			var buf [4]byte
			binary.BigEndian.PutUint32(buf[:], tuple)
			out = append(out, buf[:]...)
			tuple, count = 0, 0
		}
	}
	if count > 1 {
		for i := count; i < 5; i++ {
			tuple = tuple*85 + 84
		}
		var buf [4]byte
		binary.BigEndian.PutUint32(buf[:], tuple)
		out = append(out, buf[:count-1]...)
	}
	return out
}

// --- Fonts & ToUnicode CMap ---

type pdfFont struct {
	isType0  bool
	encoding string
	diff     map[byte]string
	codeLens []int // sorted distinct byte lengths from codespacerange
	cmap     map[uint32]string
	hasCMap  bool
	gbkEnc   bool
	utf16Enc bool
	// glyphMap recovers Unicode for Type0 fonts without ToUnicode from the
	// embedded font's cmap (pdf_fontcmap.go).
	glyphMap map[uint32]rune
	// dropped counts text runs that could not be mapped to Unicode and were
	// left out instead of emitted as mojibake.
	dropped int
}

func (d *pdfDoc) loadFont(res pdfDict, name string) *pdfFont {
	if res == nil {
		return &pdfFont{}
	}
	fonts := d.dictOf(res["Font"])
	if fonts == nil {
		return &pdfFont{}
	}
	refVal := fonts[name]
	cacheKey := ""
	if r, ok := refVal.(pdfRef); ok {
		cacheKey = strconv.Itoa(r.num)
		if cached, ok := d.fontCache[cacheKey]; ok {
			return cached
		}
	}
	fd := d.dictOf(refVal)
	f := &pdfFont{cmap: map[uint32]string{}}
	if fd != nil {
		sub := nameOf(fd["Subtype"])
		f.isType0 = sub == "Type0"
		switch enc := d.resolve(fd["Encoding"]).(type) {
		case pdfName:
			f.encoding = string(enc)
		case pdfDict:
			f.encoding = nameOf(enc["BaseEncoding"])
			if diffs, ok := d.resolve(enc["Differences"]).([]any); ok {
				f.diff = parseDifferences(diffs)
			}
		}
		encLow := strings.ToLower(f.encoding)
		if strings.Contains(encLow, "gb") || strings.Contains(encLow, "euc") {
			f.gbkEnc = true
		}
		if strings.Contains(encLow, "ucs2") || strings.Contains(encLow, "utf16") {
			f.utf16Enc = true
		}
		if tu := d.resolve(fd["ToUnicode"]); tu != nil {
			if stm, ok := tu.(pdfStream); ok {
				if raw, err := d.decodeStream(stm); err == nil {
					f.parseToUnicode(raw)
				}
			}
		}
		if f.isType0 && !f.hasCMap && !f.gbkEnc && !f.utf16Enc {
			identity := strings.HasPrefix(f.encoding, "Identity-")
			if o := d.adobeCollection(fd); !(identity && o != "" && f.useCollectionMap(o)) {
				d.loadEmbeddedCMap(f, fd)
			}
		}
	}
	if cacheKey != "" {
		d.fontCache[cacheKey] = f
	}
	return f
}

func (f *pdfFont) parseToUnicode(raw []byte) {
	lx := newPDFLexer(raw, 0)
	lenSet := map[int]bool{}
	var toks []any
	for {
		tok, ok := lx.nextToken()
		if !ok {
			break
		}
		toks = append(toks, tok)
	}
	for i := 0; i < len(toks); i++ {
		kw, ok := toks[i].(string)
		if !ok {
			continue
		}
		switch kw {
		case "begincodespacerange":
			for i++; i < len(toks); i++ {
				if s, ok := toks[i].(string); ok && s == "endcodespacerange" {
					break
				}
				lo, ok1 := toks[i].([]byte)
				if !ok1 || i+1 >= len(toks) {
					continue
				}
				i++
				if _, ok2 := toks[i].([]byte); ok2 && len(lo) >= 1 && len(lo) <= 4 {
					lenSet[len(lo)] = true
				}
			}
		case "beginbfchar":
			for i++; i < len(toks); i++ {
				if s, ok := toks[i].(string); ok && s == "endbfchar" {
					break
				}
				src, ok1 := toks[i].([]byte)
				if !ok1 || i+1 >= len(toks) {
					continue
				}
				i++
				dst, ok2 := toks[i].([]byte)
				if !ok2 || len(src) == 0 || len(src) > 4 {
					continue
				}
				lenSet[len(src)] = true
				f.cmap[cmapKey(src)] = decodeUTF16BE(dst)
				f.hasCMap = true
			}
		case "beginbfrange":
			for i++; i < len(toks); i++ {
				if s, ok := toks[i].(string); ok && s == "endbfrange" {
					break
				}
				lo, ok1 := toks[i].([]byte)
				if !ok1 || i+2 >= len(toks) {
					continue
				}
				hi, ok2 := toks[i+1].([]byte)
				if !ok2 || len(lo) == 0 || len(lo) != len(hi) || len(lo) > 4 {
					continue
				}
				i += 2
				loVal, hiVal := bytesToUint32(lo), bytesToUint32(hi)
				if hiVal < loVal || hiVal-loVal > 65535 {
					continue
				}
				lenSet[len(lo)] = true
				if arrStart, ok := toks[i].(string); ok && arrStart == "[" {
					code := loVal
					for i++; i < len(toks); i++ {
						if s, ok := toks[i].(string); ok && s == "]" {
							break
						}
						if dst, ok := toks[i].([]byte); ok && code <= hiVal {
							f.cmap[cmapKeyVal(len(lo), code)] = decodeUTF16BE(dst)
							f.hasCMap = true
							code++
						}
					}
				} else if dst, ok := toks[i].([]byte); ok && len(dst) >= 2 {
					cur := append([]byte(nil), dst...)
					for code := loVal; code <= hiVal; code++ {
						f.cmap[cmapKeyVal(len(lo), code)] = decodeUTF16BE(cur)
						f.hasCMap = true
						incBigEndian(cur)
					}
				}
			}
		}
	}
	for l := range lenSet {
		f.codeLens = append(f.codeLens, l)
	}
	sort.Ints(f.codeLens)
}

func cmapKey(b []byte) uint32           { return cmapKeyVal(len(b), bytesToUint32(b)) }
func cmapKeyVal(n int, v uint32) uint32 { return (uint32(n) << 24) | (v & 0x00ffffff) }
func bytesToUint32(b []byte) uint32 {
	var v uint32
	for _, c := range b {
		v = (v << 8) | uint32(c)
	}
	return v
}
func incBigEndian(b []byte) {
	for i := len(b) - 1; i >= 0; i-- {
		b[i]++
		if b[i] != 0 {
			break
		}
	}
}
func decodeUTF16BE(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	if len(b) == 1 {
		return string(rune(b[0]))
	}
	if len(b)%2 == 1 {
		b = append([]byte{0}, b...)
	}
	u := make([]uint16, len(b)/2)
	for i := range u {
		u[i] = binary.BigEndian.Uint16(b[i*2:])
	}
	return string(utf16.Decode(u))
}

func (f *pdfFont) decode(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	if f.hasCMap {
		lens := f.codeLens
		if len(lens) == 0 {
			if f.isType0 {
				lens = []int{2, 1}
			} else {
				lens = []int{1, 2}
			}
		}
		var b strings.Builder
		for i := 0; i < len(raw); {
			matched := false
			// Try longest matching code length first for variable-length CMaps,
			// or 2-byte first for Type0 fonts.
			for k := len(lens) - 1; k >= 0; k-- {
				n := lens[k]
				if i+n > len(raw) {
					continue
				}
				if s, ok := f.cmap[cmapKey(raw[i:i+n])]; ok {
					b.WriteString(s)
					i += n
					matched = true
					break
				}
			}
			if !matched {
				step := 1
				if f.isType0 && len(lens) == 1 && lens[0] == 2 && i+2 <= len(raw) {
					step = 2
				}
				if step == 1 && raw[i] >= 0x20 && raw[i] < 0x7f {
					b.WriteByte(raw[i])
				}
				i += step
			}
		}
		return b.String()
	}
	if f.utf16Enc {
		return decodeUTF16BE(raw)
	}
	if f.gbkEnc {
		if s, err := simplifiedchinese.GB18030.NewDecoder().String(string(raw)); err == nil {
			return s
		}
	}
	if f.isType0 && len(f.glyphMap) > 0 {
		var b strings.Builder
		miss := 0
		for i := 0; i+1 < len(raw); i += 2 {
			if r, ok := f.glyphMap[uint32(raw[i])<<8|uint32(raw[i+1])]; ok {
				b.WriteRune(r)
			} else {
				miss++
			}
		}
		if miss > 0 {
			f.dropped++
		}
		return b.String()
	}
	if f.isType0 {
		// Identity-H fallback when font omitted ToUnicode but used direct
		// Unicode BMP codes. Only accept it when it reads like real text;
		// otherwise the codes are glyph ids and decoding them yields mojibake.
		if len(raw)%2 == 0 {
			if s := decodeUTF16BE(raw); plausibleText(s) {
				return s
			}
		}
		f.dropped++
		return ""
	}
	if len(f.diff) > 0 {
		var b strings.Builder
		for _, c := range raw {
			if g, ok := f.diff[c]; ok {
				b.WriteString(g)
			} else {
				b.WriteRune(decodeSingleByte(c, f.encoding))
			}
		}
		return b.String()
	}
	var b strings.Builder
	for _, c := range raw {
		b.WriteRune(decodeSingleByte(c, f.encoding))
	}
	return b.String()
}

func decodeSingleByte(c byte, enc string) rune {
	if c >= 0x20 && c < 0x7f {
		return rune(c)
	}
	if strings.EqualFold(enc, "MacRomanEncoding") {
		if r := macRomanHigh[c]; r != 0 {
			return r
		}
	}
	if r := winAnsiHigh[c]; r != 0 {
		return r
	}
	if c >= 0xa0 {
		return rune(c)
	}
	return ' '
}

var winAnsiHigh = map[byte]rune{
	0x80: '€', 0x82: '‚', 0x83: 'ƒ', 0x84: '„', 0x85: '…', 0x86: '†', 0x87: '‡',
	0x88: 'ˆ', 0x89: '‰', 0x8a: 'Š', 0x8b: '‹', 0x8c: 'Œ', 0x8e: 'Ž',
	0x91: '‘', 0x92: '’', 0x93: '“', 0x94: '”', 0x95: '•', 0x96: '–', 0x97: '—',
	0x98: '˜', 0x99: '™', 0x9a: 'š', 0x9b: '›', 0x9c: 'œ', 0x9e: 'ž', 0x9f: 'Ÿ',
}

var macRomanHigh = map[byte]rune{
	0xa5: '•', 0xc9: '…', 0xd0: '–', 0xd1: '—', 0xd2: '“', 0xd3: '”', 0xd4: '‘', 0xd5: '’',
}

func parseDifferences(arr []any) map[byte]string {
	out := map[byte]string{}
	code := 0
	for _, item := range arr {
		if n, ok := asInt(item); ok {
			code = n
			continue
		}
		if g := nameOf(item); g != "" {
			if code >= 0 && code <= 255 {
				if s := glyphToText(g); s != "" {
					out[byte(code)] = s
				}
			}
			code++
		}
	}
	return out
}

func glyphToText(g string) string {
	if s, ok := commonGlyphs[g]; ok {
		return s
	}
	if strings.HasPrefix(g, "uni") && len(g) >= 7 {
		if v, err := strconv.ParseUint(g[3:7], 16, 32); err == nil {
			return string(rune(v))
		}
	}
	if len(g) == 1 {
		return g
	}
	return ""
}

var commonGlyphs = map[string]string{
	"space": " ", "exclam": "!", "quotedbl": "\"", "numbersign": "#", "dollar": "$",
	"percent": "%", "ampersand": "&", "quotesingle": "'", "parenleft": "(", "parenright": ")",
	"asterisk": "*", "plus": "+", "comma": ",", "hyphen": "-", "minus": "-", "period": ".",
	"slash": "/", "zero": "0", "one": "1", "two": "2", "three": "3", "four": "4",
	"five": "5", "six": "6", "seven": "7", "eight": "8", "nine": "9", "colon": ":",
	"semicolon": ";", "less": "<", "equal": "=", "greater": ">", "question": "?", "at": "@",
	"bracketleft": "[", "backslash": "\\", "bracketright": "]", "asciicircum": "^",
	"underscore": "_", "grave": "`", "braceleft": "{", "bar": "|", "braceright": "}",
	"asciitilde": "~", "bullet": "•", "endash": "–", "emdash": "—", "ellipsis": "…",
	"quoteleft": "‘", "quoteright": "’", "quotedblleft": "“", "quotedblright": "”",
	"fi": "fi", "fl": "fl", "ff": "ff", "ffi": "ffi", "ffl": "ffl", "multiply": "×", "divide": "÷",
	"plusminus": "±", "lessequal": "≤", "greaterequal": "≥", "notequal": "≠", "approxequal": "≈",
	"summation": "∑", "integral": "∫", "infinity": "∞", "mu": "μ", "sigma": "σ", "alpha": "α",
	"beta": "β", "gamma": "γ", "delta": "δ", "chi": "χ", "lambda": "λ", "pi": "π",
}

// --- Content Stream Text Extraction ---

func (d *pdfDoc) extractPageText(ctx context.Context, page pdfPage) string {
	var streams [][]byte
	switch c := d.resolve(page.dict["Contents"]).(type) {
	case pdfStream:
		if raw, err := d.decodeStream(c); err == nil {
			streams = append(streams, raw)
		}
	case []any:
		for _, item := range c {
			if stm, ok := d.resolve(item).(pdfStream); ok {
				if raw, err := d.decodeStream(stm); err == nil {
					streams = append(streams, raw)
				}
			}
		}
	}
	if len(streams) == 0 {
		return ""
	}
	combined := bytes.Join(streams, []byte{'\n'})
	var out strings.Builder
	d.runContentStream(ctx, combined, page.resources, &out, 0)
	return normalizeExtractedText(out.String())
}

func (d *pdfDoc) runContentStream(ctx context.Context, content []byte, res pdfDict, out *strings.Builder, depth int) {
	if ctx.Err() != nil || depth > maxFormDepth || len(content) == 0 {
		return
	}
	lx := newPDFLexer(content, 0)
	var operands []any
	var curFont *pdfFont
	fontSize := 12.0
	var lastX, lastY float64
	hasPos := false
	inText := false

	emitText := func(raw []byte) {
		if curFont == nil {
			curFont = &pdfFont{}
		}
		txt := curFont.decode(raw)
		if txt == "" {
			return
		}
		out.WriteString(txt)
	}
	newline := func() {
		if out.Len() > 0 && !strings.HasSuffix(out.String(), "\n") {
			out.WriteByte('\n')
		}
	}
	moveTo := func(x, y float64) {
		if hasPos {
			dy := math.Abs(y - lastY)
			if dy > max(2.0, fontSize*0.35) {
				newline()
			} else if x-lastX > max(2.0, fontSize*0.25) {
				if out.Len() > 0 && !strings.HasSuffix(out.String(), " ") && !strings.HasSuffix(out.String(), "\n") {
					out.WriteByte(' ')
				}
			}
		}
		lastX, lastY = x, y
		hasPos = true
	}

	for {
		if ctx.Err() != nil {
			return
		}
		tok, ok := lx.nextContentToken()
		if !ok {
			break
		}
		op, isOp := tok.(pdfOp)
		if !isOp {
			operands = append(operands, tok)
			if len(operands) > 4096 {
				operands = operands[len(operands)-256:]
			}
			continue
		}
		switch string(op) {
		case "BT":
			inText = true
		case "ET":
			if inText {
				newline()
			}
			inText = false
		case "Tf":
			if len(operands) >= 2 {
				fname := nameOf(operands[len(operands)-2])
				if sz, ok := asFloat(operands[len(operands)-1]); ok && sz > 0 {
					fontSize = sz
				}
				curFont = d.loadFont(res, fname)
			}
		case "Tm":
			if len(operands) >= 6 {
				x, _ := asFloat(operands[len(operands)-2])
				y, _ := asFloat(operands[len(operands)-1])
				moveTo(x, y)
			}
		case "Td", "TD":
			if len(operands) >= 2 {
				tx, _ := asFloat(operands[len(operands)-2])
				ty, _ := asFloat(operands[len(operands)-1])
				if !hasPos {
					lastX, lastY, hasPos = tx, ty, true
				} else {
					moveTo(lastX+tx, lastY+ty)
				}
			}
		case "T*":
			newline()
		case "Tj":
			if len(operands) >= 1 {
				if raw, ok := operands[len(operands)-1].([]byte); ok {
					emitText(raw)
				}
			}
		case "'":
			newline()
			if len(operands) >= 1 {
				if raw, ok := operands[len(operands)-1].([]byte); ok {
					emitText(raw)
				}
			}
		case "\"":
			newline()
			if len(operands) >= 1 {
				if raw, ok := operands[len(operands)-1].([]byte); ok {
					emitText(raw)
				}
			}
		case "TJ":
			if len(operands) >= 1 {
				if arr, ok := operands[len(operands)-1].([]any); ok {
					for _, elem := range arr {
						switch v := elem.(type) {
						case []byte:
							emitText(v)
						case float64:
							if v < -180 && out.Len() > 0 && !strings.HasSuffix(out.String(), " ") && !strings.HasSuffix(out.String(), "\n") {
								out.WriteByte(' ')
							}
						case int:
							if v < -180 && out.Len() > 0 && !strings.HasSuffix(out.String(), " ") && !strings.HasSuffix(out.String(), "\n") {
								out.WriteByte(' ')
							}
						}
					}
				}
			}
		case "Do":
			if len(operands) >= 1 && res != nil {
				xname := nameOf(operands[len(operands)-1])
				if xobjs := d.dictOf(res["XObject"]); xobjs != nil {
					if stm, ok := d.resolve(xobjs[xname]).(pdfStream); ok && nameOf(stm.dict["Subtype"]) == "Form" {
						if raw, err := d.decodeStream(stm); err == nil {
							subRes := res
							if own := d.dictOf(stm.dict["Resources"]); own != nil {
								subRes = mergeDict(res, own)
							}
							d.runContentStream(ctx, raw, subRes, out, depth+1)
						}
					}
				}
			}
		}
		operands = operands[:0]
	}
}

func normalizeExtractedText(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	rawLines := strings.Split(s, "\n")
	var out []string
	blankRun := 0
	for _, line := range rawLines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			blankRun++
			if blankRun <= 1 && len(out) > 0 {
				out = append(out, "")
			}
			continue
		}
		blankRun = 0
		out = append(out, trimmed)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// --- Lexer & Parser ---

type pdfOp string

type pdfLexer struct {
	data []byte
	pos  int
}

func newPDFLexer(data []byte, pos int) *pdfLexer { return &pdfLexer{data: data, pos: pos} }

func isPDFWS(b byte) bool {
	return b == 0 || b == '\t' || b == '\n' || b == '\f' || b == '\r' || b == ' '
}
func isPDFDelim(b byte) bool {
	return b == '(' || b == ')' || b == '<' || b == '>' || b == '[' || b == ']' || b == '{' || b == '}' || b == '/' || b == '%'
}

func (l *pdfLexer) skipWS() {
	for l.pos < len(l.data) {
		b := l.data[l.pos]
		if isPDFWS(b) {
			l.pos++
			continue
		}
		if b == '%' {
			for l.pos < len(l.data) && l.data[l.pos] != '\n' && l.data[l.pos] != '\r' {
				l.pos++
			}
			continue
		}
		break
	}
}

func (l *pdfLexer) nextToken() (any, bool) {
	l.skipWS()
	if l.pos >= len(l.data) {
		return nil, false
	}
	b := l.data[l.pos]
	switch b {
	case '(':
		return l.readLiteralString(), true
	case '<':
		if l.pos+1 < len(l.data) && l.data[l.pos+1] == '<' {
			l.pos += 2
			return "<<", true
		}
		return l.readHexString(), true
	case '>':
		if l.pos+1 < len(l.data) && l.data[l.pos+1] == '>' {
			l.pos += 2
			return ">>", true
		}
		l.pos++
		return ">", true
	case '[', ']', '{', '}':
		l.pos++
		return string(b), true
	case '/':
		return l.readName(), true
	}
	start := l.pos
	for l.pos < len(l.data) && !isPDFWS(l.data[l.pos]) && !isPDFDelim(l.data[l.pos]) {
		l.pos++
	}
	word := string(l.data[start:l.pos])
	if word == "true" {
		return true, true
	}
	if word == "false" {
		return false, true
	}
	if word == "null" {
		return nil, true
	}
	if n, err := strconv.Atoi(word); err == nil {
		return n, true
	}
	if f, err := strconv.ParseFloat(word, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
		return f, true
	}
	return word, true
}

func (l *pdfLexer) nextContentToken() (any, bool) {
	l.skipWS()
	if l.pos >= len(l.data) {
		return nil, false
	}
	b := l.data[l.pos]
	if b == '[' {
		l.pos++
		var arr []any
		for {
			l.skipWS()
			if l.pos >= len(l.data) || l.data[l.pos] == ']' {
				if l.pos < len(l.data) {
					l.pos++
				}
				break
			}
			tok, ok := l.nextContentToken()
			if !ok {
				break
			}
			arr = append(arr, tok)
		}
		return arr, true
	}
	if b == '<' && l.pos+1 < len(l.data) && l.data[l.pos+1] == '<' {
		l.pos += 2
		return l.parseDict(0), true
	}
	tok, ok := l.nextToken()
	if !ok {
		return nil, false
	}
	if s, isStr := tok.(string); isStr {
		if s == "BI" {
			// Skip inline image data until EI.
			l.skipInlineImage()
			return pdfOp("BI"), true
		}
		return pdfOp(s), true
	}
	return tok, true
}

func (l *pdfLexer) skipInlineImage() {
	for l.pos+2 < len(l.data) {
		if isPDFWS(l.data[l.pos]) && l.data[l.pos+1] == 'E' && l.data[l.pos+2] == 'I' && (l.pos+3 >= len(l.data) || isPDFWS(l.data[l.pos+3])) {
			l.pos += 3
			return
		}
		l.pos++
	}
}

func (l *pdfLexer) readName() pdfName {
	l.pos++ // skip '/'
	var b strings.Builder
	for l.pos < len(l.data) && !isPDFWS(l.data[l.pos]) && !isPDFDelim(l.data[l.pos]) {
		c := l.data[l.pos]
		if c == '#' && l.pos+2 < len(l.data) {
			if v, err := strconv.ParseUint(string(l.data[l.pos+1:l.pos+3]), 16, 8); err == nil {
				b.WriteByte(byte(v))
				l.pos += 3
				continue
			}
		}
		b.WriteByte(c)
		l.pos++
	}
	return pdfName(b.String())
}

func (l *pdfLexer) readLiteralString() []byte {
	l.pos++ // skip '('
	var out []byte
	depth := 1
	for l.pos < len(l.data) && depth > 0 {
		c := l.data[l.pos]
		l.pos++
		switch c {
		case '(':
			depth++
			out = append(out, c)
		case ')':
			depth--
			if depth > 0 {
				out = append(out, c)
			}
		case '\\':
			if l.pos >= len(l.data) {
				break
			}
			esc := l.data[l.pos]
			l.pos++
			switch esc {
			case 'n':
				out = append(out, '\n')
			case 'r':
				out = append(out, '\r')
			case 't':
				out = append(out, '\t')
			case 'b':
				out = append(out, '\b')
			case 'f':
				out = append(out, '\f')
			case '\r':
				if l.pos < len(l.data) && l.data[l.pos] == '\n' {
					l.pos++
				}
			case '\n':
				// line continuation
			case '0', '1', '2', '3', '4', '5', '6', '7':
				val := int(esc - '0')
				for k := 0; k < 2 && l.pos < len(l.data) && l.data[l.pos] >= '0' && l.data[l.pos] <= '7'; k++ {
					val = val*8 + int(l.data[l.pos]-'0')
					l.pos++
				}
				out = append(out, byte(val))
			default:
				out = append(out, esc)
			}
		default:
			out = append(out, c)
		}
	}
	return out
}

func (l *pdfLexer) readHexString() []byte {
	l.pos++ // skip '<'
	var hexDigits []byte
	for l.pos < len(l.data) {
		c := l.data[l.pos]
		l.pos++
		if c == '>' {
			break
		}
		if (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F') {
			hexDigits = append(hexDigits, c)
		}
	}
	if len(hexDigits)%2 == 1 {
		hexDigits = append(hexDigits, '0')
	}
	out := make([]byte, len(hexDigits)/2)
	_, _ = hex.Decode(out, hexDigits)
	return out
}

func (l *pdfLexer) parseValue(depth int) any {
	if depth > maxPDFObjDepth {
		return nil
	}
	tok, ok := l.nextToken()
	if !ok {
		return nil
	}
	switch v := tok.(type) {
	case string:
		if v == "<<" {
			return l.parseDict(depth + 1)
		}
		if v == "[" {
			return l.parseArray(depth + 1)
		}
		return v
	case int:
		// Look ahead for indirect reference: N G R
		saved := l.pos
		t2, ok2 := l.nextToken()
		if gen, isGen := t2.(int); ok2 && isGen {
			t3, ok3 := l.nextToken()
			if rs, isR := t3.(string); ok3 && isR && rs == "R" {
				return pdfRef{num: v, gen: gen}
			}
		}
		l.pos = saved
		return v
	default:
		return v
	}
}

func (l *pdfLexer) parseDict(depth int) pdfDict {
	out := pdfDict{}
	for {
		l.skipWS()
		if l.pos+1 < len(l.data) && l.data[l.pos] == '>' && l.data[l.pos+1] == '>' {
			l.pos += 2
			return out
		}
		if l.pos >= len(l.data) {
			return out
		}
		kTok, ok := l.nextToken()
		if !ok {
			return out
		}
		if ks, isEnd := kTok.(string); isEnd && ks == ">>" {
			return out
		}
		key := nameOf(kTok)
		if key == "" {
			continue
		}
		out[key] = l.parseValue(depth + 1)
	}
}

func (l *pdfLexer) parseArray(depth int) []any {
	var out []any
	for {
		l.skipWS()
		if l.pos >= len(l.data) {
			return out
		}
		if l.data[l.pos] == ']' {
			l.pos++
			return out
		}
		out = append(out, l.parseValue(depth+1))
	}
}

func (l *pdfLexer) parseIndirectObject() (int, int, any, bool) {
	t1, ok1 := l.nextToken()
	t2, ok2 := l.nextToken()
	t3, ok3 := l.nextToken()
	num, i1 := asInt(t1)
	gen, i2 := asInt(t2)
	kw, _ := t3.(string)
	if !ok1 || !ok2 || !ok3 || !i1 || !i2 || kw != "obj" {
		return 0, 0, nil, false
	}
	val := l.parseValue(0)
	if dict, isDict := val.(pdfDict); isDict {
		saved := l.pos
		next, ok := l.nextToken()
		if ok {
			if s, isStr := next.(string); isStr && s == "stream" {
				// Per PDF spec, stream keyword is followed by CRLF or LF.
				if l.pos < len(l.data) && l.data[l.pos] == '\r' {
					l.pos++
				}
				if l.pos < len(l.data) && l.data[l.pos] == '\n' {
					l.pos++
				}
				start := l.pos
				var raw []byte
				if length, okLen := asInt(dict["Length"]); okLen && length >= 0 && start+length <= len(l.data) {
					raw = l.data[start : start+length]
					l.pos = start + length
				} else {
					endIdx := bytes.Index(l.data[start:], []byte("endstream"))
					if endIdx >= 0 {
						raw = bytes.TrimRight(l.data[start:start+endIdx], "\r\n")
						l.pos = start + endIdx
					}
				}
				return num, gen, pdfStream{dict: dict, raw: raw}, true
			}
		}
		l.pos = saved
	}
	return num, gen, val, true
}

func nameOf(v any) string {
	if n, ok := v.(pdfName); ok {
		return string(n)
	}
	return ""
}

func asInt(v any) (int, bool) {
	switch x := v.(type) {
	case int:
		return x, true
	case float64:
		if math.Trunc(x) == x {
			return int(x), true
		}
	}
	return 0, false
}

func asFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int:
		return float64(x), true
	}
	return 0, false
}

func (d *pdfDoc) droppedRuns() int {
	n := 0
	for _, f := range d.fontCache {
		n += f.dropped
	}
	return n
}
