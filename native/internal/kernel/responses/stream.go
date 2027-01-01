package responses

import (
	"agentfusion/native/internal/kernel/sse"
	"agentfusion/native/internal/kernel/transport"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

const maxJSONBytes = 32 << 20

var errTerminal = errors.New("responses: stop decoding")

func aborted() obj {
	return obj{"type": "error", "message": "aborted", "retryable": false, "code": "aborted"}
}
func modelError(message string, retry bool) obj {
	return obj{"type": "error", "message": message, "retryable": retry}
}

// Stream sends one request and emits ordered kernel events. Provider/transport
// failures are terminal error events; an error returned by the consumer is
// returned unchanged and never converted to a retry. No request is replayed.
func Stream(ctx context.Context, model, request map[string]any, apiKey string, client *http.Client, emit func(map[string]any) error) error {
	if ctx == nil || emit == nil {
		return errors.New("responses: context and event consumer required")
	}
	if ctx.Err() != nil {
		return emit(aborted())
	}
	st := newState(s(model["id"]), apiKey, emit)
	body, e := BuildRequest(model, request)
	if e != nil {
		return emit(modelError("模型请求编码失败", false))
	}
	encoded, e := marshal(body)
	if e != nil {
		return emit(modelError("模型请求编码失败", false))
	}
	base, e := transport.Endpoint(s(model["baseUrl"]))
	if e != nil {
		return emit(modelError("模型请求地址无效："+e.Error(), false))
	}
	target := base + "/responses"
	guard := transport.NewGuard(ctx, client)
	defer guard.Close()
	req, e := http.NewRequestWithContext(guard.Context(), http.MethodPost, target, bytes.NewReader(encoded))
	if e != nil {
		return emit(modelError("模型请求地址无效", false))
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	// Node fetch redirect:error refuses all 3xx. Do not follow even same-origin
	// redirects, or let a caller-supplied redirect hook replay our POST.
	// No total deadline: the guard bounds header wait and body inactivity only.
	req.GetBody = nil
	resp, e := guard.Do(client, req)
	if e != nil {
		if ctx.Err() != nil {
			return emit(aborted())
		}
		if errors.Is(e, transport.ErrHeaderTimeout) {
			return emit(modelError("模型请求失败："+e.Error(), true))
		}
		return emit(modelError("模型请求失败", true))
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 && resp.Header.Get("Location") != "" {
		return emit(modelError("模型请求失败：重定向被拒绝", true))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		buf, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		if ctx.Err() != nil {
			return emit(aborted())
		}
		detail := redact(string(buf), apiKey)
		m := fmt.Sprintf("模型请求失败（HTTP %d）", resp.StatusCode)
		if detail != "" {
			m += "：" + detail
		}
		out := modelError(m, resp.StatusCode == 408 || resp.StatusCode == 429 || resp.StatusCode >= 500)
		out["code"] = resp.StatusCode
		return emit(out)
	}
	if e = emit(obj{"type": "start", "model": st.model}); e != nil {
		return e
	}
	if strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "json") {
		b, e := io.ReadAll(io.LimitReader(resp.Body, maxJSONBytes+1))
		if ctx.Err() != nil {
			return emit(aborted())
		}
		var p obj
		if e != nil || len(b) > maxJSONBytes || json.Unmarshal(b, &p) != nil || p == nil {
			return emit(modelError("模型响应格式无法解析", true))
		}
		_, outputOK := p["output"].([]any)
		if p["error"] != nil && !outputOK {
			return emit(st.fail(p))
		}
		if p["object"] == "response" || outputOK {
			return st.finish(p)
		}
		return emit(modelError("模型响应格式无法解析", true))
	}
	terminal := false
	var sinkErr error
	e = sse.Decode(resp.Body, 0, func(f sse.Frame) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		data := strings.TrimSpace(f.Data)
		if data == "" {
			return nil
		}
		if data == "[DONE]" {
			return errTerminal
		}
		var p obj
		if json.Unmarshal([]byte(data), &p) != nil || p == nil {
			return nil
		}
		typ := f.Event
		if p["type"] != nil {
			typ = s(p["type"])
		}
		var err error
		terminal, err = st.process(typ, p)
		if err != nil {
			sinkErr = err
			return err
		}
		if terminal {
			return errTerminal
		}
		return nil
	})
	if sinkErr != nil {
		return sinkErr
	}
	if terminal {
		return nil
	}
	if ctx.Err() != nil {
		return emit(aborted())
	}
	if e != nil && !errors.Is(e, errTerminal) {
		if x := guard.Expired(); x != nil {
			return emit(modelError("模型流中断："+x.Error(), true))
		}
		return emit(modelError("模型流中断", true))
	}
	return emit(modelError("模型流在 response.completed 前中断", true))
}
