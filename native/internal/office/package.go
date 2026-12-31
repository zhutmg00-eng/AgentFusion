// Package office reads only local OOXML parts. It never extracts archives,
// launches programs, evaluates fields, or resolves external relationships.
package office

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/url"
	"path"
	"strconv"
	"strings"
)

var (
	invalid = errors.New("Office 文件已加密、损坏或缺少必要内容")
	limit   = errors.New("文档过大或结构过于复杂，无法安全预览")
)

type Document struct {
	Blocks        []Block
	Slides        [][]Shape
	Width, Height float32
	Images        map[string]image.Image
}
type Block struct {
	Text, Image     string
	Heading, Indent int
	Rows            [][][]Block
}
type Shape struct {
	X, Y, W, H, Font         float32
	Text, Image, Placeholder string
}

type node struct {
	tag, text string
	attrs     []xml.Attr
	children  []*node
}

func (n *node) attr(name string) string {
	if n != nil {
		for _, a := range n.attrs {
			if a.Name.Local == name {
				return a.Value
			}
		}
	}
	return ""
}
func (n *node) id() string {
	if n != nil {
		for _, a := range n.attrs {
			if a.Name.Local == "id" && a.Name.Space != "" {
				return a.Value
			}
		}
	}
	return n.attr("id")
}
func (n *node) number(name string) float32 {
	v, err := strconv.ParseInt(n.attr(name), 10, 48)
	if err != nil {
		return 0
	}
	return float32(v)
}
func (n *node) child(tags ...string) *node {
	for _, tag := range tags {
		if n == nil {
			return nil
		}
		var found *node
		for _, c := range n.children {
			if c.tag == tag {
				found = c
				break
			}
		}
		n = found
	}
	return n
}
func (n *node) find(tag string) *node {
	if n == nil || n.tag == tag {
		return n
	}
	for _, c := range n.children {
		if hit := c.find(tag); hit != nil {
			return hit
		}
	}
	return nil
}

type relationship struct{ part, kind string }
type archive struct {
	ctx                                       context.Context
	files                                     map[string]*zip.File
	docs                                      map[string]*node
	links                                     map[string]map[string]relationship
	doc                                       *Document
	bytes, pixels, objects, nodes, outputText int
	err                                       error
}

func Parse(ctx context.Context, data []byte, ext string) (*Document, error) {
	if len(data) > 64<<20 {
		return nil, limit
	}
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, invalid
	}
	if len(z.File) > 4096 {
		return nil, limit
	}
	a := &archive{
		ctx:   ctx,
		files: map[string]*zip.File{},
		docs:  map[string]*node{},
		links: map[string]map[string]relationship{},
		doc:   &Document{Images: map[string]image.Image{}},
	}
	for _, f := range z.File {
		if f.FileInfo().IsDir() {
			continue
		}
		if path.Clean(f.Name) != f.Name || strings.Contains(f.Name, "\\") || strings.HasPrefix(f.Name, "/") || strings.HasPrefix(f.Name, "../") || a.files[f.Name] != nil {
			return nil, invalid
		}
		a.files[f.Name] = f
	}
	switch ext {
	case "docx":
		a.word()
	case "pptx":
		a.presentation()
	default:
		return nil, invalid
	}
	if a.err != nil {
		return nil, a.err
	}
	if len(a.doc.Blocks)+len(a.doc.Slides) == 0 {
		return nil, invalid
	}
	return a.doc, nil
}

func (a *archive) read(name string) []byte {
	f := a.files[name]
	if f == nil || a.err != nil {
		return nil
	}
	if a.ctx.Err() != nil {
		a.err = a.ctx.Err()
		return nil
	}
	const maxPart = 16 << 20
	if f.UncompressedSize64 > maxPart || a.bytes+int(f.UncompressedSize64) > 64<<20 {
		a.err = limit
		return nil
	}
	r, err := f.Open()
	if err != nil {
		a.err = invalid
		return nil
	}
	defer r.Close()
	b, err := io.ReadAll(io.LimitReader(r, maxPart+1))
	if err != nil || len(b) != int(f.UncompressedSize64) {
		a.err = invalid
		return nil
	}
	a.bytes += len(b)
	return b
}
func (a *archive) tree(name string) *node {
	if a.err != nil || a.files[name] == nil {
		return nil
	}
	if n := a.docs[name]; n != nil {
		return n
	}
	b := a.read(name)
	if a.err != nil {
		return nil
	}
	d := xml.NewDecoder(bytes.NewReader(b))
	root := &node{}
	stack := []*node{root}
	for {
		t, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			a.err = invalid
			return nil
		}
		n := stack[len(stack)-1]
		switch v := t.(type) {
		case xml.StartElement:
			a.nodes++
			if len(stack) > 96 || a.nodes > 200000 || len(v.Attr) > 100 {
				a.err = limit
				return nil
			}
			if a.nodes%1024 == 0 && a.ctx.Err() != nil {
				a.err = a.ctx.Err()
				return nil
			}
			for _, attr := range v.Attr {
				if len(attr.Value) > 32768 {
					a.err = limit
					return nil
				}
			}
			c := &node{tag: v.Name.Local, attrs: v.Attr}
			n.children = append(n.children, c)
			stack = append(stack, c)
		case xml.EndElement:
			stack = stack[:len(stack)-1]
		case xml.CharData:
			if n.tag == "t" {
				if len(n.text)+len(v) > 256<<10 {
					a.err = limit
					return nil
				}
				n.text += string(v)
			}
		case xml.Directive:
			a.err = invalid
			return nil
		}
	}
	if len(root.children) != 1 {
		a.err = invalid
		return nil
	}
	a.docs[name] = root.children[0]
	return root.children[0]
}

func (a *archive) rels(part string) map[string]relationship {
	if r := a.links[part]; r != nil {
		return r
	}
	r := map[string]relationship{}
	a.links[part] = r
	root := a.tree(path.Join(path.Dir(part), "_rels", path.Base(part)+".rels"))
	if root == nil {
		return r
	}
	for _, rel := range root.children {
		if rel.tag != "Relationship" || strings.EqualFold(rel.attr("TargetMode"), "External") {
			continue
		}
		u, err := url.Parse(rel.attr("Target"))
		if err != nil || u.IsAbs() || u.Host != "" || strings.ContainsAny(u.Path, "\\:") || u.Path == "" {
			continue
		}
		target := path.Join(path.Dir(part), u.Path)
		if strings.HasPrefix(u.Path, "/") {
			target = path.Clean(u.Path[1:])
		}
		if a.files[target] != nil {
			r[rel.attr("Id")] = relationship{target, path.Base(rel.attr("Type"))}
		}
	}
	return r
}
func (a *archive) image(part string, n *node) string {
	id := n.find("blip").attr("embed")
	if id == "" {
		id = n.find("imagedata").id()
	}
	rel := a.rels(part)[id]
	if id == "" || rel.kind != "image" {
		return ""
	}
	if _, ok := a.doc.Images[rel.part]; !ok {
		b := a.read(rel.part)
		cfg, _, err := image.DecodeConfig(bytes.NewReader(b))
		if err != nil || cfg.Width < 1 || cfg.Height < 1 || cfg.Width > 16384 || cfg.Height > 16384 || cfg.Width*cfg.Height > 12_000_000 {
			return ""
		}
		a.pixels += cfg.Width * cfg.Height
		if a.pixels > 20_000_000 {
			a.err = limit
			return ""
		}
		img, _, err := image.Decode(bytes.NewReader(b))
		if err != nil {
			return ""
		}
		a.doc.Images[rel.part] = img
	}
	return rel.part
}
