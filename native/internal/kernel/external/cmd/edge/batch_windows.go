package main

import (
	"agentfusion/native/internal/kernel/execution"
	"agentfusion/native/internal/kernel/external/pagepolicy"
	"bytes"
	"encoding/csv"
	"encoding/json"
	"golang.org/x/net/html"
	"io"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

var scriptID = regexp.MustCompile("^[A-Za-z0-9_-]{1,80}$")

func soleScript(n *html.Node, id string) (string, bool) {
	var value string
	count := 0
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Namespace == "" && n.Data == "script" && attr(n, "id") == id {
			count++
			if n.FirstChild != nil && n.FirstChild.Type == html.TextNode {
				value = n.FirstChild.Data
			}
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return value, count == 1
}
func analyze(p resource, args map[string]json.RawMessage, off, limit, budget int) result {
	data := bytes.TrimPrefix(p.data, []byte{0xef, 0xbb, 0xbf})
	fmt := p.media
	keyword := strings.ToLower(str(args, "contains"))
	path, sortBy, id := str(args, "rows_path"), str(args, "sort_by"), str(args, "json_script")
	if id != "" && fmt != "text/html" {
		return nil
	}
	if fmt == "text/html" {
		doc, e := html.Parse(bytes.NewReader(data))
		if e != nil {
			return nil
		}
		if id != "" {
			if !scriptID.MatchString(id) {
				return nil
			}
			v, ok := soleScript(doc, id)
			if !ok {
				return nil
			}
			data = []byte(v)
			fmt = "application/json"
		} else {
			data = []byte(textContent(doc))
			fmt = "text/plain"
		}
	}
	var rows []any
	switch fmt {
	case "text/plain":
		if path != "" || sortBy != "" {
			return nil
		}
		s := string(data)
		r := []rune(s)
		start := min(len(r), off)
		body := string(r[start:])
		if keyword != "" {
			low := strings.ToLower(body)
			i := strings.Index(low, keyword)
			if i < 0 {
				return result{"characters": len(r), "start": -1, "text": ""}
			}
			start += max(0, utf8.RuneCountInString(low[:i])-300)
			body = string(r[start:])
		}
		return result{"characters": len(r), "start": start, "text": clipped(body, budget/5), "truncated": len(body) > budget/5}
	case "application/json":
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.UseNumber()
		var val any
		if dec.Decode(&val) != nil || dec.Decode(new(any)) != io.EOF {
			return nil
		}
		if path != "" {
			for _, k := range strings.Split(path, ".") {
				m, ok := val.(map[string]any)
				if !ok {
					return nil
				}
				val, ok = m[k]
				if !ok {
					return nil
				}
			}
		}
		var ok bool
		rows, ok = val.([]any)
		if !ok {
			rows = []any{val}
		}
	case "text/csv":
		if path != "" {
			return nil
		}
		reader := csv.NewReader(bytes.NewReader(data))
		h, e := reader.Read()
		if e == io.EOF {
			rows = []any{}
			break
		}
		if e != nil || len(h) > 256 {
			return nil
		}
		seen := map[string]bool{}
		for _, x := range h {
			if seen[x] {
				return nil
			}
			seen[x] = true
		}
		for {
			rec, e := reader.Read()
			if e == io.EOF {
				break
			}
			if e != nil || len(rows) >= 50000 {
				return nil
			}
			m := map[string]any{}
			for i, k := range h {
				m[k] = rec[i]
			}
			rows = append(rows, m)
		}
	default:
		return nil
	}
	if len(rows) > 50000 {
		return nil
	}
	if keyword != "" {
		dst := make([]any, 0, len(rows))
		for _, row := range rows {
			b, e := json.Marshal(row)
			if e != nil {
				return nil
			}
			if strings.Contains(strings.ToLower(string(b)), keyword) {
				dst = append(dst, row)
			}
		}
		rows = dst
	}
	if sortBy == "" {
		return window(rows, off, limit, budget)
	}
	col := make([]any, len(rows))
	for i, row := range rows {
		m, ok := row.(map[string]any)
		if !ok {
			continue
		}
		var f float64
		var e error
		switch n := m[sortBy].(type) {
		case json.Number:
			f, e = n.Float64()
		case string:
			f, e = strconv.ParseFloat(strings.TrimSpace(n), 64)
		default:
			continue
		}
		if e == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
			col[i] = f
		}
	}
	ranked, e := execution.RankRows(execution.M{"values": col, "offset": off, "limit": limit})
	if e != nil {
		return nil
	}
	var ordered []any
	for _, i := range ranked["indices"].([]int) {
		ordered = append(ordered, rows[i])
	}
	res := window(ordered, 0, limit, budget)
	a := min(off, len(rows))
	res["offset"] = a
	res["next_offset"] = a + len(res["rows"].([]any))
	res["total"] = len(rows)
	res["stats"] = ranked["stats"]
	return res
}
func batchRead(args map[string]json.RawMessage, fetch func(string, bool) resource) result {
	if !only(args, "urls", "offset", "limit", "contains", "sort_by", "rows_path", "json_script") {
		return nil
	}
	off, lim, ok := pageWindow(args)
	if !ok {
		return nil
	}
	for _, k := range []string{"contains", "sort_by", "rows_path", "json_script"} {
		if raw, ok := args[k]; ok {
			var s string
			if string(raw) == "null" || json.Unmarshal(raw, &s) != nil || len(s) > 256 {
				return nil
			}
		}
	}
	var urls []string
	if json.Unmarshal(args["urls"], &urls) != nil || !pagepolicy.Batch(urls) {
		return nil
	}
	out := make([]result, 0, len(urls))
	for _, u := range urls {
		p := fetch(u, true)
		row := result{"url": u, "ok": false}
		if p.url == u {
			if data := analyze(p, args, off, lim, 15000/len(urls)); data != nil {
				row["ok"] = true
				row["result"] = data
			}
		}
		out = append(out, row)
	}
	return result{"pages": out, "count": len(out)}
}
