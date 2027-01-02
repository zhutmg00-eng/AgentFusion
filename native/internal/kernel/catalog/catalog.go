// Package catalog discovers provider models using the chosen provider's own
// trusted endpoint. Catalog data can describe capabilities, never credentials
// or an alternate credential destination.
package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

type Obj = map[string]any
type Config struct{ Provider, Base, Key string }

var endpoints = map[string]string{"openai": "https://api.openai.com/v1", "deepseek": "https://api.deepseek.com/v1", "glm": "https://open.bigmodel.cn/api/paas/v4", "gemini": "https://generativelanguage.googleapis.com/v1beta/openai", "opencode": "https://opencode.ai/inference/openai/v1", "opencode-go": "https://opencode.ai/inference/go/openai/v1", "openrouter": "https://openrouter.ai/api/v1", "groq": "https://api.groq.com/openai/v1", "mistral": "https://api.mistral.ai/v1", "kimi": "https://api.moonshot.cn/v1", "qwen": "https://dashscope.aliyuncs.com/compatible-mode/v1", "siliconflow": "https://api.siliconflow.cn/v1", "xai": "https://api.x.ai/v1", "z-ai": "https://api.z.ai/api/paas/v4", "ollama": "http://127.0.0.1:11434/v1", "lmstudio": "http://127.0.0.1:1234/v1"}
var qwen = regexp.MustCompile(`^[a-z0-9-]+\.(us-east-1|ap-southeast-1|cn-beijing)\.maas\.aliyuncs\.com$`)

func loop(u *url.URL) bool {
	h := strings.ToLower(u.Hostname())
	ip := net.ParseIP(h)
	return h == "localhost" || ip != nil && ip.IsLoopback()
}
func hostMatches(p, h string) bool {
	u, _ := url.Parse(endpoints[p])
	if u != nil && strings.EqualFold(u.Hostname(), h) {
		return true
	}
	if p == "qwen" {
		return h == "dashscope-intl.aliyuncs.com" || qwen.MatchString(h)
	}
	return p == "kimi" && h == "api.moonshot.ai" || p == "glm" && h == "api.z.ai" || p == "xai" && h == "us.api.x.ai"
}
func Normalize(o Config) (Config, error) {
	p := strings.ToLower(strings.TrimSpace(o.Provider))
	switch p {
	case "magpie", "gateway", "openai-compatible":
		p = "custom"
	case "zai", "z.ai":
		p = "z-ai"
	case "bigmodel", "zhipu":
		p = "glm"
	}
	b := strings.TrimSpace(o.Base)
	if b == "" {
		b = endpoints[p]
	}
	if b == "" {
		return Config{}, errors.New("an explicit base or known provider is required")
	}
	u, e := url.Parse(b)
	if e != nil || u.Host == "" || u.User != nil || strings.ContainsAny(b, "?#\\%") || u.Scheme != "https" && !(u.Scheme == "http" && loop(u)) {
		return Config{}, errors.New("invalid API base")
	}
	h := strings.ToLower(u.Hostname())
	path := strings.TrimRight(u.Path, "/")
	for _, s := range []string{"/chat/completions", "/models", "/responses"} {
		if strings.HasSuffix(path, s) {
			path = strings.TrimSuffix(path, s)
			break
		}
	}
	if p == "" {
		switch {
		case h == "opencode.ai":
			p = "opencode"
			if path == "/inference/go" || strings.HasPrefix(path, "/inference/go/") {
				p = "opencode-go"
			}
		case h == "api.z.ai":
			p = "z-ai"
		default:
			p = "custom"
			for _, k := range []string{"openai", "deepseek", "glm", "gemini", "openrouter", "groq", "mistral", "kimi", "qwen", "siliconflow", "xai"} {
				if hostMatches(k, h) {
					p = k
					break
				}
			}
		}
	}
	if p != "custom" {
		d, ok := endpoints[p]
		if !ok {
			return Config{}, errors.New("unsupported provider")
		}
		off, _ := url.Parse(d)
		local := p == "ollama" || p == "lmstudio"
		if local && !loop(u) || !local && (!hostMatches(p, h) || u.Port() != "" && u.Port() != "443") {
			return Config{}, errors.New("provider endpoint mismatch")
		}
		if path == "" {
			path = off.Path
		}
		if p == "gemini" && path == "/v1beta" {
			path += "/openai"
		}
		if strings.HasPrefix(p, "opencode") {
			root := strings.TrimSuffix(off.Path, "/openai/v1")
			if path == root || path == root+"/v1" {
				path = off.Path
			}
			if path != off.Path {
				return Config{}, errors.New("OpenCode endpoint mismatch")
			}
		}
	}
	key := strings.TrimSpace(o.Key)
	for _, c := range key {
		if c < 33 || c > 126 {
			return Config{}, errors.New("invalid credential format")
		}
	}
	u.Path = path
	if len(key) >= 8 && strings.Contains(u.String(), key) {
		return Config{}, errors.New("credential in endpoint")
	}
	return Config{p, strings.TrimSuffix(u.String(), "/"), key}, nil
}
func asmap(x any) Obj { m, _ := x.(map[string]any); return m }
func ss(x any) string { v, _ := x.(string); return v }
func first(xs ...any) any {
	for _, x := range xs {
		if x != nil {
			if s, ok := x.(string); !ok || s != "" {
				return x
			}
		}
	}
	return nil
}

// firstString returns the first non-empty string; non-string IDs are never
// coerced (C3 in docs/go-migration/M07a.md).
func firstString(xs ...any) string {
	for _, x := range xs {
		if s, ok := x.(string); ok && s != "" {
			return s
		}
	}
	return ""
}
func array(x any) []any { v, _ := x.([]any); return v }
func readRows(v any) []any {
	if list, ok := v.([]any); ok {
		return list
	}
	o := asmap(v)
	for _, k := range []string{"data", "models", "items"} {
		if a, ok := o[k].([]any); ok {
			return a
		}
	}
	return nil
}

var excludedID = regexp.MustCompile(`(?i)(^|[/_-])(embedding|embed|rerank|moderation|tts|whisper|image|imagen|veo|dall-e|realtime|video|audio)($|[-_.0-9])`)
var excludedType = regexp.MustCompile(`(?i)^(embedding|embeddings|moderation|transcription|image|video|rerank|speech)$`)

// DiscoverOptions controls optional timeout for catalog discovery.
type DiscoverOptions struct {
	Timeout time.Duration
}

// DiscoverResult mirrors Node fetchGatewayModels with explicit cancellation
// and HTTP status metadata for desktop bridge handoff (M07c).
type DiscoverResult struct {
	OK       bool   `json:"ok"`
	URL      string `json:"url"`
	Models   []Obj  `json:"models"`
	Status   int    `json:"status,omitempty"`
	Error    string `json:"error,omitempty"`
	Canceled bool   `json:"canceled,omitempty"`
	MS       int64  `json:"ms"`
	cause    error
}

func Discover(ctx context.Context, c Config, client *http.Client) ([]Obj, error) {
	res := DiscoverDetailed(ctx, c, DiscoverOptions{}, client)
	if !res.OK {
		if res.cause != nil {
			return nil, res.cause
		}
		if res.Error != "" {
			return nil, errors.New(res.Error)
		}
		return nil, errors.New("empty catalog")
	}
	return res.Models, nil
}

func DiscoverDetailed(ctx context.Context, c Config, opts DiscoverOptions, client *http.Client) DiscoverResult {
	started := time.Now()
	if ctx == nil {
		ctx = context.Background()
	}
	fail := func(endpoint string, status int, canceled bool, msg string, cause error) DiscoverResult {
		if cause == nil && msg != "" {
			cause = errors.New(msg)
		}
		return DiscoverResult{
			OK:       false,
			URL:      endpoint,
			Models:   []Obj{},
			Status:   status,
			Error:    msg,
			Canceled: canceled,
			MS:       time.Since(started).Milliseconds(),
			cause:    cause,
		}
	}
	cfg, e := Normalize(c)
	if e != nil {
		return fail("", 0, false, e.Error(), e)
	}
	u, _ := url.Parse(cfg.Base)
	url0 := cfg.Base + "/models"
	if cfg.Provider == "opencode" {
		url0 = "https://opencode.ai/inference/v1/models"
	} else if cfg.Provider == "opencode-go" {
		url0 = "https://opencode.ai/inference/go/v1/models"
	}
	if cfg.Key == "" && !loop(u) {
		err := errors.New("API key is required")
		return fail(url0, 0, false, err.Error(), err)
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 8 * time.Second
	}
	if ctx.Err() != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return fail(url0, 0, true, "canceled", ctx.Err())
		}
		return fail(url0, 0, false, fmt.Sprintf("timeout after %dms", timeout.Milliseconds()), ctx.Err())
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	hc := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("redirect rejected") }}
	if client != nil {
		hc.Transport = client.Transport
		hc.Timeout = client.Timeout
	}
	classifyCtxErr := func(fallbackMsg string, fallbackErr error) (bool, string, error) {
		if ctx.Err() != nil {
			if errors.Is(ctx.Err(), context.Canceled) {
				return true, "canceled", ctx.Err()
			}
			return false, fmt.Sprintf("timeout after %dms", timeout.Milliseconds()), ctx.Err()
		}
		if cctx.Err() != nil {
			return false, fmt.Sprintf("timeout after %dms", timeout.Milliseconds()), cctx.Err()
		}
		return false, fallbackMsg, fallbackErr
	}
	read := func(target, h string) (int, any, bool, string, error) {
		r, e := http.NewRequestWithContext(cctx, "GET", target, nil)
		if e != nil {
			err := errors.New("invalid model catalog URL")
			return 0, nil, false, err.Error(), err
		}
		r.Header.Set("Accept", "application/json")
		if cfg.Key != "" {
			if h == "Authorization" {
				r.Header.Set(h, "Bearer "+cfg.Key)
			} else {
				r.Header.Set(h, cfg.Key)
			}
		}
		resp, e := hc.Do(r)
		if e != nil {
			canceled, msg, cause := classifyCtxErr("model catalog request failed", errors.New("model catalog request failed"))
			return 0, nil, canceled, msg, cause
		}
		defer resp.Body.Close()
		if resp.StatusCode/100 != 2 {
			return resp.StatusCode, nil, false, "", nil
		}
		const maxBody = 8 << 20
		b, e := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
		if e != nil {
			canceled, msg, cause := classifyCtxErr("model catalog body invalid or over limit", errors.New("model catalog body invalid or over limit"))
			return 0, nil, canceled, msg, cause
		}
		if len(b) > maxBody {
			err := errors.New("model catalog body invalid or over limit")
			return 0, nil, false, err.Error(), err
		}
		var v any
		if json.Unmarshal(b, &v) != nil {
			err := errors.New("invalid model catalog JSON")
			return 0, nil, false, err.Error(), err
		}
		return resp.StatusCode, v, false, "", nil
	}
	status, body, canceled, msg, e := read(url0, "Authorization")
	if e != nil {
		return fail(url0, 0, canceled, msg, e)
	}
	raw := readRows(body)
	native := false
	if cfg.Provider == "gemini" && cfg.Key != "" && (status == 400 || status == 401 || status == 403 || status == 404 || status == 405 || status == 501 || status/100 == 2 && len(raw) == 0) {
		native = true
		raw = nil
		seen := map[string]bool{}
		target := "https://generativelanguage.googleapis.com/v1beta/models"
		for i := 0; i < 20; i++ {
			status, body, canceled, msg, e = read(target, "x-goog-api-key")
			if e != nil {
				return fail(url0, 0, canceled, msg, e)
			}
			if status/100 != 2 {
				break
			}
			raw = append(raw, readRows(body)...)
			v := asmap(body)["nextPageToken"]
			if v == nil || v == "" {
				break
			}
			token, ok := v.(string)
			if !ok || strings.Contains(token, cfg.Key) || seen[token] || i == 19 {
				err := errors.New("invalid API pagination")
				return fail(url0, 0, false, err.Error(), err)
			}
			seen[token] = true
			target = "https://generativelanguage.googleapis.com/v1beta/models?pageToken=" + url.QueryEscape(token)
		}
	}
	if status/100 != 2 {
		err := fmt.Errorf("HTTP %d", status)
		return fail(url0, status, false, err.Error(), err)
	}
	out := []Obj{}
	ids := map[string]bool{}
	for _, v := range raw {
		m := asmap(v)
		if v, ok := v.(string); ok {
			m = Obj{"id": v}
		}
		if m == nil {
			continue
		}
		cap := asmap(m["capabilities"])
		if cap["completion_chat"] == false || excludedType.MatchString(ss(m["type"])) {
			continue
		}
		api := "openai-completions"
		if strings.HasPrefix(cfg.Provider, "opencode") {
			a := asmap(m["api"])
			switch {
			case asmap(a["chat-completions"])["base_url"] == cfg.Base:
			case asmap(a["responses"])["base_url"] == cfg.Base:
				api = "openai-responses"
			default:
				continue
			}
		}
		if native {
			valid := false
			for _, method := range array(m["supportedGenerationMethods"]) {
				if method == "generateContent" {
					valid = true
				}
			}
			if !valid {
				continue
			}
		}
		id := strings.TrimSpace(firstString(m["id"], m["model"], m["name"]))
		if cfg.Provider == "gemini" {
			id = strings.TrimPrefix(id, "models/")
		}
		if !ValidID(id) || ids[id] || cfg.Key != "" && strings.Contains(id, cfg.Key) || !loop(u) && excludedID.MatchString(id) {
			continue
		}
		ids[id] = true
		model := metadata(id, m, cfg.Key)
		model["provider"] = "magpie"
		model["api"] = api
		model["baseUrl"] = cfg.Base
		model["source"] = "catalog"
		model["index"] = len(out)
		if cfg.Provider == "custom" && loop(u) && cfg.Key == "" && strings.HasPrefix(id, "zcode/") {
			model["api"] = "anthropic-messages"
			model["baseUrl"] = u.Scheme + "://" + u.Host
		}
		applyCompatibility(model, cfg, u, id)
		out = append(out, model)
	}
	if len(out) == 0 {
		err := errors.New("empty catalog")
		return fail(url0, status, false, err.Error(), err)
	}
	return DiscoverResult{
		OK:     true,
		URL:    url0,
		Models: out,
		Status: status,
		MS:     time.Since(started).Milliseconds(),
	}
}

func applyCompatibility(model Obj, cfg Config, u *url.URL, id string) {
	if model["api"] == "openai-completions" && cfg.Provider != "openai" && !(loop(u) && cfg.Provider == "custom" && cfg.Key == "") && u.Host != "api.openai.com" {
		low := strings.ToLower(id)
		_, bare, hasSlash := strings.Cut(low, "/")
		if !hasSlash {
			bare = low
		}
		deep := (cfg.Provider == "deepseek" || cfg.Provider == "custom") && (bare == "deepseek-flash" || strings.HasPrefix(bare, "deepseek-v4"))
		c := Obj{"supportsStore": false, "supportsDeveloperRole": false, "maxTokensField": "max_tokens", "supportsReasoningEffort": deep || cfg.Provider == "openrouter" || cfg.Provider == "groq"}
		if deep {
			c["thinkingFormat"] = "deepseek"
			model["reasoning"] = true
			model["thinkingLevelMap"] = Obj{"minimal": "low", "low": "low", "medium": "high", "high": "high", "xhigh": "high", "max": "max"}
		}
		if cfg.Provider == "groq" {
			c["maxTokensField"] = "max_completion_tokens"
		}
		model["compat"] = c
	}
}
