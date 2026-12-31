package office

import (
	"strconv"
	"strings"
)

const wordPart = "word/document.xml"

type wordReader struct {
	*archive
	styles, nums, abstract map[string]*node
	counters               map[string][9]int
}

func (a *archive) word() {
	body := a.tree(wordPart).child("body")
	if body == nil {
		return
	}
	w := wordReader{
		archive:  a,
		styles:   map[string]*node{},
		nums:     map[string]*node{},
		abstract: map[string]*node{},
		counters: map[string][9]int{},
	}
	if styles := a.tree("word/styles.xml"); styles != nil {
		for _, s := range styles.children {
			if s.tag == "style" {
				w.styles[s.attr("styleId")] = s
			}
		}
	}
	if nums := a.tree("word/numbering.xml"); nums != nil {
		for _, n := range nums.children {
			switch n.tag {
			case "num":
				w.nums[n.attr("numId")] = n
			case "abstractNum":
				w.abstract[n.attr("abstractNumId")] = n
			}
		}
	}
	a.doc.Blocks = w.blocks(body)
}

func (w *wordReader) blocks(parent *node) []Block {
	var blocks []Block
	for _, n := range parent.children {
		if w.err != nil {
			return nil
		}
		w.objects++
		if w.objects > 12000 {
			w.err = limit
			return nil
		}
		switch n.tag {
		case "p":
			blocks = append(blocks, w.paragraph(n)...)
		case "sdt", "sdtContent", "ins", "customXml":
			blocks = append(blocks, w.blocks(n)...)
		case "tbl":
			var table Block
			for _, tr := range n.children {
				if tr.tag != "tr" {
					continue
				}
				var row [][]Block
				for _, tc := range tr.children {
					if tc.tag == "tc" {
						w.objects++
						if w.objects > 12000 {
							w.err = limit
							return nil
						}
						row = append(row, w.blocks(tc))
					}
				}
				if len(row) > 0 {
					table.Rows = append(table.Rows, row)
				}
			}
			if len(table.Rows) > 0 {
				blocks = append(blocks, table)
			}
		}
	}
	return blocks
}

func (w *wordReader) list(num *node) (string, int) {
	id := num.child("numId").attr("val")
	if id == "" || id == "0" {
		return "", 0
	}
	level := min(8, max(0, int(num.child("ilvl").number("val"))))
	abs := w.abstract[w.nums[id].child("abstractNumId").attr("val")]
	var def *node
	if abs != nil {
		for _, n := range abs.children {
			if n.tag == "lvl" && int(n.number("ilvl")) == level {
				def = n
				break
			}
		}
	}
	counts := w.counters[id]
	if counts[level] == 0 {
		counts[level] = max(1, int(def.child("start").number("val")))
	} else {
		counts[level]++
	}
	clear(counts[level+1:])
	w.counters[id] = counts
	format := def.child("numFmt").attr("val")
	if format == "bullet" || format == "" {
		return "•  ", level
	}
	if format == "none" {
		return "", level
	}
	label := def.child("lvlText").attr("val")
	if len(label) > 128 {
		w.err = limit
		return "", 0
	}
	if label == "" {
		label = "%" + strconv.Itoa(level+1) + "."
	}
	for i := 0; i <= level; i++ {
		label = strings.ReplaceAll(label, "%"+strconv.Itoa(i+1), strconv.Itoa(max(1, counts[i])))
	}
	return label + " ", level
}

func (w *wordReader) paragraph(n *node) []Block {
	props := n.child("pPr")
	style := props.child("pStyle").attr("val")
	def := w.styles[style]
	num := props.child("numPr")
	if num == nil {
		num = def.child("pPr", "numPr")
	}
	prefix, indent := w.list(num)
	heading := 0
	outline := props.child("outlineLvl")
	if outline == nil {
		outline = def.child("pPr", "outlineLvl")
	}
	if outline != nil && outline.number("val") < 9 {
		heading = int(outline.number("val")) + 1
	} else {
		for _, name := range []string{style, def.child("name").attr("val")} {
			key := strings.ToLower(strings.ReplaceAll(name, " ", ""))
			if key == "title" || key == "标题" {
				heading = 1
				break
			}
			for _, p := range []string{"heading", "标题"} {
				if strings.HasPrefix(key, p) {
					heading, _ = strconv.Atoi(strings.TrimPrefix(key, p))
				}
			}
			if heading != 0 {
				break
			}
		}
	}
	var b strings.Builder
	var blocks []Block
	flush := func() {
		if b.Len() == 0 {
			return
		}
		w.outputText += len(prefix) + b.Len()
		if w.outputText > 4<<20 {
			w.err = limit
			return
		}
		blocks = append(blocks, Block{Text: prefix + b.String(), Heading: heading, Indent: indent})
		prefix = ""
		b.Reset()
	}
	var walk func(*node)
	walk = func(c *node) {
		if w.err != nil {
			return
		}
		switch c.tag {
		case "del", "moveFrom", "pPr", "rPr", "instrText", "fallback", "Fallback":
			return
		case "t":
			b.WriteString(c.text)
		case "tab":
			b.WriteString("    ")
		case "br", "cr":
			b.WriteByte('\n')
		case "drawing", "pict", "object":
			w.objects++
			if w.objects > 12000 {
				w.err = limit
				return
			}
			flush()
			if key := w.image(wordPart, c); key != "" {
				blocks = append(blocks, Block{Image: key})
			} else {
				b.WriteString("〔图片或嵌入对象无法预览〕")
			}
		default:
			for _, child := range c.children {
				walk(child)
			}
		}
	}
	walk(n)
	flush()
	return blocks
}
