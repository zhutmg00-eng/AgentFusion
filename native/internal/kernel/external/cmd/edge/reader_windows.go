package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"golang.org/x/net/html"
	"net/url"
	"strings"
)

type result = map[string]any
type link struct {
	Ref   string `json:"ref"`
	URL   string `json:"url"`
	Label string `json:"label"`
}
type document struct {
	dom   string
	links []link
	rows  [][]string
}

func clipped(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "")
}
func attr(n *html.Node, k string) string {
	for _, a := range n.Attr {
		if a.Namespace == "" && a.Key == k {
			return a.Val
		}
	}
	return ""
}
func deniedNode(n *html.Node) bool {
	if n.Namespace != "" {
		return true
	}
	switch n.Data {
	case "script", "style", "noscript", "template", "head", "iframe", "object", "embed", "svg", "math", "canvas", "video", "audio", "textarea", "select", "button", "input":
		return n.Type == html.ElementNode
	}
	return false
}
func textContent(n *html.Node) string {
	var b strings.Builder
	var visit func(*html.Node)
	visit = func(n *html.Node) {
		if deniedNode(n) {
			return
		}
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
			b.WriteByte(' ')
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			visit(c)
		}
	}
	visit(n)
	return strings.Join(strings.Fields(b.String()), " ")
}
func prepareDocument(p resource) ([]byte, *document) {
	u, e := url.Parse(p.url)
	if e != nil || u.Host == "" {
		return nil, nil
	}
	tree, e := html.Parse(bytes.NewReader(p.data))
	if e != nil {
		return nil, nil
	}
	d := &document{}
	prefix := rand.Text()[:8]
	var buf strings.Builder
	buf.WriteString("<!doctype html><html><body>")
	var emit func(*html.Node)
	emit = func(n *html.Node) {
		if deniedNode(n) || buf.Len() > 2<<20 {
			return
		}
		if n.Type == html.TextNode {
			buf.WriteString(html.EscapeString(n.Data))
			return
		}
		tag := ""
		if n.Type == html.ElementNode {
			switch n.Data {
			case "p", "div", "br", "span", "article", "main", "section", "h1", "h2", "h3", "h4", "h5", "h6", "ul", "ol", "li", "b", "em", "pre", "table", "thead", "tbody", "tfoot", "tr", "th", "td", "a":
				tag = n.Data
			}
		}
		if tag != "" {
			buf.WriteString("<" + tag)
			if tag == "a" && len(d.links) < 40 {
				h := attr(n, "href")
				t, e := u.Parse(h)
				if h != "" && e == nil && t.User == nil && strings.EqualFold(t.Scheme, u.Scheme) && strings.EqualFold(t.Host, u.Host) && t.Fragment == "" && len(t.String()) <= 512 {
					ref := fmt.Sprintf("%s-%d", prefix, len(d.links)+1)
					d.links = append(d.links, link{ref, t.String(), clipped(textContent(n), 128)})
					buf.WriteString(" data-af-ref=\"" + ref + "\"")
				}
			}
			if tag == "tr" && len(d.rows) < 50000 {
				var row []string
				for c := n.FirstChild; c != nil && len(row) < 256; c = c.NextSibling {
					if c.Type == html.ElementNode && (c.Data == "td" || c.Data == "th") {
						row = append(row, clipped(textContent(c), 4096))
					}
				}
				if len(row) > 0 {
					d.rows = append(d.rows, row)
				}
			}
			buf.WriteByte('>')
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			emit(c)
		}
		if tag != "" && tag != "br" {
			buf.WriteString("</" + tag + ">")
		}
	}
	emit(tree)
	buf.WriteString("</body></html>")
	if buf.Len() > 2<<20 {
		return nil, nil
	}
	return []byte(buf.String()), d
}
func (d *document) snapshot() result {
	return result{"dom": excerpt(d.dom, 0, 8192), "truncated": len(d.dom) > 8192, "links": d.links}
}
func pageWindow(m map[string]json.RawMessage) (offset, limit int, ok bool) {
	limit = 10
	if raw, p := m["offset"]; p {
		if string(raw) == "null" || json.Unmarshal(raw, &offset) != nil {
			return 0, 0, false
		}
	}
	if raw, p := m["limit"]; p {
		if string(raw) == "null" || json.Unmarshal(raw, &limit) != nil {
			return 0, 0, false
		}
	}
	return offset, limit, offset >= 0 && offset <= 2<<20 && limit >= 1 && limit <= 100
}
func str(m map[string]json.RawMessage, k string) string {
	var s string
	_ = json.Unmarshal(m[k], &s)
	return s
}
func only(m map[string]json.RawMessage, keys ...string) bool {
	for k := range m {
		ok := false
		for _, x := range keys {
			if k == x {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	return true
}
func window[T any](rows []T, start, count, budget int) result {
	a := min(start, len(rows))
	end := min(a+count, len(rows))
	out := make([]any, 0, end-a)
	used := 0
	trunc := false
	for _, x := range rows[a:end] {
		b, e := json.Marshal(x)
		if e != nil {
			break
		}
		if used+len(b) > budget {
			trunc = true
			if len(out) == 0 {
				out = append(out, result{"preview": clipped(string(b), budget/5), "truncated": true})
			}
			break
		}
		used += len(b)
		out = append(out, x)
	}
	return result{"total": len(rows), "offset": a, "next_offset": a + len(out), "rows": out, "truncated": trunc}
}
func handle(r request, current **document, fetch func(string, bool) resource) result {
	open := func(raw string) result {
		*current = nil
		p := fetch(raw, false)
		if p.media != "text/html" {
			return nil
		}
		clean, d := prepareDocument(p)
		if d == nil {
			return nil
		}
		d.dom = render(clean)
		if d.dom == "" {
			return nil
		}
		*current = d
		return d.snapshot()
	}
	d := *current
	switch r.Name {
	case "browser_open":
		if len(r.Args) == 1 && str(r.Args, "url") != "" {
			return open(str(r.Args, "url"))
		}
	case "browser_snapshot":
		if d != nil && len(r.Args) == 0 {
			return d.snapshot()
		}
	case "browser_click":
		if d != nil && len(r.Args) == 2 {
			ref, u := str(r.Args, "ref"), str(r.Args, "url")
			for _, x := range d.links {
				if ref == x.Ref && u == x.URL {
					return open(u)
				}
			}
		}
	case "browser_find":
		if q := str(r.Args, "text"); d != nil && len(r.Args) == 1 && q != "" {
			i := strings.Index(d.dom, q)
			a := result{"found": i >= 0}
			if i >= 0 {
				a["match"] = excerpt(d.dom, i, len(q)+512)
			}
			return a
		}
	case "browser_table_rows":
		if d != nil && only(r.Args, "offset", "limit") {
			a, b, ok := pageWindow(r.Args)
			if ok {
				return window(d.rows, a, b, 8192)
			}
		}
	case "browser_read_pages":
		return batchRead(r.Args, fetch)
	case "browser_close":
		if len(r.Args) == 0 {
			*current = nil
			return result{"closed": true}
		}
	}
	return nil
}
