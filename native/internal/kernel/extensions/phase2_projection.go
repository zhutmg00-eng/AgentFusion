package extensions

// This pure operation receives only metadata and memory rows scoped by the
// current Node DB owner. It cannot read files, query a DB or activate plugins.
import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
)

type projectionRequest struct {
	Session string `json:"session"`
	Role    string `json:"role"`
	Skills  []struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	} `json:"skills"`
	Rows []struct {
		Scope   string  `json:"scope"`
		Room    string  `json:"room"`
		Content string  `json:"content"`
		Line16  *string `json:"line16,omitempty"`
		Pinned  bool    `json:"pinned"`
	} `json:"rows"`
	Budget  int            `json:"budget"`
	Omitted map[string]int `json:"omitted,omitempty"`
}

func jsSpace(r rune) bool {
	return r == '\uFEFF' || r == '\u2028' || r == '\u2029' || r >= 9 && r <= 13 || unicode.Is(unicode.Zs, r)
}
func jsLine(s string) string  { return strings.Join(strings.FieldsFunc(s, jsSpace), " ") }
func units(s string) []uint16 { return utf16.Encode([]rune(s)) }
func ucmp(a, b string) bool {
	x, y := units(a), units(b)
	for i := 0; i < min(len(x), len(y)); i++ {
		if x[i] != y[i] {
			return x[i] < y[i]
		}
	}
	return len(x) < len(y)
}
func b64u16(s []uint16) string {
	buf := make([]byte, 2*len(s))
	for i, v := range s {
		binary.LittleEndian.PutUint16(buf[2*i:], v)
	}
	return base64.StdEncoding.EncodeToString(buf)
}
func clipped(s string, cut int) []uint16 {
	x := units(s)
	if len(x) > cut {
		return append(x[:cut:cut], 0x2026)
	}
	return x
}
func (p *projectionRequest) skillIndex() []uint16 {
	first := map[string]string{}
	for _, s := range p.Skills {
		name := strings.TrimFunc(s.Name, jsSpace)
		if name == "" {
			continue
		}
		if _, ok := first[name]; !ok {
			first[name] = jsLine(strings.SplitN(s.Description, "\n", 2)[0])
		}
	}
	if len(first) == 0 {
		return nil
	}
	names := make([]string, 0, len(first))
	for s := range first {
		names = append(names, s)
	}
	sort.Slice(names, func(i, j int) bool { return ucmp(names[i], names[j]) })
	out := units("# 可用技能")
	for _, name := range names {
		out = append(out, units("\n- "+name+":")...)
		d := units(first[name])
		if len(d) > 90 {
			d = append(d[:89:89], 0x2026)
		}
		if len(d) > 0 {
			out = append(out, ' ')
			out = append(out, d...)
		}
	}
	return out
}
func (p *projectionRequest) memory(kind string) []uint16 {
	if p.Role != "main" || p.Budget <= 0 {
		return nil
	}
	var groups [2][][]uint16
	scopeLabel := "全局"
	heading := "全局记忆"
	if kind == "room" {
		scopeLabel = "房间"
		heading = "房间记忆（" + p.Session + "）"
	}
	for _, r := range p.Rows {
		if r.Scope != kind || (kind == "room" && r.Room != p.Session) || (kind == "global" && r.Room != "") {
			continue
		}
		g := 1
		prefix := "- "
		if r.Pinned {
			g = 0
			prefix += "[" + scopeLabel + "] "
		}
		content := clipped(jsLine(r.Content), 500)
		if r.Line16 != nil {
			b, _ := base64.StdEncoding.DecodeString(*r.Line16) // validated in RenderHints
			content = make([]uint16, len(b)/2)
			for i := range content {
				content[i] = binary.LittleEndian.Uint16(b[2*i:])
			}
		}
		line := append(units(prefix), content...)
		groups[g] = append(groups[g], append(line, '\n'))
	}
	if len(groups[0])+len(groups[1]) == 0 && p.Omitted[kind] == 0 {
		return nil
	}
	out := units("<!-- 持久记忆（AgentFusion）：以下是跨回合累积的记忆，不是本轮新消息，作为权威参考使用 -->\n## 持久记忆\n")
	omitted := p.Omitted[kind]
	for i, ls := range groups {
		if len(ls) == 0 {
			continue
		}
		h := heading
		if i == 0 {
			h = "置顶记忆"
		}
		hdr := units("\n### " + h + "\n")
		if len(out)+len(hdr)+len(ls[0]) > p.Budget-48 {
			omitted += len(ls)
			continue
		}
		out = append(out, hdr...)
		for k, line := range ls {
			if len(out)+len(line) > p.Budget-48 {
				omitted += len(ls) - k
				break
			}
			out = append(out, line...)
		}
	}
	if omitted > 0 {
		out = append(out, units("\n> 已截断 "+strconv.Itoa(omitted)+" 条（预算 "+strconv.Itoa(p.Budget)+" 字符）\n")...)
	}
	if len(out) > p.Budget {
		out = out[:p.Budget]
	}
	return append(out, units(note)...)
}
func RenderHints(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	var p projectionRequest
	if err := json.Unmarshal(raw, &p); err != nil || p.Session == "" || (p.Role != "main" && p.Role != "subagent") || p.Budget < 0 || p.Budget > 32768 {
		return nil, errors.New("invalid session projection")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for k, n := range p.Omitted {
		if (k != "room" && k != "global") || n < 0 || uint64(n) > 1<<40 {
			return nil, errors.New("invalid context window")
		}
	}
	for _, row := range p.Rows {
		if row.Line16 == nil {
			continue
		}
		enc := *row.Line16
		if len(enc) > 1340 || row.Content != "" {
			return nil, errors.New("invalid memory line")
		}
		b, err := base64.StdEncoding.Strict().DecodeString(enc)
		if err != nil || len(b)%2 != 0 || len(b) > 1002 {
			return nil, errors.New("invalid memory line")
		}
	}
	blocks := []string{}
	for _, s := range []string{"room", "global"} {
		if u := p.memory(s); len(u) > 0 {
			blocks = append(blocks, b64u16(u))
		}
	}
	return json.Marshal(map[string]any{"index16": b64u16(p.skillIndex()), "blocks16": blocks})
}
