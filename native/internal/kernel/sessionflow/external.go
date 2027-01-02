package sessionflow

import (
	"agentfusion/native/internal/kernel/external"
	"context"
	"net/http"
	"runtime"
	"strings"
)

type externalService struct {
	sup   *external.Supervisor
	tools map[string]nativeTool
	names []string
}

// Turn IDs and session IDs are locally generated and cannot contain NUL.
func extScope(sid, tid string) string { return sid + "\x1f" + tid }
func validScope(sid, tid string) bool {
	return sid != "" && tid != "" && !strings.ContainsAny(sid+tid, "\x00\x1f")
}
func (e *externalService) Run(ctx context.Context, sid, tid string, ro bool, c M) M {
	if e == nil || e.tools == nil || ro || !validScope(sid, tid) || s(c["id"]) == "" || !e.sup.Available(extScope(sid, tid), s(c["name"])) {
		return toolResult(c, "external capability disabled", true)
	}
	return e.runNative(ctx, sid, tid, c)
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
	// SetNativeTools uses the same order before replacing the binding.
	v.automationMu.Lock()
	defer v.automationMu.Unlock()
	v.mu.Lock()
	if v.closing {
		v.mu.Unlock()
		return 0, nil, bad(503, "服务已关闭")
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
	// "Available" refers to a real page/device driver. The host never probes a user browser.
	reason := "未配置外部浏览器"
	if ext.hasBrowser() {
		reason = "已绑定按需浏览器驱动，尚未探测"
	}
	res := M{"browser": M{"available": false, "driver": "none", "activeSessions": 0, "reason": reason, "emergencyStopped": stopped}, "computer": M{"available": false, "driver": "none", "platform": runtime.GOOS, "reason": "未启用桌面控制", "emergencyStopped": stopped}, "emergency_stopped": stopped}
	if req.Method == "POST" {
		res["ok"] = true
		res["stopped"] = stopped
		res["closed_sessions"] = 0
	}
	return 200, res, nil
}
