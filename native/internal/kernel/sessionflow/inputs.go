package sessionflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Immutable, per-session inputs are committed in the same SQLite record as the
// create reservation. No attachment path is resolved on the host filesystem.
type privateInput struct {
	ID, Path, Content, Description, Updated string
	BinaryData                              []byte `json:",omitempty"`
}

func (f privateInput) bytes() []byte {
	if f.BinaryData != nil {
		return f.BinaryData
	}
	return []byte(f.Content)
}

var inputExt = regexp.MustCompile("(?i)\\.(txt|md|csv|json|ya?ml|log)$")
var invalidInputName = regexp.MustCompile("[\\\\/\\x00-\\x1f]")
var sanitizeInputName = regexp.MustCompile("[<>:\"|?*]")

func jsLen(v string) int {
	n := 0
	for _, c := range v {
		n++
		if c > 0xffff {
			n++
		}
	}
	return n
}
func jsTrim(v string) string {
	return strings.TrimFunc(v, func(c rune) bool { return unicode.IsSpace(c) && c != 0x85 || c == '\ufeff' })
}
func collectInputs(b M) (docs []privateInput, markdown string, err error) {
	if x := b["inputs"]; x != nil {
		entries, ok := x.([]any)
		if !ok || len(entries) > 3 {
			return nil, "", bad(400, "最多三份文本资料")
		}
		for i, x := range entries {
			m := o(x)
			name, nok := m["name"].(string)
			content, cok := m["content"].(string)
			if !nok || !cok || jsLen(name) > 180 || invalidInputName.MatchString(name) || !inputExt.MatchString(name) || len(content) > 100*1024 {
				return nil, "", bad(400, "资料须有有效文本文件名；每份限 100 KiB")
			}
			if e := checkedKeys(m, "name", "content"); e != nil {
				return nil, "", e
			}
			docs = append(docs, privateInput{id(""), fmt.Sprintf("inputs/%d-%s", i+1, sanitizeInputName.ReplaceAllString(name, "_")), content, "任务输入资料", now(), nil})
		}
	}
	if val, ok := b["markdown_input"]; ok {
		t, yes := val.(string)
		if !yes || jsTrim(t) == "" || len(t) > 2_000_000 {
			return nil, "", bad(400, "长文本须为非空文本，最多 2 MB")
		}
		md := privateInput{id(""), "inputs/" + id("") + "/长文本.md", t, "输入的长文本", now(), nil}
		docs = append(docs, md)
		markdown = md.ID
	}
	return
}
func inputTitle(text string, docs []privateInput, markdown string) string {
	if text == "" && markdown == "" {
		if len(docs) > 0 {
			return fmt.Sprintf("已添加 %d 份资料", len(docs))
		}
		return ""
	}
	if text == "" {
		a := []rune(jsTrim(docs[len(docs)-1].Content))
		text = string(a[:min(256, len(a))])
	}
	src := []rune(text)
	end := len(src)
	for i, r := range src {
		if strings.ContainsRune("\r\n。！？!?", r) || (r == '.' && (i+1 == len(src) || unicode.IsSpace(src[i+1]))) {
			end = i
			break
		}
	}
	first := jsTrim(string(src[:end]))
	if first == "" {
		first = strings.Join(strings.Fields(text), " ")
	}
	a := []rune(first)
	return string(a[:min(44, len(a))])
}
func markdownInstruction(text, fid string) (string, string) {
	purpose := "这是本轮的完整用户输入。"
	prefix := ""
	if text != "" {
		prefix = text + "\n\n"
		purpose = "这是本轮附带的资料。"
	}
	return prefix + purpose + "请用 task_file_read 读取长文本.md（file_id: " + fid + "），按 next 分页读完再处理。", prefix + "长文本.md · " + fid
}
func (f privateInput) meta() M {
	return M{"file_id": f.ID, "name": path.Base(f.Path), "path": f.Path, "tags": []string{"input"}, "description": f.Description, "updated_at": f.Updated}
}
func findInput(r record, fid string) (privateInput, bool) {
	for _, f := range r.Inputs {
		if f.ID == fid {
			return f, true
		}
	}
	return privateInput{}, false
}
func inputPreview(sid string, f privateInput) M {
	m := f.meta()
	m["session_id"] = sid
	if f.BinaryData != nil {
		m["binary"] = true
		m["size"] = len(f.BinaryData)
		m["content"] = ""
		m["truncated"] = false
		return m
	}
	m["binary"] = false
	m["size"] = len(f.Content)
	n := min(len(f.Content), 200000)
	m["content"] = strings.ToValidUTF8(f.Content[:n], string(utf8.RuneError))
	m["truncated"] = n < len(f.Content)
	return m
}
func inputSpecs() []any {
	return []any{
		spec("task_file_list", "列出当前会话任务文件的 file_id、逻辑路径和标签；不读取内容。", M{}, []string{}...),
		spec("task_file_read", "按精确 file_id 只读本会话文件；按 next 分页，列以 Unicode 码点计。", M{"file_id": M{"type": "string"}, "start_line": M{"type": "integer", "minimum": 1}, "line_count": M{"type": "integer", "minimum": 1, "maximum": 100}, "start_column": M{"type": "integer", "minimum": 1}, "contains": M{"type": "string"}}, "file_id"),
	}
}
func positiveArg(m M, key string, def, top int) (int, error) {
	x, ok := m[key]
	if !ok || x == nil {
		return def, nil
	}
	switch n := x.(type) {
	case float64:
		if n >= 1 && n <= float64(top) && n == float64(int(n)) {
			return int(n), nil
		}
	case int:
		if n >= 1 && n <= top {
			return n, nil
		}
	}
	return 0, errors.New(key + " 须为范围内的正整数")
}
func privatePage(f privateInput, args M) (string, error) {
	if f.BinaryData != nil {
		return "", errors.New("二进制归档仅支持下载，不能作为文本自动提交给模型")
	}
	if e := checkedKeys(args, "file_id", "start_line", "line_count", "start_column", "contains"); e != nil {
		return "", e
	}
	l, e := positiveArg(args, "start_line", 1, 9007199254740991)
	if e != nil {
		return "", e
	}
	col, e := positiveArg(args, "start_column", 1, 9007199254740991)
	if e != nil {
		return "", e
	}
	count, e := positiveArg(args, "line_count", 60, 100)
	if e != nil {
		return "", e
	}
	filter := ""
	if q := args["contains"]; q != nil {
		var ok bool
		filter, ok = q.(string)
		if !ok || jsLen(filter) > 160 || strings.ContainsAny(filter, "\r\n") || filter != "" && col != 1 {
			return "", errors.New("contains 无效")
		}
	}
	lines := strings.Split(strings.ReplaceAll(strings.ReplaceAll(f.Content, "\r\n", "\n"), "\r", "\n"), "\n")
	var rows []string
	var next M
	firstLine, lastLine, used := 0, 0, 0
	partialMatch := false
	for i := l - 1; i < len(lines); i++ {
		line := lines[i]
		if filter != "" && !strings.Contains(line, filter) {
			continue
		}
		start := 0
		if i == l-1 {
			start = col - 1
		}
		step := M{"start_line": i + 1, "start_column": start + 1}
		if filter != "" {
			step["contains"] = filter
		}
		if len(rows) >= count || used >= 6000 {
			next = step
			break
		}
		chars := []rune(line)
		if start > len(chars) {
			return "", errors.New("start_column 超过行长度")
		}
		prefix := ""
		if filter != "" {
			prefix = fmt.Sprintf("[%d] ", i+1)
		}
		budget := 6000 - used - len(prefix) - 1
		if budget < 2 || filter != "" && budget < 2*(jsLen(filter)+110) {
			next = step
			break
		}
		take := len(chars) - start
		if jsLen(line) > budget {
			if filter != "" {
				start = max(0, utf8.RuneCountInString(line[:strings.Index(line, filter)])-100)
			}
			take = min(len(chars)-start, budget/2)
		}
		part := prefix + string(chars[start:start+take])
		rows = append(rows, part)
		used += 1 + jsLen(part)
		if firstLine == 0 {
			firstLine = i + 1
		}
		lastLine = i + 1
		if filter != "" {
			partialMatch = partialMatch || start > 0 || start+take < len(chars)
		} else if start+take < len(chars) {
			next = M{"start_line": i + 1, "start_column": start + take + 1}
			break
		}
	}
	scope := "此范围无匹配"
	if firstLine > 0 {
		scope = fmt.Sprintf("第 %d–%d 行", firstLine, lastLine)
	}
	result := fmt.Sprintf("文件 %s（file_id=%s，共 %d 行）；%s。\n\n%s", f.Path, f.ID, len(lines), scope, strings.Join(rows, "\n"))
	if next != nil {
		next["file_id"] = f.ID
		j, _ := json.Marshal(next)
		result += "\n\n未读完；继续使用 task_file_read(" + string(j) + ")。"
	}
	if partialMatch {
		result += "\n部分匹配行过长，只显示命中附近；要读完整行请去掉 contains 并用该行 start_line。"
	}
	return result, nil
}
func (v *Server) readTaskInput(ctx context.Context, sid, tid string, call M) M {
	args := o(call["args"])
	v.mu.Lock()
	r := v.records[sid]
	v.mu.Unlock()
	if ctx.Err() != nil || r.Active != tid || len(r.Inputs) == 0 {
		return toolResult(call, "本会话未启用输入资料读取。", true)
	}
	if call["name"] == "task_file_list" {
		if len(args) > 0 {
			return toolResult(call, "task_file_list 不接受参数。", true)
		}
		j, _ := json.Marshal(filesOf(r))
		return toolResult(call, string(j), false)
	}
	fid := s(args["file_id"])
	f, ok := findInput(r, fid)
	if !ok {
		for _, out := range r.Files {
			if out.ID == fid {
				f = privateInput{ID: fid, Path: out.Name, Content: out.Content}
				ok = true
				break
			}
		}
	}
	if !ok {
		return toolResult(call, "本会话找不到 file_id。请使用 task_file_list 核对。", true)
	}
	text, e := privatePage(f, args)
	if e != nil {
		return toolResult(call, e.Error(), true)
	}
	return toolResult(call, text, false)
}
