// Package toolimages mirrors the model-bound image projection. It never mutates history.
package toolimages

import (
	"math"
	"regexp"
	"strconv"
	"strings"
)

const (
	maxImages     = 4
	maxImageBytes = 4 * 1024 * 1024
	maxBatchBytes = 8 * 1024 * 1024
)

var validBase64 = regexp.MustCompile("^[A-Za-z0-9+/]+={0,2}$")

type object = map[string]any

func note(reason string) object {
	return object{"type": "text", "text": "\n[图片未发送：" + reason + "，请勿推测画面内容。]\n"}
}
func blocks(v any) []any {
	switch a := v.(type) {
	case []any:
		return a
	case []map[string]any:
		b := make([]any, len(a))
		for i := range a {
			b[i] = a[i]
		}
		return b
	}
	return nil
}
func HasImage(content any) bool {
	for _, v := range blocks(content) {
		if b, ok := v.(object); ok && b["type"] == "image" {
			return true
		}
	}
	return false
}
func positive(v any) bool {
	switch x := v.(type) {
	case float64:
		return x > 0 && !math.IsNaN(x)
	case int:
		return x > 0
	case string:
		n, e := strconv.ParseFloat(x, 64)
		return e == nil && n > 0
	}
	return false
}
func str(v any, def string) string {
	s, ok := v.(string)
	if ok && s != "" {
		return s
	}
	return def
}

// InputMessages returns JSON-decoded kernel messages for one provider request.
// The last assistant divides persisted tool screenshots from the active batch.
// User uploads are not included in the tool screenshot size/count budget.
func InputMessages(request, model object) []object {
	msgs := blocks(request["messages"])
	last := -1
	for i, v := range msgs {
		if m, ok := v.(object); ok && m["role"] == "assistant" {
			last = i
		}
	}
	input := model["input"]
	if input == nil {
		if mo, ok := model["modalities"].(object); ok {
			input = mo["input"]
		}
	}
	vision := false
	var inputs []string
	declared := false
	switch a := input.(type) {
	case []any:
		declared = true
		for _, v := range a {
			if s, ok := v.(string); ok {
				inputs = append(inputs, s)
			}
		}
	case []string:
		declared = true
		inputs = a
	}
	for _, s := range inputs {
		if s == "image" || strings.HasPrefix(s, "image/") {
			vision = true
		}
	}
	out := make([]object, 0, len(msgs))
	seen := map[string]string{}
	used := 0
	for i, v := range msgs {
		m, ok := v.(object)
		if !ok {
			continue
		}
		tool := m["role"] == "tool"
		if (!tool && m["role"] != "user") || !HasImage(m["content"]) {
			out = append(out, m)
			continue
		}
		forceVision := !tool && m["force_vision"] == true
		content := make([]any, 0, len(blocks(m["content"])))
		for _, item := range blocks(m["content"]) {
			b, yes := item.(object)
			if !yes || b["type"] != "image" {
				content = append(content, item)
				continue
			}
			if tool && i < last {
				content = append(content, object{"type": "text", "text": "\n[历史工具图片未保留，仅供当步观察。]"})
				continue
			}
			if !vision && !forceVision && (tool || declared) {
				content = append(content, note("当前模型未声明视觉输入能力"))
				continue
			}
			if !tool {
				content = append(content, b)
				continue
			}
			mime := strings.ToLower(str(b["mimeType"], str(b["mediaType"], "image/png")))
			data, _ := b["data"].(string)
			if (mime != "image/png" && mime != "image/jpeg" && mime != "image/webp" && mime != "image/gif") || data == "" {
				content = append(content, note("缺少数据或格式不支持"))
				continue
			}
			n := len(data)
			if n > 0 && data[n-1] == '=' {
				n--
				if n > 0 && data[n-1] == '=' {
					n--
				}
			}
			size := n * 3 / 4
			if size > maxImageBytes {
				content = append(content, note("单张图片超过 4 MiB"))
				continue
			}
			if id, yes := seen[data]; yes {
				content = append(content, object{"type": "text", "text": "\n[重复图片，参见工具调用 " + id + " 的画面。]\n"})
				continue
			}
			if len(seen) >= maxImages || used+size > maxBatchBytes {
				content = append(content, note("超过本次图片预算"))
				continue
			}
			if len(data)%4 == 1 || (len(data)%4 != 0 && strings.HasSuffix(data, "=")) || !validBase64.MatchString(data) {
				content = append(content, note("无效的 Base64 数据"))
				continue
			}
			used += size
			id := "undefined"
			if val, ok := m["toolCallId"]; ok {
				if val == nil {
					id = "null"
				} else if s, ok := val.(string); ok {
					id = s
				}
			}
			seen[data] = id
			im := object{"type": "image", "mimeType": mime, "data": data}
			if positive(b["width"]) && positive(b["height"]) {
				im["width"] = b["width"]
				im["height"] = b["height"]
			}
			content = append(content, im)
		}
		c := make(object, len(m))
		for k, val := range m {
			c[k] = val
		}
		c["content"] = content
		out = append(out, c)
	}
	return out
}
