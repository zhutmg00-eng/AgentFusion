package execution

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

type entry struct {
	path, local string
	dir         bool
}

func (x *Executor) walk(ctx context.Context, root string, dirs bool) ([]entry, bool, error) {
	st, e := x.root.Lstat(root)
	if e != nil {
		return nil, false, e
	}
	if !st.IsDir() {
		return []entry{{root, filepath.Base(root), false}}, false, nil
	}
	var out []entry
	stack := []string{root}
	for len(stack) > 0 {
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		p := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		f, e := x.root.Open(p)
		if e != nil {
			continue
		}
		items, e := f.ReadDir(20001)
		f.Close()
		if e != nil && e != io.EOF {
			continue
		}
		sort.Slice(items, func(i, j int) bool { return items[i].Name() < items[j].Name() })
		for i, d := range items {
			if len(out) >= 20000 || i >= 20000 {
				return out, true, nil
			}
			n := d.Name()
			full := filepath.Join(p, n)
			rel, _ := filepath.Rel(root, full)
			en := entry{full, filepath.ToSlash(rel), d.IsDir()}
			if d.IsDir() {
				if strings.EqualFold(n, ".git") || strings.EqualFold(n, ".agentfusion") || strings.EqualFold(n, "node_modules") {
					continue
				}
				if dirs {
					out = append(out, en)
				}
				stack = append(stack, full)
			} else if d.Type().IsRegular() {
				out = append(out, en)
			}
		}
	}
	return out, false, nil
}
func glob(raw string) (*regexp.Regexp, error) {
	p := strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/"), "./")
	if p == "" || len(p) > 8192 {
		return nil, fmt.Errorf("无效 glob")
	}
	variants := []string{p}
	for n := 0; n < len(variants); {
		s := variants[n]
		l := strings.IndexByte(s, '{')
		if l < 0 {
			n++
			continue
		}
		h := strings.IndexByte(s[l:], '}')
		if h < 0 {
			n++
			continue
		}
		h += l
		alts := strings.Split(s[l+1:h], ",")
		if len(alts) < 2 || strings.ContainsAny(s[l+1:h], "{}") {
			n++
			continue
		}
		if len(variants)+len(alts)-1 > 64 {
			return nil, fmt.Errorf("glob 替代项超过限制")
		}
		variants[n] = s[:l] + alts[0] + s[h+1:]
		for _, a := range alts[1:] {
			variants = append(variants, s[:l]+a+s[h+1:])
		}
	}
	var regex []string
	for _, p := range variants {
		var b strings.Builder
		b.WriteString("^")
		if !strings.Contains(p, "/") {
			b.WriteString("(.*/)?")
		}
		rr := []rune(p)
		for i := 0; i < len(rr); i++ {
			switch rr[i] {
			case '*':
				j := i + 1
				for j < len(rr) && rr[j] == '*' {
					j++
				}
				if j-i == 1 {
					b.WriteString("[^/]*")
				} else if j < len(rr) && rr[j] == '/' {
					b.WriteString("([^/]+/)*")
					j++
				} else {
					b.WriteString(".*")
				}
				i = j - 1
			case '?':
				b.WriteString("[^/]")
			case '[':
				j := i + 1
				for j < len(rr) && rr[j] != ']' {
					j++
				}
				if j < len(rr) && j > i+1 {
					cl := string(rr[i+1 : j])
					if strings.HasPrefix(cl, "!") {
						cl = "^" + cl[1:]
					}
					b.WriteString("[" + cl + "]")
					i = j
				} else {
					b.WriteString("\\[")
				}
			default:
				b.WriteString(regexp.QuoteMeta(string(rr[i])))
			}
		}
		b.WriteString("$")
		regex = append(regex, b.String())
	}
	return regexp.Compile("(" + strings.Join(regex, "|") + ")")
}
func opt(a M, k string, f int) int {
	if n, ok := a[k].(int); ok {
		return n
	}
	if n, ok := num(a[k]); ok {
		return int(n)
	}
	return f
}
func (x *Executor) search(ctx context.Context, r Request, rel string) M {
	find := r.Name == "find"
	entries, walkCut, e := x.walk(ctx, rel, find)
	if ctx.Err() != nil {
		return cancelled(r)
	}
	if e != nil {
		return x.ioerror(r, e, rel)
	}
	pat := r.Args["pattern"].(string)
	if len(pat) > 8192 {
		return failure(r, "arguments", "搜索模式超过长度上限", false)
	}
	var filePat, matcher *regexp.Regexp
	if find {
		filePat, e = glob(pat)
	} else {
		if g, ok := r.Args["glob"].(string); ok && strings.TrimSpace(g) != "" {
			filePat, e = glob(g)
		}
		if e == nil {
			re := pat
			if r.Args["literal"] == true {
				re = regexp.QuoteMeta(re)
			}
			if r.Args["ignoreCase"] == true {
				re = "(?i)" + re
			}
			matcher, e = regexp.Compile(re)
		}
	}
	if e != nil {
		return failure(r, "arguments", "该搜索表达式不受支持或无效。", true)
	}
	var lines []string
	found, scanned, binaryCount := 0, 0, 0
	limit := opt(r.Args, "limit", 100)
	if find {
		limit = opt(r.Args, "limit", 1000)
	}
	ctxSize := opt(r.Args, "context", 0)
	limited := false
	previous := ""
	lastNo := -1
	outBytes := 0
	for _, ent := range entries {
		if ctx.Err() != nil {
			return cancelled(r)
		}
		p := filepath.ToSlash(ent.path)
		local := ent.local
		if find && len(entries) == 1 && ent.path == rel {
			local = p
		}
		if filePat != nil && !filePat.MatchString(local) {
			continue
		}
		if find {
			if ent.dir {
				p += "/"
			}
			lines = append(lines, p)
			continue
		}
		f, e := x.root.Open(ent.path)
		if e != nil {
			continue
		}
		st, e := f.Stat()
		if e != nil || !st.Mode().IsRegular() || st.Size() > 8<<20 || !singleLink(f, st) {
			f.Close()
			continue
		}
		b, e := io.ReadAll(io.LimitReader(f, (8<<20)+1))
		f.Close()
		if e != nil || len(b) > 8<<20 {
			continue
		}
		if bytes.IndexByte(b[:min(4096, len(b))], 0) >= 0 || !utf8.Valid(b) {
			binaryCount++
			continue
		}
		scanned++
		txt := strings.Split(normalLF(string(b)), "\n")
		include := map[int]bool{}
		for i, l := range txt {
			if i%1024 == 0 && ctx.Err() != nil {
				return cancelled(r)
			}
			if !matcher.MatchString(l) {
				continue
			}
			if found >= limit {
				limited = true
				break
			}
			found++
			for j := max(0, i-ctxSize); j <= min(len(txt)-1, i+ctxSize); j++ {
				include[j] = include[j] || j == i
			}
		}
		var idx []int
		for i := range include {
			idx = append(idx, i)
		}
		sort.Ints(idx)
		for _, i := range idx {
			if ctxSize > 0 && len(lines) > 0 && (previous != p || lastNo != i) {
				lines = append(lines, "--")
			}
			sep := "-"
			if include[i] {
				sep = ":"
			}
			s := txt[i]
			if utf8.RuneCountInString(s) > 2000 {
				s = string([]rune(s)[:2000]) + "…"
			}
			line := fmt.Sprintf("%s%s%d: %s", p, sep, i+1, s)
			outBytes += len(line) + 1
			if outBytes > 1<<20 {
				return failure(r, "environment", "搜索输出超过 1 MiB，请缩小范围。", true)
			}
			lines = append(lines, line)
			previous = p
			lastNo = i + 1
		}
		if limited {
			break
		}
	}
	var text string
	var details M
	if find {
		sort.Strings(lines)
		limited = len(lines) > limit
		if limited {
			lines = lines[:limit]
		}
		details = M{"pattern": pat, "count": len(lines), "truncated": limited || walkCut}
		text = strings.Join(lines, "\n")
		if text == "" {
			text = "未找到匹配的文件：" + pat
		}
		if limited {
			text += fmt.Sprintf("\n\n[已达上限 %d 条结果，输出被截断：可提高 limit 或缩小 path]", limit)
		}
		if walkCut {
			text += "\n\n[目录过大：仅扫描了前 20000 个条目]"
		}
	} else {
		details = M{"pattern": pat, "matches": found, "filesSearched": scanned, "truncated": limited || walkCut, "skippedBinary": binaryCount}
		text = strings.Join(lines, "\n")
		if found == 0 {
			text = "未找到匹配：" + pat
		}
		if limited {
			text += fmt.Sprintf("\n\n[已返回前 %d 条匹配，结果被截断：可提高 limit 或缩小 path/glob]", limit)
		}
		if walkCut {
			text += "\n\n[目录过大：仅扫描了前 20000 个文件]"
		}
	}
	out := result(r.CallID, r.Name, text)
	out["details"] = details
	return out
}
