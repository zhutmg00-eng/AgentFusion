package office

import (
	"archive/zip"
	"bytes"
	"image"
	"image/png"
	"strings"
	"testing"
)

func packed(t *testing.T, parts map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for name, part := range parts {
		f, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.Write([]byte(part)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
func TestWordOrderAndMedia(t *testing.T) {
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 4, 4))); err != nil {
		t.Fatal(err)
	}
	d, err := Parse(t.Context(), packed(t, map[string]string{
		"word/document.xml": `<w:document xmlns:w="w" xmlns:r="r" xmlns:a="a"><w:body>
 <w:p><w:pPr><w:pStyle w:val="Heading2"/></w:pPr><w:r><w:t>计划</w:t></w:r></w:p>
 <w:p><w:pPr><w:numPr><w:numId w:val="1"/></w:numPr></w:pPr><w:r><w:t>前</w:t><w:drawing><a:blip r:embed="img"/></w:drawing><w:t>后</w:t></w:r></w:p>
 <w:tbl><w:tr><w:tc><w:p><w:r><w:t>单元格</w:t></w:r></w:p></w:tc></w:tr></w:tbl>
 <w:p><w:drawing><a:blip r:embed="ext"/></w:drawing></w:p>
 </w:body></w:document>`,
		"word/numbering.xml":           `<numbering><num numId="1"><abstractNumId val="2"/></num><abstractNum abstractNumId="2"><lvl ilvl="0"><numFmt val="decimal"/><lvlText val="%1."/></lvl></abstractNum></numbering>`,
		"word/_rels/document.xml.rels": `<Relationships><Relationship Id="img" Type="x/image" Target="media/img.png"/><Relationship Id="ext" Type="x/image" TargetMode="External" Target="https://example.invalid/remote.png"/></Relationships>`,
		"word/media/img.png":           b.String(),
		"word/vbaProject.bin":          "ignored",
	}), "docx")
	if err != nil {
		t.Fatal(err)
	}
	bs := d.Blocks
	if len(bs) != 6 || bs[0].Heading != 2 || bs[1].Text != "1. 前" || bs[2].Image != "word/media/img.png" || bs[3].Text != "后" || bs[4].Rows[0][0][0].Text != "单元格" || bs[5].Image != "" || len(d.Images) != 1 {
		t.Fatalf("%+v", bs)
	}
}
func TestSlideOrderAndInheritance(t *testing.T) {
	d, err := Parse(t.Context(), packed(t, map[string]string{
		"ppt/presentation.xml":                   `<p:presentation xmlns:p="p" xmlns:r="r"><p:sldIdLst><p:sldId id="257" r:id="b"/><p:sldId id="256" r:id="a"/></p:sldIdLst><p:sldSz cx="1200" cy="900"/></p:presentation>`,
		"ppt/_rels/presentation.xml.rels":        `<Relationships><Relationship Id="a" Type="x/slide" Target="slides/slide1.xml"/><Relationship Id="b" Type="x/slide" Target="slides/slide2.xml"/></Relationships>`,
		"ppt/slides/slide1.xml":                  `<sld><cSld><spTree><graphicFrame><chart/></graphicFrame></spTree></cSld></sld>`,
		"ppt/slides/slide2.xml":                  `<sld><cSld><spTree><sp><ph idx="1"/><txBody><p><r><t>标题</t></r></p></txBody></sp></spTree></cSld></sld>`,
		"ppt/slides/_rels/slide2.xml.rels":       `<Relationships><Relationship Id="l" Type="x/slideLayout" Target="../slideLayouts/layout.xml"/></Relationships>`,
		"ppt/slideLayouts/layout.xml":            `<sldLayout><cSld><spTree><sp><ph idx="1" type="title"/></sp></spTree></cSld></sldLayout>`,
		"ppt/slideLayouts/_rels/layout.xml.rels": `<Relationships><Relationship Id="m" Type="x/slideMaster" Target="../slideMasters/master.xml"/></Relationships>`,
		"ppt/slideMasters/master.xml":            `<sldMaster><cSld><spTree><sp><ph type="title"/><spPr><xfrm><off x="70" y="90"/><ext cx="1000" cy="180"/></xfrm></spPr></sp></spTree></cSld></sldMaster>`,
	}), "pptx")
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Slides) != 2 || d.Slides[0][0].Text != "标题" || d.Slides[0][0].X != 70 || d.Slides[1][0].Placeholder != "图表" {
		t.Fatalf("%+v", d)
	}
}
func TestMalformedPackages(t *testing.T) {
	for _, bad := range []string{"<body>", strings.Repeat("<n>", 100), "<!DOCTYPE doc><document/>"} {
		if _, err := Parse(t.Context(), packed(t, map[string]string{"word/document.xml": bad}), "docx"); err == nil {
			t.Fatal("malformed package accepted")
		}
	}
}
