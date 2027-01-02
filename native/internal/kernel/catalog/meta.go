package catalog

import (
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

func rx(x string) *regexp.Regexp { return regexp.MustCompile("(?i)" + x) }

var families = []struct {
	id, label             string
	c, o                  int
	match, vision, reason *regexp.Regexp
}{
	{"claude", "Anthropic Claude", 200000, 16384, rx("(?:^|/|-)(?:claude|zcode)"), rx("claude-(?:3|4)|sonnet|opus|haiku|zcode"), rx("claude-(?:3[.-]7|4)|opus-4|sonnet-4|thinking")},
	{"openai", "OpenAI", 128000, 16384, rx("(?:^|/|-)(?:gpt|chatgpt|o1|o3|o4)(?:$|[-_./\\d])"), rx("gpt-4o|gpt-4\\.1|gpt-4\\.5|gpt-5|o1|o3|o4"), rx("(?:^|/|-)(?:o1|o3|o4|gpt-5)(?:$|[-_./\\d])")},
	{"gemini", "Google Gemini", 1000000, 65536, rx("(?:^|/|-)gemini"), rx("gemini"), rx("gemini-(?:2\\.5|3|2\\.0-flash-thinking)|thinking|pro")},
	// DeepSeek V4 / V4.1 (deepseek-flash, deepseek-v4-*) default to a 1M window
	// (api-docs.deepseek.com, GET /models: context_window 1048576).
	{"deepseek", "DeepSeek", 1000000, 65536, rx("(?:^|/|-)deepseek[-_.]?(?:v4|flash)"), rx("v4|flash|vl|vision"), rx("v4|flash|thinking|reasoner")},
	{"deepseek", "DeepSeek", 128000, 32768, rx("(?:^|/|-)deepseek"), rx("vl|vision|v4|deepseek-flash"), rx("r1|reasoner|v3\\.2|v4|thinking")},
	{"qwen", "Qwen 通义", 131072, 16384, rx("(?:^|/|-)(?:qwen|qwq)"), rx("vl|omni|vision"), rx("qwq|qwen3|thinking")},
	{"kimi", "Kimi / Moonshot", 256000, 16384, rx("(?:^|/|-)(?:kimi|moonshot)"), rx("vision|vl|k2"), rx("thinking|k1\\.5|k2")},
	{"glm", "Zhipu GLM", 128000, 16384, rx("(?:^|/|-)(?:glm|chatglm)"), rx("4v|vision|vl"), rx("z1|thinking|glm-4\\.5|glm-5")},
	{"hunyuan", "Hunyuan 混元", 192000, 32768, rx("(?:^|/|-)(?:hunyuan|hy3)"), rx("vision|vl"), rx("t1|hy3|thinking")},
	{"minimax", "MiniMax", 200000, 16384, rx("(?:^|/|-)(?:minimax|abab)"), rx("vl|vision"), rx("m1|m2|thinking")},
	{"doubao", "Doubao 豆包", 128000, 16384, rx("(?:^|/|-)(?:doubao|seed)"), rx("vision|vl|1\\.5-pro|1\\.6"), rx("thinking|1\\.6|seed")},
	{"llama", "Meta Llama", 128000, 16384, rx("(?:^|/|-)llama"), rx("vision|llama-4"), rx("reasoning")},
	{"mistral", "Mistral", 128000, 16384, rx("(?:^|/|-)(?:mistral|mixtral|codestral|pixtral|devstral)"), rx("pixtral"), rx("magistral")},
	{"grok", "xAI Grok", 131072, 16384, rx("(?:^|/|-)grok"), rx("vision|grok-2|grok-3|grok-4"), rx("grok-3|grok-4|mini|thinking")},
}
var fallbackVision = rx(`vision|vl\b|multimodal`)
var fallbackReason = rx("reason|r1|thinking|o1|o3|o4")
var part = rx(`\b(flash|pro|max|mini|nano|turbo|plus|lite|air|sonnet|opus|haiku|coder|reasoner|chat|preview|thinking|instruct)\b`)
var dashes = regexp.MustCompile(`[-_]+`)
var brand = rx(`^(deepseek|claude|gpt|gemini|qwen|qwq|kimi|moonshot|glm|hunyuan|minimax|doubao|llama|grok|mistral|codestral)[-_]?`)
var names = map[string]string{"deepseek": "DeepSeek ", "claude": "Claude ", "gpt": "GPT-", "gemini": "Gemini ", "qwen": "Qwen ", "qwq": "QwQ ", "kimi": "Kimi ", "moonshot": "Moonshot ", "glm": "GLM-", "hunyuan": "Hunyuan ", "minimax": "MiniMax ", "doubao": "Doubao ", "llama": "Llama ", "grok": "Grok ", "mistral": "Mistral ", "codestral": "Codestral "}

func pretty(id string) string {
	_, n, ok := strings.Cut(id, "/")
	if !ok {
		n = id
	}
	if strings.EqualFold(n, "hy3") {
		n = "Hunyuan 3"
	}
	n = brand.ReplaceAllStringFunc(n, func(k string) string { return names[strings.TrimRight(strings.ToLower(k), "-_")] })
	n = dashes.ReplaceAllString(n, " ")
	n = part.ReplaceAllStringFunc(n, func(k string) string { return strings.ToUpper(k[:1]) + strings.ToLower(k[1:]) })
	return strings.Join(strings.Fields(n), " ")
}

// firstBool mirrors the Node catalog: each source counts only when it is a
// real boolean, so a malformed earlier field falls through to the next one.
func firstBool(xs ...any) (bool, bool) {
	for _, x := range xs {
		if b, ok := x.(bool); ok {
			return b, true
		}
	}
	return false, false
}

// truthy mirrors JavaScript's a || b || c: false, 0 and "" are skipped, while
// any other value ends the search even when it is not a string.
func truthy(xs ...any) any {
	for _, x := range xs {
		switch v := x.(type) {
		case nil:
		case bool:
			if v {
				return x
			}
		case float64:
			if v != 0 && v == v {
				return x
			}
		case string:
			if v != "" {
				return x
			}
		default:
			return x
		}
	}
	return nil
}

func num(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case string:
		x, _ := strconv.ParseFloat(n, 64)
		return x
	}
	return 0
}

// picknum returns the first finite positive number among vals (C2 in
// docs/go-migration/M07a.md); booleans, negatives and unparsable text are
// skipped, and the family default applies when none qualifies.
func picknum(def int, vals ...any) float64 {
	for _, v := range vals {
		if n := num(v); n > 0 && !math.IsInf(n, 0) && !math.IsNaN(n) {
			return n
		}
	}
	return float64(def)
}
func metadata(id string, m Obj, key string) Obj {
	safe := func(v any) string {
		x := ss(v)
		if key != "" && strings.Contains(x, key) {
			return ""
		}
		return x
	}
	dn := strings.TrimSpace(safe(truthy(m["display_name"], m["displayName"], m["name"])))
	owner := safe(m["owned_by"])
	hay := id + " " + dn + " " + owner
	family, label := "other", "网关模型"
	prefix, _, hasSlash := strings.Cut(id, "/")
	if !hasSlash {
		prefix = ""
	}
	switch lp := strings.ToLower(prefix); lp {
	case "", "auto", "default", "magpie", "local":
	default:
		family = lp
	}
	if owner != "" && strings.ToLower(owner) != "magpie" && strings.ToLower(owner) != "auto" {
		label = owner
	}
	cw, mo := 128000, 16384
	vision := fallbackVision.MatchString(id)
	reason := fallbackReason.MatchString(id)
	for _, f := range families {
		if f.match.MatchString(hay) {
			family, label, cw, mo = f.id, f.label, f.c, f.o
			vision = vision || f.vision.MatchString(id)
			reason = reason || f.reason.MatchString(id)
			break
		}
	}
	cap := asmap(m["capabilities"])
	if x, ok := firstBool(m["reasoning"], asmap(cap["reasoning"])["supported"]); ok {
		reason = x
	}
	tool := true
	if x, ok := firstBool(m["tool_call"], asmap(cap["tools"])["supported"]); ok {
		tool = x
	}
	inputs := []string{}
	for _, v := range array(first(asmap(m["modalities"])["input"], m["input"], m["input_modalities"])) {
		x := ss(v)
		if strings.HasPrefix(x, "image/") {
			x = "image"
		}
		if x == "text" || x == "image" {
			seen := false
			for _, a := range inputs {
				if a == x {
					seen = true
				}
			}
			if !seen {
				inputs = append(inputs, x)
			}
		}
	}
	if len(inputs) == 0 {
		inputs = []string{"text"}
		if vision {
			inputs = append(inputs, "image")
		}
	}
	c := picknum(cw, m["context_length"], m["context_window"], m["contextWindow"], m["inputTokenLimit"], asmap(m["limit"])["context"])
	o := picknum(mo, m["max_output_tokens"], m["maxTokens"], m["outputTokenLimit"], asmap(m["limit"])["output"], asmap(m["top_provider"])["max_completion_tokens"])
	if owner == "" {
		owner = prefix
		if owner == "" {
			owner = family
		}
	}
	if dn == "" || dn == id {
		dn = pretty(id)
	}
	return Obj{"id": id, "name": dn, "display_name": dn, "owned_by": owner, "family": family, "family_label": label, "reasoning": reason, "input": inputs, "contextWindow": c, "maxTokens": o, "context_length": c, "max_output_tokens": o, "tool_call": tool}
}

// UpgradeCachedModel refreshes heuristic capabilities (such as native vision
// and thinking compatibility on DeepSeek V4 / V4.1 models) for a model entry
// previously sealed into the local desktop profile, without losing explicit
// fields from the gateway.
func UpgradeCachedModel(m Obj, cfg Config) {
	if m == nil {
		return
	}
	id := strings.TrimSpace(ss(m["id"]))
	if id == "" {
		return
	}
	hay := id + " " + ss(m["display_name"]) + " " + ss(m["owned_by"])
	vision := fallbackVision.MatchString(id)
	for _, f := range families {
		if f.match.MatchString(hay) {
			vision = vision || f.vision.MatchString(id)
			// A window sealed from an older, smaller heuristic default is
			// raised to the family's; explicit larger values stay.
			if f.c > 128000 {
				for _, k := range []string{"contextWindow", "context_length"} {
					if n := num(m[k]); n > 0 && n <= 128000 {
						m[k] = float64(f.c)
					}
				}
			}
			break
		}
	}
	if vision {
		var inputs []string
		hasImage := false
		switch a := m["input"].(type) {
		case []string:
			inputs = append(inputs, a...)
		case []any:
			for _, x := range a {
				if v := ss(x); v != "" {
					inputs = append(inputs, v)
				}
			}
		}
		for _, v := range inputs {
			if v == "image" || strings.HasPrefix(v, "image/") {
				hasImage = true
				break
			}
		}
		if !hasImage {
			if len(inputs) == 0 {
				inputs = []string{"text"}
			}
			m["input"] = append(inputs, "image")
		}
	}
	if u, err := url.Parse(cfg.Base); err == nil {
		applyCompatibility(m, cfg, u, id)
	}
}
