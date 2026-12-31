package office

import "strings"

func (a *archive) related(part, kind string) string {
	if part != "" {
		for _, r := range a.rels(part) {
			if r.kind == kind {
				return r.part
			}
		}
	}
	return ""
}

func (a *archive) presentation() {
	const part = "ppt/presentation.xml"
	root := a.tree(part)
	ids := root.child("sldIdLst")
	if ids == nil {
		return
	}
	if len(ids.children) > 500 {
		a.err = limit
		return
	}
	size := root.child("sldSz")
	d := a.doc
	d.Width, d.Height = size.number("cx"), size.number("cy")
	if d.Width <= 0 || d.Height <= 0 || d.Width/d.Height > 10 || d.Height/d.Width > 10 {
		a.err = invalid
		return
	}
	for _, item := range ids.children {
		if item.tag != "sldId" {
			continue
		}
		slide := a.rels(part)[item.id()].part
		page := a.tree(slide)
		if page == nil || page.tag != "sld" {
			if a.err == nil {
				a.err = invalid
			}
			return
		}
		layout := a.related(slide, "slideLayout")
		master := a.related(layout, "slideMaster")
		var shapes []Shape
		inherited := map[string]Shape{}
		for _, src := range []string{master, layout, slide} {
			if src == "" {
				continue
			}
			tree := a.tree(src).child("cSld", "spTree")
			if tree == nil {
				continue
			}
			a.shapes(src, tree, src != slide, page.attr("showMasterSp") != "0", inherited, &shapes, transform{sx: 1, sy: 1})
		}
		if a.err != nil {
			return
		}
		d.Slides = append(d.Slides, shapes)
	}
}

type transform struct{ x, y, sx, sy float32 }

func (a *archive) shapes(src string, tree *node, base, show bool, inherited map[string]Shape, out *[]Shape, t transform) {
	for _, n := range tree.children {
		if a.err != nil {
			return
		}
		a.objects++
		if a.objects > 16000 {
			a.err = limit
			return
		}
		switch n.tag {
		case "grpSp":
			xf := n.child("grpSpPr", "xfrm")
			off, ext, origin, span := xf.child("off"), xf.child("ext"), xf.child("chOff"), xf.child("chExt")
			next := t
			if span.number("cx") > 0 && span.number("cy") > 0 {
				next.sx *= ext.number("cx") / span.number("cx")
				next.sy *= ext.number("cy") / span.number("cy")
				next.x += off.number("x")*t.sx - origin.number("x")*next.sx
				next.y += off.number("y")*t.sy - origin.number("y")*next.sy
				if !(next.sx >= 0 && next.sy >= 0 && next.sx < 1e6 && next.sy < 1e6) {
					a.err = limit
					return
				}
			}
			a.shapes(src, n, base, show, inherited, out, next)
			continue
		case "sp", "pic", "graphicFrame", "cxnSp":
		default:
			continue
		}
		ph := n.find("ph")
		key, typ := ph.attr("idx"), ph.attr("type")
		if typ == "ctrTitle" {
			typ = "title"
		}
		var shape Shape
		if ph != nil {
			shape = inherited["type:"+typ]
			if byID, ok := inherited["idx:"+key]; ok && key != "" {
				shape = byID
			}
		}
		xf := n.child("spPr", "xfrm")
		if xf == nil {
			xf = n.child("xfrm")
		}
		if xf != nil {
			off, ext := xf.child("off"), xf.child("ext")
			shape.X = t.x + t.sx*off.number("x")
			shape.Y = t.y + t.sy*off.number("y")
			shape.W = t.sx * ext.number("cx")
			shape.H = t.sy * ext.number("cy")
		}
		sz := n.find("rPr").number("sz")
		if sz == 0 {
			sz = n.find("defRPr").number("sz")
		}
		if sz > 0 {
			shape.Font = sz * 127
		} // hundredth points -> EMU
		if base && ph != nil {
			if key != "" {
				inherited["idx:"+key] = shape
			}
			if typ != "" {
				inherited["type:"+typ] = shape
			}
			continue
		}
		if base && !show {
			continue
		}
		if shape.Font == 0 {
			shape.Font = a.doc.Height / 27
			if typ == "title" {
				shape.Font = a.doc.Height / 15
			}
		}
		switch n.tag {
		case "pic":
			shape.Image = a.image(src, n)
			if shape.Image == "" {
				shape.Placeholder = "图片不可用"
			}
		case "graphicFrame":
			shape.Placeholder = "嵌入对象"
			if n.find("chart") != nil {
				shape.Placeholder = "图表"
			} else if n.find("relIds") != nil {
				shape.Placeholder = "SmartArt"
			} else if n.find("tbl") != nil {
				shape.Placeholder = "表格"
			}
		default:
			var b strings.Builder
			var text func(*node)
			text = func(c *node) {
				if c == nil {
					return
				}
				if c.tag == "t" {
					b.WriteString(c.text)
				}
				if c.tag == "br" {
					b.WriteByte('\n')
				}
				for _, child := range c.children {
					text(child)
				}
				if c.tag == "p" {
					b.WriteByte('\n')
				}
			}
			text(n.child("txBody"))
			a.outputText += b.Len()
			if a.outputText > 4<<20 {
				a.err = limit
				return
			}
			shape.Text = strings.TrimSuffix(b.String(), "\n")
			if shape.Text == "" {
				continue
			}
		}
		if shape.W <= 0 || shape.H <= 0 {
			shape.X = 0
			shape.Y = float32(len(*out)) * a.doc.Height / 10
			shape.W = a.doc.Width
			shape.H = a.doc.Height / 10
		}
		if shape.W > a.doc.Width*20 || shape.H > a.doc.Height*20 || shape.X > a.doc.Width || shape.Y > a.doc.Height || shape.X+shape.W < 0 || shape.Y+shape.H < 0 {
			continue
		}
		*out = append(*out, shape)
	}
}
