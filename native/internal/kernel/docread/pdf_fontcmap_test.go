package docread

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"strings"
	"testing"
)

// sfntWithCmap builds a minimal sfnt holding only a format-4 cmap.
func sfntWithCmap(pairs map[rune]uint16) []byte {
	// one segment per code point + the 0xFFFF terminator
	var codes []rune
	for r := range pairs {
		codes = append(codes, r)
	}
	for i := range codes {
		for j := i + 1; j < len(codes); j++ {
			if codes[j] < codes[i] {
				codes[i], codes[j] = codes[j], codes[i]
			}
		}
	}
	segs := len(codes) + 1
	var sub bytes.Buffer
	w := func(v uint16) { binary.Write(&sub, binary.BigEndian, v) }
	w(4)
	w(uint16(16 + 8*segs))
	w(0)
	w(uint16(2 * segs))
	w(0)
	w(0)
	w(0)
	for _, r := range codes {
		w(uint16(r))
	}
	w(0xffff)
	w(0) // reservedPad
	for _, r := range codes {
		w(uint16(r))
	}
	w(0xffff)
	for _, r := range codes {
		w(pairs[r] - uint16(r))
	}
	w(1)
	for range segs {
		w(0)
	}
	var cmap bytes.Buffer
	binary.Write(&cmap, binary.BigEndian, []uint16{0, 1, 3, 1})
	binary.Write(&cmap, binary.BigEndian, uint32(12))
	cmap.Write(sub.Bytes())
	var f bytes.Buffer
	binary.Write(&f, binary.BigEndian, []uint32{0x00010000})
	binary.Write(&f, binary.BigEndian, []uint16{1, 16, 0, 0})
	f.WriteString("cmap")
	binary.Write(&f, binary.BigEndian, []uint32{0, 28, uint32(cmap.Len())})
	f.Write(cmap.Bytes())
	return f.Bytes()
}

// pdfWithType0 builds a one-page PDF whose Type0 Identity-H font has no
// ToUnicode; program (may be nil) is embedded as FontFile2.
func pdfWithType0(content string, program []byte) []byte {
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.5\n")
	offsets := map[int]int{}
	add := func(n int, body string) {
		offsets[n] = buf.Len()
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", n, body)
	}
	stream := func(dict string, raw []byte) string {
		return fmt.Sprintf("<< %s /Length %d >>\nstream\n%s\nendstream", dict, len(raw), raw)
	}
	add(1, "<< /Type /Catalog /Pages 2 0 R >>")
	add(2, "<< /Type /Pages /Kids [3 0 R] /Count 1 >>")
	add(3, "<< /Type /Page /Parent 2 0 R /Resources << /Font << /F1 4 0 R >> >> /Contents 5 0 R >>")
	add(4, "<< /Type /Font /Subtype /Type0 /BaseFont /ABCDEF+FandolHei-Regular /Encoding /Identity-H /DescendantFonts [6 0 R] >>")
	add(5, stream("", []byte(content)))
	ff := ""
	if program != nil {
		ff = " /FontFile2 8 0 R"
	}
	add(6, "<< /Type /Font /Subtype /CIDFontType2 /BaseFont /ABCDEF+FandolHei-Regular /CIDSystemInfo << /Registry (Adobe) /Ordering (Identity) /Supplement 0 >> /FontDescriptor 7 0 R /CIDToGIDMap /Identity >>")
	add(7, "<< /Type /FontDescriptor /FontName /ABCDEF+FandolHei-Regular"+ff+" >>")
	n := 8
	if program != nil {
		add(8, stream("", program))
		n = 9
	}
	xref := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 %d\n0000000000 65535 f \n", n)
	for i := 1; i < n; i++ {
		fmt.Fprintf(&buf, "%010d 00000 n \n", offsets[i])
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", n, xref)
	return buf.Bytes()
}

func TestPDFType0WithoutToUnicodeUsesEmbeddedCmap(t *testing.T) {
	program := sfntWithCmap(map[rune]uint16{'统': 0x0e64, '计': 0x0839, '学': 0x0fd0})
	res, err := Extract(context.Background(), "ch1.pdf", pdfWithType0("BT /F1 18 Tf 72 720 Td <0e6408390fd0> Tj ET", program), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Text, "统计学") {
		t.Fatalf("embedded cmap not used:\n%s", res.Text)
	}
}

func TestPDFType0WithoutUnicodeInfoDropsMojibake(t *testing.T) {
	// The glyph ids from the user's lecture PDF that used to come out as "\u0e64\u0839\u0fd0".
	res, err := Extract(context.Background(), "ch1.pdf", pdfWithType0("BT /F1 18 Tf 72 720 Td <0e6408390fd0> Tj ET", nil), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(res.Text, "\u0e64\u0839\u0fd0") {
		t.Fatalf("mojibake leaked:\n%s", res.Text)
	}
	if !strings.Contains(res.Text, "mode=\"render\"") || !strings.Contains(res.Text, "Unicode") {
		t.Fatalf("missing actionable notice:\n%s", res.Text)
	}
}

func TestPlausibleText(t *testing.T) {
	if !plausibleText("统计学 B Lecture 1，导论") || plausibleText("\u0e64\u0839\u0fd0 B / \u0561\u0fc0") {
		t.Fatal("plausibleText misjudged")
	}
}

// XeTeX + FandolHei (the user's lecture PDFs): Identity-H, no ToUnicode, a
// bare CFF program, and CIDSystemInfo Adobe-GB1 — codes are GB1 CIDs.
func TestPDFType0AdobeGB1WithoutToUnicode(t *testing.T) {
	var probe pdfFont
	if !probe.useCollectionMap("GB1") {
		t.Fatal("GB1 table missing")
	}
	cidOf := map[string]uint32{}
	for k, v := range probe.cmap {
		if (v == "统" || v == "计" || v == "学") && (cidOf[v] == 0 || k < cidOf[v]) {
			cidOf[v] = k
		}
	}
	hex := ""
	for _, ch := range []string{"统", "计", "学"} {
		hex += fmt.Sprintf("%04x", cidOf[ch]&0xffff)
	}
	pdf := pdfWithType0("BT /F1 18 Tf 72 720 Td <"+hex+"> Tj ET", nil)
	pdf = bytes.Replace(pdf, []byte("/Registry (Adobe) /Ordering (Identity) /Supplement 0"), []byte("/Registry (Adobe) /Ordering (GB1) /Supplement 5"), 1)
	pdf = fixXref(pdf)
	res, err := Extract(context.Background(), "ch2.pdf", pdf, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Text, "统计学") || strings.Contains(res.Text, "Unicode 映射") {
		t.Fatalf("GB1 CIDs not mapped:\n%s", res.Text)
	}
}

// fixXref rebuilds the xref after an in-place edit that changed lengths.
func fixXref(pdf []byte) []byte {
	body := pdf[:bytes.LastIndex(pdf, []byte("xref\n"))]
	var offs []int
	for n := 1; ; n++ {
		i := bytes.Index(body, []byte(fmt.Sprintf("\n%d 0 obj\n", n)))
		if i < 0 {
			break
		}
		offs = append(offs, i+1)
	}
	var b bytes.Buffer
	b.Write(body)
	x := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(offs)+1)
	for _, o := range offs {
		fmt.Fprintf(&b, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offs)+1, x)
	return b.Bytes()
}
