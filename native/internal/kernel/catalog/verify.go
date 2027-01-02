package catalog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// VerifyOptions controls optional protocol routing and request timeout for Verify.
type VerifyOptions struct {
	ModelAPI string
	Timeout  time.Duration
}

// VerifyResult mirrors Node verifyProviderCompletion with a stable ErrorKind
// for cross-language parity checks.
type VerifyResult struct {
	OK        bool   `json:"ok"`
	Model     string `json:"model"`
	Message   string `json:"message"`
	ErrorKind string `json:"errorKind,omitempty"`
}

// Verify sends at most one explicit completion request to verify that the active
// provider connection can serve the given model. List discovery and settings
// saves must never call Verify implicitly.
func Verify(ctx context.Context, c Config, model string, opts VerifyOptions, client *http.Client) VerifyResult {
	rawKey := strings.TrimSpace(c.Key)
	safeModel := model
	if rawKey != "" && strings.Contains(model, rawKey) {
		safeModel = ""
	}
	fail := func(kind, message string) VerifyResult {
		return VerifyResult{OK: false, Model: safeModel, Message: message, ErrorKind: kind}
	}
	if !ValidID(model) {
		return fail("invalid_model", "请输入有效的模型 ID。")
	}
	cfg, err := Normalize(c)
	if err != nil {
		return fail("invalid_config", "验证未通过：接口配置无效。")
	}
	if cfg.Key != "" && strings.Contains(model, cfg.Key) {
		safeModel = ""
		return fail("invalid_model", "请输入有效的模型 ID。")
	}
	u, _ := url.Parse(cfg.Base)
	if cfg.Key == "" && !loop(u) {
		return fail("key_required", "请先设置该服务商的 API Key。")
	}
	if (cfg.Provider == "opencode" || cfg.Provider == "opencode-go") &&
		opts.ModelAPI != "openai-completions" && opts.ModelAPI != "openai-responses" {
		return fail("invalid_config", "验证未通过：接口配置无效（OpenCode 仅支持目录中声明协议的模型，请先刷新模型列表后选择）。")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return fail("timeout", "验证未通过：请求超时。")
		}
		return fail("canceled", "验证未通过：请求已取消。")
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	responses := (cfg.Provider == "opencode" || cfg.Provider == "opencode-go") && opts.ModelAPI == "openai-responses"
	target := cfg.Base + "/chat/completions"
	var payload Obj
	if responses {
		target = cfg.Base + "/responses"
		payload = Obj{
			"model":             model,
			"input":             "Reply with OK.",
			"stream":            false,
			"max_output_tokens": 32,
		}
	} else {
		payload = Obj{
			"model":    model,
			"messages": []Obj{{"role": "user", "content": "Reply with OK."}},
			"stream":   false,
		}
		if cfg.Provider == "openai" || cfg.Provider == "groq" {
			payload["max_completion_tokens"] = 32
		} else {
			payload["max_tokens"] = 32
		}
	}
	rawBody, err := json.Marshal(payload)
	if err != nil {
		return fail("invalid_config", "验证未通过：接口配置无效。")
	}
	req, err := http.NewRequestWithContext(cctx, http.MethodPost, target, bytes.NewReader(rawBody))
	if err != nil {
		return fail("invalid_config", "验证未通过：接口配置无效。")
	}
	req.Header.Set("Content-Type", "application/json")
	if cfg.Key != "" {
		req.Header.Set("Authorization", "Bearer "+cfg.Key)
	}
	hc := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("redirect rejected")
		},
	}
	if client != nil {
		hc.Transport = client.Transport
		hc.Timeout = client.Timeout
	}
	resp, err := hc.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return fail("timeout", "验证未通过：请求超时。")
			}
			return fail("canceled", "验证未通过：请求已取消。")
		}
		if cctx.Err() != nil {
			return fail("timeout", "验证未通过：请求超时。")
		}
		return fail("network_or_redirect", "验证未通过：服务不可达或发生重定向。")
	}
	defer resp.Body.Close()

	if resp.StatusCode/100 != 2 {
		switch resp.StatusCode {
		case 401, 403:
			return fail("auth_rejected", "验证未通过：请检查密钥权限或账号权限。")
		case 429:
			return fail("rate_limited", "验证未通过：达到服务限额或请求过于频繁。")
		case 400, 404:
			return fail("unsupported", "验证未通过：该模型或接口不支持这次对话请求。")
		default:
			return fail(fmt.Sprintf("http_%d", resp.StatusCode), fmt.Sprintf("验证未通过：服务返回 HTTP %d。", resp.StatusCode))
		}
	}

	const maxBody = 8 << 20
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		if ctx.Err() != nil {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return fail("timeout", "验证未通过：请求超时。")
			}
			return fail("canceled", "验证未通过：请求已取消。")
		}
		if cctx.Err() != nil {
			return fail("timeout", "验证未通过：请求超时。")
		}
		return fail("invalid_response", "服务未返回有效的应答。")
	}
	if len(b) > maxBody {
		return fail("invalid_response", "服务未返回有效的应答。")
	}
	var body Obj
	if json.Unmarshal(b, &body) != nil || body == nil {
		return fail("invalid_response", "服务未返回有效的应答。")
	}
	if !verifySuccess(body, responses) {
		return fail("invalid_response", "服务未返回有效的应答。")
	}
	return VerifyResult{OK: true, Model: model, Message: "该模型已通过一次实际对话请求。"}
}

func verifySuccess(body Obj, responses bool) bool {
	if responses {
		if ss(body["object"]) != "response" || ss(body["status"]) != "completed" {
			return false
		}
		for _, item := range array(body["output"]) {
			m := asmap(item)
			if m != nil && ss(m["type"]) == "message" && ss(m["role"]) == "assistant" {
				return true
			}
		}
		return false
	}
	for _, item := range array(body["choices"]) {
		choice := asmap(item)
		if choice == nil {
			continue
		}
		msg := asmap(choice["message"])
		if msg != nil && ss(msg["role"]) == "assistant" {
			return true
		}
	}
	return false
}
