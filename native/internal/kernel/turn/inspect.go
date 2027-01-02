package turn

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
	"unicode"
)

// InspectBatch is the side-effect-free M09a desktop callback. It receives only
// call positions, IDs, names, outer argument types and optional punctuation
// skeletons. It never needs tool argument values, assistant text or credentials.
// Contract errors stop the turn. Model batch errors may use the bounded repair budget.
func InspectBatch(p Object) (Object, error) {
	calls, ok := p["calls"].([]any)
	if !ok {
		if xs, yes := p["calls"].([]Object); yes {
			calls = arr(xs)
			ok = true
		}
	}
	id := str(p["turnID"])
	step, okStep := indexOf(p["step"])
	stop := str(p["stopReason"])
	if !ok || !okStep || step < 1 || strings.TrimSpace(id) == "" || len(calls) > 33 {
		return nil, errors.New("turn.inspect.v1: invalid envelope")
	}
	result := Object{"valid": true, "error": "", "truncated": false, "calls": []Object{}}
	projected := make([]Object, 0, len(calls))
	seen := map[string]bool{}
	prev := -1
	fail := func(s string) {
		if result["valid"] == true {
			result["valid"] = false
			result["error"] = s
		}
	}
	var evidence []string
	for i, v := range calls {
		c := obj(v)
		idx, ok := indexOf(c["index"])
		name := trimJS(str(c["name"]))
		cid := trimJS(str(c["id"]))
		kind, parse, shape := str(c["argsType"]), str(c["parseError"]), str(c["structure"])
		if !ok || idx <= prev || (kind != "object" && kind != "missing" && kind != "invalid") || (parse != "none" && parse != "other" && parse != "syntax") || len(shape) > 65536 {
			return nil, errors.New("turn.inspect.v1: invalid call projection")
		}
		prev = idx
		// Preserve the old adapter's last-call-first truncation verdict.
		ev := ""
		if shape != "" {
			if openShape(shape) {
				ev = "raw"
			}
		} else if parse == "syntax" {
			ev = "syntax"
		}
		evidence = append(evidence, ev)
		if stop == "length" {
			fail("工具调用被截断")
		}
		if i >= 32 {
			fail("单步工具调用超过 32 个")
		}
		if cid == "" {
			cid = fmt.Sprintf("call_%s_%d_%d", id, step, i)
		}
		if seen[cid] {
			fail("工具调用 ID 重复")
		}
		seen[cid] = true
		if name == "" {
			fail("缺少工具名")
		}
		if kind == "invalid" || parse != "none" {
			fail(fmt.Sprintf("第 %d 个工具 %s 的参数必须是完整的 JSON 对象", i+1, capName(name)))
		}
		projected = append(projected, Object{"index": idx, "name": name, "id": cid})
	}
	if len(calls) == 0 && stop == "tool_calls" {
		fail("模型没有返回完整的工具调用")
	}
	if len(evidence) > 0 {
		ev := evidence[len(evidence)-1]
		if ev == "" && stop == "length" {
			ev = "length"
		}
		if ev == "" {
			for _, e := range evidence[:len(evidence)-1] {
				if e != "" {
					ev = e
					break
				}
			}
		}
		result["truncated"] = ev == "length" || ev == "raw"
	}
	if result["valid"] == true {
		result["calls"] = projected
	}
	return result, nil
}

func indexOf(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, n >= 0
	case int64:
		return int(n), n >= 0 && n <= math.MaxInt32
	case float64:
		if n >= 0 && n <= math.MaxInt32 && math.Trunc(n) == n {
			return int(n), true
		}
	}
	return 0, false
}

// ECMAScript trim: FEFF is whitespace, U+0085 is not.
func trimJS(s string) string {
	return strings.TrimFunc(s, func(r rune) bool { return r == 0xfeff || (r != 0x85 && unicode.IsSpace(r)) })
}
func capName(s string) string {
	a := []rune(s)
	if len(a) > 80 {
		return string(a[:80])
	}
	return s
}
func openShape(s string) bool {
	stack := []byte{}
	quoted, escaped := false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quoted {
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				quoted = false
			}
			continue
		}
		if c == '"' {
			quoted = true
			continue
		}
		switch c {
		case '{', '[', '(':
			stack = append(stack, c)
		case '}', ']', ')':
			if len(stack) == 0 {
				return true
			}
			top := stack[len(stack)-1]
			if (c == '}' && top != '{') || (c == ']' && top != '[') || (c == ')' && top != '(') {
				return true
			}
			stack = stack[:len(stack)-1]
		}
	}
	return quoted || len(stack) > 0
}

var syntaxError = regexp.MustCompile(`(?i)json|unexpected end|unterminated|unexpected token|expected`)

// inspectMessage adapts the same M09a verdict to an in-process Go run. args
// and non-tool content remain on the dispatcher and never make a round trip.
func inspectMessage(m Object, turnID string, step int) ([]any, []Object, error, bool) {
	src := blocks(m["content"])
	calls := []Object{}
	for i, v := range src {
		b := obj(v)
		if b["type"] != "tool_call" {
			continue
		}
		kind := "object"
		if _, ok := b["args"]; !ok {
			kind = "missing"
		} else if obj(b["args"]) == nil {
			kind = "invalid"
		}
		parse := "none"
		if err := str(b["argumentsError"]); err != "" {
			parse = "other"
			if syntaxError.MatchString(err) && !strings.Contains(err, "不是 JSON 对象") {
				parse = "syntax"
			}
		}
		p := Object{"index": i, "id": str(b["id"]), "name": str(b["name"]), "argsType": kind, "parseError": parse}
		raw, yes := b["argumentsRaw"].(string)
		if !yes {
			raw = str(b["rawArguments"])
		}
		if raw != "" {
			// One constant-size v1 marker. Preserve absent vs present-closed.
			p["structure"] = "x"
			if openShape(raw) {
				p["structure"] = "{"
			}
		}
		calls = append(calls, p)
		if len(calls) == 33 {
			break
		}
	}
	verdict, e := InspectBatch(Object{"turnID": turnID, "step": step, "stopReason": m["stopReason"], "calls": calls})
	if e != nil {
		return nil, nil, e, false
	}
	trunc := verdict["truncated"] == true
	if verdict["valid"] != true {
		return nil, nil, errors.New(str(verdict["error"])), trunc
	}
	content := append([]any{}, src...)
	dispatched := []Object{}
	for _, v := range verdict["calls"].([]Object) {
		i := v["index"].(int)
		block := copyObj(obj(content[i]))
		args := obj(block["args"])
		if args == nil {
			args = Object{}
		}
		block["id"], block["name"], block["args"] = v["id"], v["name"], args
		content[i] = block
		dispatched = append(dispatched, Object{"id": v["id"], "name": v["name"], "args": args})
	}
	return content, dispatched, nil, trunc
}
