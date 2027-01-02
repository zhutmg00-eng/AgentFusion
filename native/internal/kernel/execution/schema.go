package execution

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"
)

func schema(n string) M {
	p := M{"path": M{"type": "string", "pattern": "\\S"}}
	req := []string{"path"}
	switch n {
	case "read":
		p["offset"] = M{"type": "integer", "minimum": 1}
		p["limit"] = M{"type": "integer", "minimum": 1}
	case "read_document":
		p["start_page"] = M{"type": "integer", "minimum": 1}
		p["end_page"] = M{"type": "integer", "minimum": 1}
		p["entry"] = M{"type": "string"}
		p["mode"] = M{"type": "string", "enum": []any{"text", "render"}}
	case "grep", "find":
		req = []string{"pattern"}
		p["limit"] = M{"type": "integer", "minimum": 1, "maximum": 100000}
		if n == "find" {
			p["pattern"] = M{"type": "string", "pattern": "\\S"}
		} else {
			p["pattern"] = M{"type": "string", "minLength": 1}
			p["glob"] = M{"type": "string"}
			p["ignoreCase"] = M{"type": "boolean"}
			p["literal"] = M{"type": "boolean"}
			p["context"] = M{"type": "integer", "minimum": 0, "maximum": 50}
		}
	case "ls":
		req = []string{}
		p["limit"] = M{"type": "integer", "minimum": 1, "maximum": 100000}
	case "write":
		p["content"] = M{"type": "string"}
		req = append(req, "content")
	case "edit":
		p["edits"] = M{"type": "array", "minItems": 1, "items": M{"type": "object", "required": []string{"oldText", "newText"}, "additionalProperties": false, "properties": M{"oldText": M{"type": "string", "minLength": 1}, "newText": M{"type": "string"}}}}
		req = append(req, "edits")
	}
	return M{"type": "object", "additionalProperties": false, "properties": p, "required": req}
}
func intArg(v any) (int, bool) {
	switch x := v.(type) {
	case int:
		if x > 0 && uint64(x) <= 9007199254740991 {
			return x, true
		}
	case float64:
		if x > 0 && x <= 9007199254740991 && math.Trunc(x) == x {
			return int(x), true
		}
	case json.Number:
		n, e := x.Int64()
		if e == nil && n >= 1 && n <= 9007199254740991 {
			return int(n), true
		}
	case string:
		n, e := strconv.ParseInt(x, 10, 64)
		if e == nil && strconv.FormatInt(n, 10) == x && n >= 1 && n <= 9007199254740991 {
			return int(n), true
		}
	}
	return 0, false
}

// Parse the sole documented string container (edit.edits) before approval.
// Reject duplicate keys, including equivalent escaped keys, at every depth.
func strictToken(d *json.Decoder, depth int) (any, error) {
	if depth > 16 {
		return nil, errors.New("JSON nesting limit")
	}
	t, e := d.Token()
	if e != nil {
		return nil, e
	}
	switch t {
	case json.Delim('{'):
		m := M{}
		for d.More() {
			k, e := d.Token()
			if e != nil {
				return nil, e
			}
			key, ok := k.(string)
			if !ok {
				return nil, errors.New("invalid JSON key")
			}
			if _, ok = m[key]; ok {
				return nil, errors.New("duplicate JSON key")
			}
			m[key], e = strictToken(d, depth+1)
			if e != nil {
				return nil, e
			}
		}
		_, e = d.Token()
		return m, e
	case json.Delim('['):
		a := []any{}
		for d.More() {
			v, e := strictToken(d, depth+1)
			if e != nil {
				return nil, e
			}
			a = append(a, v)
		}
		_, e = d.Token()
		return a, e
	}
	return t, nil
}
func validate(n string, a M) error {
	if n == "edit" {
		_, has := a["edits"]
		if !has {
			old, o := a["oldText"].(string)
			newText, v := a["newText"].(string)
			if o && v {
				delete(a, "oldText")
				delete(a, "newText")
				a["edits"] = []any{M{"oldText": old, "newText": newText}}
			}
		}
		if str, ok := a["edits"].(string); ok {
			if len(str) > 8<<20 || !utf8.ValidString(str) {
				return errors.New("edits JSON 无效")
			}
			d := json.NewDecoder(strings.NewReader(str))
			d.UseNumber()
			v, e := strictToken(d, 0)
			if e != nil {
				return errors.New("edits JSON 无效或不明确")
			}
			if _, e = d.Token(); e != io.EOF {
				return errors.New("edits JSON 尾部包含多余内容")
			}
			a["edits"] = v
		}
		if obj, ok := a["edits"].(map[string]any); ok {
			a["edits"] = []any{obj}
		}
	}
	fields := schema(n)["properties"].(map[string]any)
	for k := range a {
		if _, ok := fields[k]; !ok {
			return fmt.Errorf("参数校验失败：未定义字段 %s", k)
		}
	}
	path, has := a["path"].(string)
	if _, given := a["path"]; (n != "ls" && n != "grep" && n != "find") || given {
		if !has || strings.TrimSpace(path) == "" || len(path) > 32768 {
			return errors.New("参数校验失败：path 必须为非空路径")
		}
	}
	for _, k := range []string{"offset", "limit", "start_page", "end_page"} {
		if v, ok := a[k]; ok {
			num, yes := intArg(v)
			if !yes || n == "ls" && num > 100000 {
				return fmt.Errorf("参数校验失败：%s 应为正整数", k)
			}
			a[k] = num
		}
	}
	if n == "read_document" {
		if mode, ok := a["mode"].(string); ok && mode != "" && mode != "text" && mode != "render" {
			return errors.New("参数校验失败：mode 必须为 text 或 render")
		}
		if sp, ok1 := a["start_page"].(int); ok1 {
			if ep, ok2 := a["end_page"].(int); ok2 && ep < sp {
				return errors.New("参数校验失败：end_page 不能小于 start_page")
			}
		}
	}
	if n == "write" {
		s, ok := a["content"].(string)
		if !ok || len(s) > 16<<20 || !utf8.ValidString(s) {
			return errors.New("content 应为不超过 16 MiB 的 UTF-8 文本")
		}
	}
	if n == "edit" {
		a, ok := a["edits"].([]any)
		if !ok || len(a) == 0 || len(a) > 1024 {
			return errors.New("edits 需要 1 至 1024 条替换")
		}
		for _, v := range a {
			o, ok := v.(map[string]any)
			old, o1 := o["oldText"].(string)
			_, o2 := o["newText"].(string)
			if !ok || len(o) != 2 || !o1 || !o2 || old == "" {
				return errors.New("每条 edit 需要唯一、非空 oldText 和字符串 newText")
			}
		}
	}
	return nil
}
