package sessionflow

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"agentfusion/native/internal/kernel/catalog"
	"agentfusion/native/internal/kernel/execution"
	"agentfusion/native/internal/kernel/gateway"
	"agentfusion/native/internal/kernel/persistence"
	"agentfusion/native/internal/kernel/turn"
	"agentfusion/native/internal/kernel/usage"
)

type Vault interface {
	Protect([]byte) ([]byte, error)
	Unprotect([]byte) ([]byte, error)
}

type desktopProfile struct {
	Approval *approvalConfig `json:",omitempty"`
	Aux      *desktopAuxConfig
	Theme    string
	Projects []projectBinding
	Active   string
	Config   catalog.Config
	Models   []M
	Model    string
}
type desktopState struct {
	auxJobs    map[string]*auxWork
	auxSlot    chan struct{}
	tickets    map[string]*admission
	vault      Vault
	client     *http.Client
	profile    desktopProfile
	generation uint64
	verified   M
}

func (p desktopProfile) source() string { return p.Config.Provider + "\n" + p.Config.Base }
func (p desktopProfile) find(id string) M {
	for _, m := range p.Models {
		if m["id"] == id {
			return m
		}
	}
	return nil
}
func (p desktopProfile) selected() M { return p.find(p.Model) }
func (d *desktopState) restore(db *persistence.DB) error {
	sealed, e := db.DesktopProfile()
	if e != nil || sealed == "" {
		return e
	}
	cipher, e := base64.StdEncoding.DecodeString(sealed)
	if e == nil {
		raw, err := d.vault.Unprotect(cipher)
		if err == nil && json.Unmarshal(raw, &d.profile) == nil {
			if d.profile.Config == (catalog.Config{}) && len(d.profile.Models) == 0 && d.profile.Model == "" {
				return nil
			}
			cfg, err := catalog.Normalize(d.profile.Config)
			if err == nil && cfg == d.profile.Config && (d.profile.Model == "" && len(d.profile.Models) == 0 || d.profile.selected() != nil) {
				for _, m := range d.profile.Models {
					catalog.UpgradeCachedModel(m, d.profile.Config)
				}
				return nil
			}
		}
	}
	return errors.New("无法解密或校验 Go 连接配置，未覆盖原记录")
}

func (v *Server) commitProfile(p desktopProfile) error {
	d := v.desktop
	// Validate before the transaction. No request can start with the new
	// credential until both the sealed profile and the gateway agree.
	if _, e := gateway.New(p.Models, p.Model, p.Config.Key, d.client); e != nil {
		return bad(400, "模型配置不合法")
	}
	raw, e := json.Marshal(p)
	if e != nil {
		return e
	}
	cipher, e := d.vault.Protect(raw)
	if e != nil || len(cipher) == 0 {
		return bad(409, "系统凭据保护不可用，未保存")
	}
	if e = v.db.SaveDesktopProfile(base64.StdEncoding.EncodeToString(cipher)); e != nil {
		return e
	}
	if e = v.gw.Replace(p.Models, p.Model, p.Config.Key); e != nil {
		return e
	}
	v.resetAux()
	d.profile = p
	d.verified = nil
	d.generation++
	return nil
}

func desktopRoute(path string) bool {
	switch path {
	case "/api/session-admission", "/api/session-admission/cancel", "/api/health", "/api/settings", "/api/projects", "/api/presets", "/api/models", "/api/models/refresh", "/api/models/verify":
		return true
	}
	return false
}

func (v *Server) profileView(path string) M {
	p := v.desktop.profile
	ready := p.selected() != nil
	switch path {
	case "/api/health":
		return M{"status": "ok", "service": "agentfusion", "version": "0.4.1", "model": p.Model, "default_model": p.Model, "kernel": "Go", "kernel_version": "desktop-v1", "data_root": v.root, "workspace_root": v.workspace, "sessions": len(v.records), "gateway": M{"ok": ready, "models": len(p.Models), "url": p.Config.Base, "model_transport": "go", "catalog_transport": "go", "session_compute": "go-native-v1", "admission_protocol": 1}, "wiring": M{"node": false, "storage": "go", "mode": "in-process"}, "errors": []string{}}
	case "/api/projects":
		projects := []M{}
		for _, p := range v.projectList() {
			projects = append(projects, v.projectView(p))
		}
		return M{"active_project_id": v.activeProject(), "projects": projects}
	case "/api/presets":
		var presets []M
		for _, item := range [][2]string{{"collaborate", "协作"}, {"plan", "先规划"}, {"goal", "目标驱动"}, {"review", "只读审查"}, {"research", "只读调研"}} {
			presets = append(presets, M{"key": item[0], "label": item[1], "allow_subagents": len(presets) < 3})
		}
		return M{"default_preset": "collaborate", "presets": presets}
	case "/api/settings":
		mode := "none"
		if p.Config.Key != "" {
			mode = "os"
		}
		return M{"model": p.Model, "provider": p.Config.Provider, "gateway_url": p.Config.Base, "api_key_configured": p.Config.Key != "", "credential_persistence": mode, "workspace_root": v.workspace, "data_root": v.root, "kernel": "Go", "kernel_version": "desktop-v1", "version": "0.4.1", "theme": p.Theme, "aux": v.auxView()}
	}
	data := make([]M, 0, len(p.Models))
	for _, m := range p.Models {
		data = append(data, M{"id": m["id"], "name": m["name"], "api": m["api"], "source": m["source"], "input": m["input"]})
	}
	return M{"object": "list", "data": data, "gateway_ok": ready, "gateway_url": p.Config.Base, "provider": p.Config.Provider, "current_model": p.Model}
}

func (v *Server) desktopAPI(req *http.Request, b M) (int, any, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.closing {
		return 0, nil, bad(503, "服务正在关闭")
	}
	path := req.URL.Path
	if path == "/api/session-admission" || path == "/api/session-admission/cancel" {
		if req.Method != "POST" {
			return 0, nil, bad(405, "仅支持 POST")
		}
		return v.admissionAPI(path, b)
	}
	refresh := path == "/api/models/refresh" && req.Method == "POST" || path == "/api/models" && req.Method == "GET" && req.URL.Query().Get("refresh") == "1"
	if req.Method == "GET" && !refresh && path != "/api/models/verify" && path != "/api/models/refresh" {
		return 200, v.profileView(path), nil
	}
	if path == "/api/projects" && req.Method == "POST" {
		return v.addProject(b)
	}
	verify := path == "/api/models/verify" && req.Method == "POST"
	if !verify && !refresh && !(path == "/api/settings" && req.Method == "PUT") {
		return 0, nil, bad(405, "不支持的请求方法")
	}
	if len(v.runs) > 0 {
		return 0, nil, bad(409, "请等待当前任务结束后修改模型连接")
	}
	d := v.desktop
	p, gen := d.profile, d.generation
	stale := func() bool { return req.Context().Err() != nil || v.closing || gen != d.generation || len(v.runs) > 0 }
	if verify {
		if e := checkedKeys(b, "model"); e != nil {
			return 0, nil, e
		}
		name := s(b["model"])
		model := p.find(name)
		if model == nil {
			var e error
			model, e = catalog.Manual(p.Config, name)
			if e != nil {
				return 0, nil, bad(400, "无效的手动模型")
			}
		}
		v.mu.Unlock()
		result := catalog.Verify(req.Context(), p.Config, name, catalog.VerifyOptions{ModelAPI: s(model["api"])}, d.client)
		v.mu.Lock()
		if stale() {
			return 0, nil, bad(409, "连接已变化，请重新验证")
		}
		d.verified = nil
		if result.OK {
			d.verified = model
		}
		return 200, result, nil
	}
	if e := checkedKeys(b, "provider", "gateway_url", "api_key", "model", "aux", "theme"); e != nil {
		return 0, nil, e
	}
	for k, x := range b {
		if k == "aux" {
			continue
		}
		if _, ok := x.(string); !ok {
			return 0, nil, bad(400, "配置字段须为文本")
		}
	}
	if refresh && len(b) > 0 {
		return 0, nil, bad(400, "刷新不接受其他配置")
	}
	if !refresh && (b["aux"] != nil || b["theme"] != nil) && len(b) <= 2 && b["provider"] == nil && b["gateway_url"] == nil && b["api_key"] == nil && b["model"] == nil {
		if raw, ok := b["aux"]; ok {
			a, e := p.auxConfig(raw)
			if e != nil {
				return 0, nil, e
			}
			p.Aux = a
		}
		if t, ok := b["theme"].(string); ok {
			switch t {
			case "light", "dark", "system":
				p.Theme = t
			default:
				return 0, nil, bad(400, "主题值无效")
			}
		}
		if e := v.commitProfile(p); e != nil {
			return 0, nil, e
		}
		return 200, v.profileView(path), nil
	}
	cfg := p.Config
	if name, ok := b["provider"].(string); ok && name != cfg.Provider {
		cfg.Provider = name
		cfg.Base = ""
	}
	if base, ok := b["gateway_url"].(string); ok {
		cfg.Base = base
	}
	key, explicit := b["api_key"].(string)
	cfg.Key = key
	cfg, e := catalog.Normalize(cfg)
	if e != nil {
		return 0, nil, bad(400, "请检查服务商、接口地址和密钥格式")
	}
	if cfg.Provider == p.Config.Provider && cfg.Base == p.Config.Base && !explicit {
		cfg.Key = p.Config.Key
	}
	changed := cfg != p.Config
	if changed {
		p = desktopProfile{Config: cfg, Projects: p.Projects, Active: p.Active, Theme: p.Theme}
	}
	if changed || refresh {
		v.mu.Unlock()
		models, err := catalog.Discover(req.Context(), cfg, d.client)
		v.mu.Lock()
		if stale() {
			return 0, nil, bad(409, "模型连接已变化，未应用旧结果")
		}
		if err != nil && !changed {
			return 0, nil, bad(502, "目录刷新失败，原目录已保留")
		}
		if err == nil {
			p.Models = models
			if p.selected() == nil {
				p.Model = s(models[0]["id"])
			}
		}
	}
	if model, ok := b["model"].(string); ok {
		if model == "" {
			return 0, nil, bad(400, "请选择模型")
		}
		if p.find(model) == nil {
			if changed || d.verified == nil || d.verified["id"] != model {
				return 0, nil, bad(400, "请先在当前连接验证模型")
			}
			p.Models = append(append([]M(nil), p.Models...), d.verified)
		}
		p.Model = model
	}
	if raw, ok := b["aux"]; ok {
		a, e := p.auxConfig(raw)
		if e != nil {
			return 0, nil, e
		}
		p.Aux = a
	}
	if a := p.Aux; a != nil && a.Model != "" && p.find(a.Model) == nil {
		p.Aux = nil
	}
	if theme, ok := b["theme"].(string); ok {
		switch theme {
		case "light", "dark", "system":
			p.Theme = theme
		default:
			return 0, nil, bad(400, "主题值无效")
		}
	}
	if stale() {
		return 0, nil, bad(409, "连接已变更")
	}
	if e := v.commitProfile(p); e != nil {
		return 0, nil, e
	}
	return 200, v.profileView(path), nil
}

func (v *Server) fileApproval(sid, tid string) func(context.Context, execution.Request) (execution.Decision, error) {
	if v.desktop == nil {
		return nil
	}
	return func(ctx context.Context, r execution.Request) (execution.Decision, error) {
		preview := M{}
		for k, x := range r.Args {
			if text, ok := x.(string); ok && len(text) > 1024 {
				x = strings.ToValidUTF8(text[:1024], "") + "…"
				preview["bytes"] = len(text)
			}
			preview[k] = x
		}
		v.mu.Lock()
		task := v.records[sid].Title
		v.mu.Unlock()
		allowed, e := v.approve(ctx, approvalAsk{sid: sid, tid: tid, call: fmt.Sprintf("%d:%s", r.Step, r.CallID), name: r.Name, preview: preview, inside: true, actor: "主代理", task: task})
		return execution.Decision{SessionID: sid, CallID: r.CallID, Nonce: r.Nonce, Allow: allowed}, e
	}
}

// One terminal provider event per independent main/child request. Repeated
// usage snapshots within a stream never cause multiple ledger inserts.
func (v *Server) accountedStream(sid, actor string) turn.StreamFunc {
	if v.desktop == nil {
		return v.gw.Stream
	}
	return func(ctx context.Context, req M, emit func(M) error) error {
		start := time.Now()
		return v.gw.Stream(ctx, req, func(ev M) error {
			if ev["type"] == "finish" {
				raw, e := json.Marshal(o(ev["message"])["usage"])
				var u usage.Usage
				if e != nil || json.Unmarshal(raw, &u) != nil {
					return errors.New("invalid usage")
				}
				if e = v.db.RecordDesktopUsage(ctx, sid, actor, s(req["modelId"]), now(), time.Since(start).Milliseconds(), u); e != nil {
					return e
				}
			}
			return emit(ev)
		})
	}
}
