package docread

import (
	"archive/zip"
	"bytes"
	"compress/zlib"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"golang.org/x/text/encoding/simplifiedchinese"
)

func zlibCompress(t *testing.T, b []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zlib.NewWriter(&buf)
	if _, err := zw.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// buildChinesePDF builds a valid multi-page PDF containing:
// - Page 1: Type0 CIDFont with FlateDecode ToUnicode CMap (beginbfchar + beginbfrange + array bfrange) + Chinese text
// - Page 2: Form XObject (/Subtype /Form) with ASCII text & math symbols
// - Page 3: Blank/scanned page with no text operators (triggers empty-page render hint)
func buildChinesePDF(t *testing.T) []byte {
	t.Helper()
	cmapText := `/CIDInit /ProcSet findresource begin
12 dict begin
begincmap
1 begincodespacerange
<0000> <FFFF>
endcodespacerange
2 beginbfchar
<0001> <7EDF>
<0002> <8BA1>
endbfchar
1 beginbfrange
<0010> <0011> <5B66>
endbfrange
1 beginbfrange
<0020> <0021> [<590D> <4E60>]
endbfrange
endcmap
end
end`
	cmapZ := zlibCompress(t, []byte(cmapText))
	// Page 1 content: 统计 (0001 0002) 学 (0010) 复习 (0020 0021)
	p1Content := zlibCompress(t, []byte("BT /F1 18 Tf 72 720 Td <000100020010> Tj 0 -24 Td [<0020> -250 <0021>] TJ ET"))
	formContent := zlibCompress(t, []byte("BT /F2 12 Tf 72 700 Td (Normal Distribution & ANOVA) Tj ET"))
	p2Content := []byte("q /Fm1 Do Q")
	p3Content := []byte("q 0 0 100 100 re S Q")

	var buf bytes.Buffer
	buf.WriteString("%PDF-1.5\n%\xe2\xe3\xcf\xd3\n")
	offsets := map[int]int{}
	addObj := func(num int, body []byte) {
		offsets[num] = buf.Len()
		fmt.Fprintf(&buf, "%d 0 obj\n", num)
		buf.Write(body)
		buf.WriteString("\nendobj\n")
	}
	streamObj := func(dict string, raw []byte) []byte {
		var b bytes.Buffer
		fmt.Fprintf(&b, "<< %s /Length %d >>\nstream\n", dict, len(raw))
		b.Write(raw)
		b.WriteString("\nendstream")
		return b.Bytes()
	}

	addObj(1, []byte("<< /Type /Catalog /Pages 2 0 R >>"))
	addObj(2, []byte("<< /Type /Pages /Kids [3 0 R 4 0 R 5 0 R] /Count 3 >>"))
	addObj(3, []byte("<< /Type /Page /Parent 2 0 R /Resources << /Font << /F1 6 0 R >> >> /Contents 8 0 R >>"))
	addObj(4, []byte("<< /Type /Page /Parent 2 0 R /Resources << /XObject << /Fm1 10 0 R >> >> /Contents 9 0 R >>"))
	addObj(5, []byte("<< /Type /Page /Parent 2 0 R /Resources << >> /Contents 12 0 R >>"))
	addObj(6, []byte("<< /Type /Font /Subtype /Type0 /BaseFont /SimSun /Encoding /Identity-H /ToUnicode 7 0 R >>"))
	addObj(7, streamObj("/Filter /FlateDecode", cmapZ))
	addObj(8, streamObj("/Filter /FlateDecode", p1Content))
	addObj(9, streamObj("", p2Content))
	addObj(10, streamObj("/Type /XObject /Subtype /Form /Resources << /Font << /F2 11 0 R >> >> /Filter /FlateDecode", formContent))
	addObj(11, []byte("<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>"))
	addObj(12, streamObj("", p3Content))

	xrefOff := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 13\n0000000000 65535 f \n")
	for i := 1; i <= 12; i++ {
		fmt.Fprintf(&buf, "%010d 00000 n \n", offsets[i])
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size 13 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", xrefOff)
	return buf.Bytes()
}

func TestExtractPDFChineseToUnicodeFormAndPagination(t *testing.T) {
	pdfBytes := buildChinesePDF(t)
	res, err := Extract(context.Background(), "ch1.pdf", pdfBytes, Options{})
	if err != nil {
		t.Fatalf("Extract PDF: %v", err)
	}
	if res.Kind != "pdf" || res.TotalPages != 3 || res.EmptyTextPages != 1 {
		t.Fatalf("unexpected metadata: %+v", res)
	}
	for _, want := range []string{"统计学", "复 习", "Normal Distribution & ANOVA", "mode=\"render\""} {
		if !strings.Contains(res.Text, want) {
			t.Fatalf("missing %q in:\n%s", want, res.Text)
		}
	}

	page2, err := Extract(context.Background(), "ch1.pdf", pdfBytes, Options{StartPage: 2, EndPage: 2})
	if err != nil {
		t.Fatalf("page2: %v", err)
	}
	if !strings.Contains(page2.Text, "Normal Distribution & ANOVA") || strings.Contains(page2.Text, "统计学") {
		t.Fatalf("page range leaked: %s", page2.Text)
	}
}

func TestExtractPDFEncryptedSentinel(t *testing.T) {
	raw := []byte("%PDF-1.4\n1 0 obj\n<< /Type /Catalog >>\nendobj\ntrailer\n<< /Root 1 0 R /Encrypt << /V 2 >> >>\n%%EOF\n")
	_, err := Extract(context.Background(), "locked.pdf", raw, Options{})
	if !errors.Is(err, ErrPDFEncrypted) {
		t.Fatalf("expected ErrPDFEncrypted, got %v", err)
	}
}

func makeZipBytes(t *testing.T, files map[string][]byte, rawNames map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range rawNames {
		fh := &zip.FileHeader{Name: name, Method: zip.Deflate, NonUTF8: true}
		w, err := zw.CreateHeader(fh)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestExtractDOCX_PPTX_XLSX_ZIP(t *testing.T) {
	// DOCX
	docxBytes := makeZipBytes(t, map[string][]byte{
		"word/document.xml": []byte(`<?xml version="1.0" encoding="UTF-8"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body>
  <w:p><w:pPr><w:pStyle w:val="Heading1"/></w:pPr><w:r><w:t>第一章 概论</w:t></w:r></w:p>
  <w:p><w:r><w:t>均值与方差是核心统计量。</w:t></w:r></w:p>
  <w:tbl><w:tr><w:tc><w:p><w:r><w:t>指标</w:t></w:r></w:p></w:tc><w:tc><w:p><w:r><w:t>含义</w:t></w:r></w:p></w:tc></w:tr>
  <w:tr><w:tc><w:p><w:r><w:t>μ</w:t></w:r></w:p></w:tc><w:tc><w:p><w:r><w:t>总体均值</w:t></w:r></w:p></w:tc></w:tr></w:tbl>
</w:body></w:document>`),
	}, nil)
	dRes, err := Extract(context.Background(), "notes.docx", docxBytes, Options{})
	if err != nil {
		t.Fatalf("docx: %v", err)
	}
	for _, want := range []string{"# 第一章 概论", "均值与方差", "| 指标 | 含义 |", "| μ | 总体均值 |"} {
		if !strings.Contains(dRes.Text, want) {
			t.Fatalf("docx missing %q:\n%s", want, dRes.Text)
		}
	}

	// PPTX with table + speaker notes
	pptxBytes := makeZipBytes(t, map[string][]byte{
		"ppt/presentation.xml": []byte(`<?xml version="1.0" encoding="UTF-8"?>
<p:presentation xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">
  <p:sldIdLst><p:sldId id="256" r:id="rId1"/></p:sldIdLst>
  <p:sldSz cx="9144000" cy="6858000"/>
</p:presentation>`),
		"ppt/_rels/presentation.xml.rels": []byte(`<?xml version="1.0" encoding="UTF-8"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slide" Target="slides/slide1.xml"/>
</Relationships>`),
		"ppt/slides/slide1.xml": []byte(`<?xml version="1.0" encoding="UTF-8"?>
<p:sld xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main">
  <p:cSld><p:spTree>
    <p:sp><p:txBody><a:p><a:r><a:t>中心极限定理</a:t></a:r></a:p></p:txBody></p:sp>
    <p:graphicFrame><a:graphic><a:graphicData><a:tbl>
      <a:tr><a:tc><a:txBody><a:p><a:r><a:t>分布</a:t></a:r></a:p></a:txBody></a:tc><a:tc><a:txBody><a:p><a:r><a:t>期望</a:t></a:r></a:p></a:txBody></a:tc></a:tr>
      <a:tr><a:tc><a:txBody><a:p><a:r><a:t>二项分布</a:t></a:r></a:p></a:txBody></a:tc><a:tc><a:txBody><a:p><a:r><a:t>np</a:t></a:r></a:p></a:txBody></a:tc></a:tr>
    </a:tbl></a:graphicData></a:graphic></p:graphicFrame>
  </p:spTree></p:cSld>
</p:sld>`),
		"ppt/slides/_rels/slide1.xml.rels": []byte(`<?xml version="1.0" encoding="UTF-8"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId9" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/notesSlide" Target="../notesSlides/notesSlide1.xml"/>
</Relationships>`),
		"ppt/notesSlides/notesSlide1.xml": []byte(`<?xml version="1.0" encoding="UTF-8"?>
<p:notes xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main">
  <p:cSld><p:spTree><p:sp><p:txBody><a:p><a:r><a:t>考试重点：样本量 n≥30</a:t></a:r></a:p></p:txBody></p:sp></p:spTree></p:cSld>
</p:notes>`),
	}, nil)
	pRes, err := Extract(context.Background(), "slides.pptx", pptxBytes, Options{})
	if err != nil {
		t.Fatalf("pptx: %v", err)
	}
	for _, want := range []string{"中心极限定理", "| 分布 | 期望 |", "| 二项分布 | np |", "考试重点：样本量 n≥30"} {
		if !strings.Contains(pRes.Text, want) {
			t.Fatalf("pptx missing %q:\n%s", want, pRes.Text)
		}
	}

	// XLSX
	xlsxBytes := makeZipBytes(t, map[string][]byte{
		"xl/workbook.xml": []byte(`<?xml version="1.0" encoding="UTF-8"?>
<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">
  <sheets><sheet name="成绩单" sheetId="1" r:id="rId1"/></sheets>
</workbook>`),
		"xl/_rels/workbook.xml.rels": []byte(`<?xml version="1.0" encoding="UTF-8"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/>
</Relationships>`),
		"xl/sharedStrings.xml": []byte(`<?xml version="1.0" encoding="UTF-8"?>
<sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><si><t>姓名</t></si><si><t>分数</t></si><si><t>张三</t></si></sst>`),
		"xl/worksheets/sheet1.xml": []byte(`<?xml version="1.0" encoding="UTF-8"?>
<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>
  <row r="1"><c r="A1" t="s"><v>0</v></c><c r="B1" t="s"><v>1</v></c></row>
  <row r="2"><c r="A2" t="s"><v>2</v></c><c r="B2"><v>95</v></c></row>
</sheetData></worksheet>`),
	}, nil)
	xRes, err := Extract(context.Background(), "scores.xlsx", xlsxBytes, Options{})
	if err != nil {
		t.Fatalf("xlsx: %v", err)
	}
	for _, want := range []string{"工作表 1：成绩单", "| 姓名 | 分数 |", "| 张三 | 95 |"} {
		if !strings.Contains(xRes.Text, want) {
			t.Fatalf("xlsx missing %q:\n%s", want, xRes.Text)
		}
	}

	// ZIP containing GBK-encoded Chinese PDF filename
	gbkName, err := simplifiedchinese.GB18030.NewEncoder().String("课件/第一章.pdf")
	if err != nil {
		t.Fatal(err)
	}
	zipBytes := makeZipBytes(t, map[string][]byte{
		"readme.txt": []byte("统计学复习说明"),
	}, map[string][]byte{
		gbkName: buildChinesePDF(t),
	})
	zList, err := Extract(context.Background(), "统计学PPT_1.zip", zipBytes, Options{})
	if err != nil {
		t.Fatalf("zip list: %v", err)
	}
	if !strings.Contains(zList.Text, "课件/第一章.pdf") || !strings.Contains(zList.Text, "readme.txt") {
		t.Fatalf("zip list missing GBK Chinese entry:\n%s", zList.Text)
	}
	zInner, err := Extract(context.Background(), "统计学PPT_1.zip", zipBytes, Options{Entry: "课件/第一章.pdf", StartPage: 1, EndPage: 1})
	if err != nil {
		t.Fatalf("zip inner pdf: %v", err)
	}
	if !strings.Contains(zInner.Text, "统计学") {
		t.Fatalf("zip inner pdf missing Chinese text:\n%s", zInner.Text)
	}
}
