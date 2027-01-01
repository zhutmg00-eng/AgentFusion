package sessionflow

import (
	"agentfusion/native/internal/kernel/external"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"runtime"
	"strings"
)

// ExternalOptions are injected by the trusted host on an isolated migration
// profile, never from a model, generic HTTP request, or project file.
type ExternalOptions struct {
	InstallDir, Node, DataRoot string
	AllowBrowserClose          bool
	Approve                    external.Approve
	OnStart, OnClose           func(external.Kind, int)
}
type externalService struct{ sup *external.Supervisor }

func newExternalService(o *ExternalOptions) (*externalService, error) {
	if o == nil || !o.AllowBrowserClose {
		return nil, nil
	}
	if o.Approve == nil {
		return nil, errors.New("browser_close requires a fresh-approval callback")
	}
	f, e := external.BridgeFactory(external.BridgeConfig{InstallDir: o.InstallDir, Node: o.Node, DataRoot: o.DataRoot, Targets: []external.Target{{Name: "browser_close", Kind: external.Browser}}, OnStart: o.OnStart, OnClose: o.OnClose})
	if e != nil {
		return nil, e
	}
	u, e := external.New([]external.Tool{{Name: "browser_close", Kind: external.Browser, AlwaysAsk: true}}, f, o.Approve)
	if e != nil {
		return nil, e
	}
	return &externalService{u}, nil
}

// Turn IDs and session IDs are locally generated and cannot contain NUL.
func extScope(sid, tid string) string { return sid + "\x1f" + tid }
func validScope(sid, tid string) bool {
	return sid != "" && tid != "" && !strings.ContainsAny(sid+tid, "\x00\x1f")
}
func (e *externalService) Scope(sid, tid string, ro bool) bool {
	if e == nil || ro || !validScope(sid, tid) {
		return false
	}
	return e.sup.Configure(extScope(sid, tid), external.Policy{Browser: true, Tools: map[string]bool{"browser_close": true}}) == nil
}
func (e *externalService) Spec() M {
	return spec("browser_close", "关闭本次授权的隔离浏览器会话；每次调用独立批准。", M{})
}
func (e *externalService) Run(ctx context.Context, sid, tid string, ro bool, c M) M {
	if e == nil || ro || !validScope(sid, tid) || s(c["name"]) != "browser_close" || s(c["id"]) == "" {
		return toolResult(c, "external capability disabled", true)
	}
	args, ok := c["args"].(map[string]any)
	if c["args"] != nil && (!ok || len(args) > 0) {
		return toolResult(c, "browser_close does not accept arguments", true)
	}
	raw, er := e.sup.Invoke(ctx, external.Invocation{ID: s(c["id"]), Session: extScope(sid, tid), Name: "browser_close", Args: json.RawMessage("{}")})
	if er != nil {
		return toolResult(c, er.Error(), true)
	}
	var result struct {
		Details struct {
			Closed bool `json:"closed"`
		} `json:"details"`
	}
	if er = json.Unmarshal(raw, &result); er != nil || !result.Details.Closed {
		return toolResult(c, "external runtime did not confirm close", true)
	}
	return toolResult(c, "浏览器会话已关闭。", false)
}
func (e *externalService) Stop(sid, tid string) error {
	if e == nil {
		return nil
	}
	return e.sup.StopSession(extScope(sid, tid))
}
func (e *externalService) Close() error {
	if e == nil {
		return nil
	}
	return e.sup.Close()
}
func (v *Server) routeAutomation(req *http.Request, body M) (int, any, error) {
	// Never wait for helper or pending-approval cancellation while holding v.mu.
	// SetExternal uses the same order before replacing the binding.
	v.automationMu.Lock()
	defer v.automationMu.Unlock()
	v.mu.Lock()
	if v.closing {
		v.mu.Unlock()
		return 0, nil, bad(503, "试用服务已关闭")
	}
	ext := v.external
	stopped := v.automationStopped
	switch req.URL.Path {
	case "/api/automation/status":
		if req.Method != "GET" {
			v.mu.Unlock()
			return 0, nil, bad(405, "状态只支持 GET")
		}
	case "/api/automation/kill":
		if req.Method != "POST" {
			v.mu.Unlock()
			return 0, nil, bad(405, "急停只支持 POST")
		}
		if e := checkedKeys(body, "stopped"); e != nil {
			v.mu.Unlock()
			return 0, nil, e
		}
		desired := true
		if a, ok := body["stopped"]; ok {
			var typed bool
			typed, ok = a.(bool)
			if !ok {
				v.mu.Unlock()
				return 0, nil, bad(400, "stopped 必须为布尔值")
			}
			desired = typed
		}
		// While resuming keep the public gate closed until Reset returns. Clearing
		// it enables a NEW scoped turn only, never replays old approvals or calls.
		if desired {
			v.automationStopped = true
		}
		v.mu.Unlock()
		if ext != nil {
			var e error
			if desired {
				e = ext.sup.EmergencyStop()
			} else {
				e = ext.sup.Reset()
			}
			if e != nil {
				return 0, nil, bad(503, "外部运行时未确认状态变更")
			}
		}
		v.mu.Lock()
		v.automationStopped = desired
		stopped = desired
	default:
		v.mu.Unlock()
		return 0, nil, bad(404, "unknown automation route")
	}
	v.mu.Unlock()
	// "Available" refers to a real page/device driver, not a compiled method or
	// lazily configured close-only fixture. The host never probes a user browser.
	reason := "未配置外部浏览器"
	if ext != nil {
		reason = "仅启用隔离会话关闭验收，不提供网页交互"
	}
	res := M{"browser": M{"available": false, "driver": "none", "activeSessions": 0, "reason": reason, "emergencyStopped": stopped}, "computer": M{"available": false, "driver": "none", "platform": runtime.GOOS, "reason": "试验未启用桌面控制", "emergencyStopped": stopped}, "emergency_stopped": stopped}
	if req.Method == "POST" {
		res["ok"] = true
		res["stopped"] = stopped
		res["closed_sessions"] = 0
	}
	return 200, res, nil
}
