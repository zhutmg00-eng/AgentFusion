// Package contextview builds read-only projections of kernel messages for one request.
// Its estimators count UTF-16 code units, like the Node kernel, not UTF-8 bytes.
package contextview

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
)

type Object = map[string]any
type Messages = []map[string]any

func array(v any) []any {
	switch a := v.(type) {
	case []any:
		return a
	case []Object:
		out := make([]any, len(a))
		for i := range a {
			out[i] = a[i]
		}
		return out
	case []string:
		out := make([]any, len(a))
		for i := range a {
			out[i] = a[i]
		}
		return out
	}
	return nil
}
func obj(v any) Object { m, _ := v.(Object); return m }
func st(v any) string  { s, _ := v.(string); return s }
func jsString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case Object:
		return "[object Object]"
	case []any:
		p := make([]string, len(x))
		for i, v := range x {
			p[i] = jsString(v)
		}
		return strings.Join(p, ",")
	default:
		return fmt.Sprint(x)
	}
}
func number(v any) float64 {
	var n float64
	switch x := v.(type) {
	case int:
		n = float64(x)
	case int64:
		n = float64(x)
	case float64:
		n = x
	case float32:
		n = float64(x)
	case bool:
		if x {
			n = 1
		}
	case json.Number:
		n, _ = x.Float64()
	case string:
		n, _ = strconv.ParseFloat(strings.TrimSpace(x), 64)
	}
	if math.IsInf(n, 0) || math.IsNaN(n) {
		return 0
	}
	return n
}
func finiteNumber(v any) bool {
	switch x := v.(type) {
	case float64:
		return !math.IsNaN(x) && !math.IsInf(x, 0)
	case float32, int, int64, json.Number:
		return true
	}
	return false
}
func EstimateTokens(s string) int {
	quarters := 0
	for _, r := range s {
		switch {
		case r <= 127:
			quarters++
		case r <= 0xffff:
			quarters += 4
		default:
			quarters += 8
		}
	}
	return (quarters + 3) / 4
}
func unitsLen(s string) int {
	n := 0
	for _, c := range s {
		n++
		if c > 0xffff {
			n++
		}
	}
	return n
}
func jsonTokens(v any) int {
	if v == nil {
		v = Object{}
	}
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if e.Encode(v) != nil {
		return 0
	}
	s := strings.TrimSuffix(b.String(), "\n") // Go always escapes line separators; JS does not. Preserve literal backslashes.
	var out strings.Builder
	for i := 0; i < len(s); {
		if s[i] == '\\' && i+1 < len(s) {
			if strings.HasPrefix(s[i:], `\u2028`) {
				out.WriteRune('\u2028')
				i += 6
				continue
			}
			if strings.HasPrefix(s[i:], `\u2029`) {
				out.WriteRune('\u2029')
				i += 6
				continue
			}
			out.WriteString(s[i : i+2])
			i += 2
			continue
		}
		out.WriteByte(s[i])
		i++
	}
	return EstimateTokens(out.String())
}
func imageTokens(b Object) int {
	px := number(b["width"]) * number(b["height"])
	s := st(b["data"])
	if !(px > 0) && len(s) >= 16 {
		if strings.HasPrefix(s, "iVBORw0KGgo") {
			p, _ := base64.StdEncoding.DecodeString(s[:min(32, len(s))])
			if len(p) >= 24 && string(p[12:16]) == "IHDR" {
				px = float64(binary.BigEndian.Uint32(p[16:20])) * float64(binary.BigEndian.Uint32(p[20:24]))
			}
		}
		if strings.HasPrefix(s, "/9j/") {
			p, _ := base64.StdEncoding.DecodeString(s[:min(len(s), 88*1024)])
			for i := 2; i < len(p); {
				for i < len(p) && p[i] != 255 {
					i++
				}
				for i < len(p) && p[i] == 255 {
					i++
				}
				if i >= len(p) {
					break
				}
				m := p[i]
				i++
				if m == 217 || m == 218 {
					break
				}
				if m == 216 || m == 1 || m >= 208 && m <= 215 {
					continue
				}
				if i+2 > len(p) {
					break
				}
				n := int(binary.BigEndian.Uint16(p[i : i+2]))
				if n < 2 || n > len(p)-i {
					break
				}
				sof := m >= 192 && m <= 207 && m != 196 && m != 200 && m != 204
				if sof && n >= 7 {
					px = float64(binary.BigEndian.Uint16(p[i+3:i+5])) * float64(binary.BigEndian.Uint16(p[i+5:i+7]))
					break
				}
				i += n
			}
		}
	}
	if px <= 0 || math.IsInf(px, 0) || math.IsNaN(px) {
		return 800
	}
	scaled := math.Ceil(px / 750)
	if scaled > float64(math.MaxInt32) {
		return math.MaxInt32
	}
	return max(800, int(scaled))
}
func blockTokens(content any) int {
	if s, ok := content.(string); ok {
		return EstimateTokens(s)
	}
	n := 0
	for _, v := range array(content) {
		b := obj(v)
		switch b["type"] {
		case "text":
			n += EstimateTokens(jsString(b["text"]))
		case scopedImage:
			n += int(number(b["cost"]))
		case "image":
			n += imageTokens(b)
		}
	}
	return n
}
func EstimateMessageTokens(m Object) int {
	if v, ok := m[factsKey].(rowViews); ok {
		return v.costs[v.index]
	}
	c := m["content"]
	switch m["role"] {
	case "user", "system":
		return 4 + blockTokens(c)
	case "tool":
		return 4 + max(8, EstimateTokens(st(m["toolCallId"]))) + blockTokens(c)
	case "assistant":
		if s, ok := c.(string); ok {
			return 4 + EstimateTokens(s)
		}
		n := 4
		for _, v := range array(c) {
			b := obj(v)
			switch b["type"] {
			case "text", "thinking":
				n += EstimateTokens(jsString(b["text"]))
				if b["type"] == "thinking" {
					n += EstimateTokens(st(b["signature"]))
				}
			case "tool_call":
				n += EstimateTokens(jsString(b["name"])) + jsonTokens(b["args"]) + max(8, EstimateTokens(st(b["id"])))
			}
		}
		return n
	}
	return 4
}
func EstimateRequestTokens(system string, msgs Messages, tools []any) int {
	n := EstimateTokens(system)
	for _, m := range msgs {
		n += EstimateMessageTokens(m)
	}
	if len(tools) == 1 {
		if v, ok := tools[0].(ownedHeader); ok {
			return n + int(v)
		}
	}
	if len(tools) > 0 {
		n += jsonTokens(tools) + len(tools)*8
	}
	return n
}

type Budget struct {
	ContextWindow, MaxOutputTokens, ReserveTokens int
	Threshold                                     float64
}

func NewTurnBudget(model Object) Budget {
	w := int(math.Floor(number(model["contextWindow"])))
	if w <= 0 {
		w = 128000
	}
	raw := model["maxOutputTokens"]
	if raw == nil {
		raw = model["maxTokens"]
	}
	out := int(math.Floor(number(raw)))
	if out <= 0 || out >= w {
		out = max(1, min(8192, w/4))
	}
	// Long-context models advertise huge output caps (DeepSeek V4: 384K of a
	// 1M window). Reserving all of it would throw away a third of the input
	// budget, so the turn reserves at most an eighth of the window (never
	// below 32K, or the model's own cap when smaller).
	out = min(out, max(32768, w/8))
	reserve := int(math.Ceil(math.Min(2048, float64(w)*.03)))
	if finiteNumber(model["reserveTokens"]) {
		reserve = max(0, int(math.Ceil(number(model["reserveTokens"]))))
	}
	return Budget{w, out, reserve, .8}
}
func (b Budget) Available() int {
	return max(0, b.ContextWindow-max(b.MaxOutputTokens, 0)-max(b.ReserveTokens, 0))
}

type Measurement struct {
	EstimatedTokens      int     `json:"estimatedTokens"`
	MeasuredTokens       float64 `json:"measuredTokens"`
	EffectiveTokens      float64 `json:"effectiveTokens"`
	ContextWindow        int     `json:"contextWindow"`
	AvailableInputTokens int     `json:"availableInputTokens"`
	Ratio                float64 `json:"ratio"`
	InputRatio           float64 `json:"inputRatio"`
	OverBudget           bool    `json:"overBudget"`
	ThresholdReached     bool    `json:"thresholdReached"`
	Suspended            bool    `json:"suspended"`
	ReArmed              bool    `json:"reArmed"`
	ShouldCompact        bool    `json:"shouldCompact"`
}

func ReArmThreshold(baseline float64, window int) float64 {
	base := math.Max(0, baseline)
	w := math.Max(0, float64(window))
	return math.Min(math.Floor(w*.95), base+math.Max(math.Min(50000, math.Floor(w*.1)), math.Floor(base*.25)))
}
func (b Budget) Measure(system string, msgs Messages, tools []any, usage, susp Object) Measurement {
	n := EstimateRequestTokens(system, msgs, tools)
	measured := number(usage["totalPromptTokens"])
	if measured <= 0 {
		measured = math.Max(0, number(usage["input"])+number(usage["cacheRead"])+number(usage["cacheWrite"]))
	}
	adjust := 0.
	if p := number(usage["promptEstimate"]); p > 0 && measured > 0 {
		adjust = float64(n) - p
	}
	eff := math.Max(float64(n), measured+adjust)
	a := b.Available()
	r := Measurement{EstimatedTokens: n, MeasuredTokens: measured, EffectiveTokens: eff, ContextWindow: b.ContextWindow, AvailableInputTokens: a}
	r.OverBudget = b.ContextWindow > 0 && (a == 0 || eff > float64(a))
	if b.ContextWindow > 0 {
		r.Ratio = eff / float64(b.ContextWindow)
	}
	if a > 0 {
		r.InputRatio = eff / float64(a)
	} else if r.OverBudget {
		r.InputRatio = 1
	}
	r.ThresholdReached = r.OverBudget || (b.ContextWindow > 0 && r.InputRatio >= b.Threshold)
	if base := number(susp["baselineTokens"]); base > 0 {
		r.ReArmed = number(susp["contextWindow"]) != float64(b.ContextWindow) || r.InputRatio < b.Threshold-.1 || eff >= ReArmThreshold(base, b.ContextWindow)
		r.Suspended = !r.ReArmed
	}
	r.ShouldCompact = r.ThresholdReached && !r.Suspended
	return r
}
