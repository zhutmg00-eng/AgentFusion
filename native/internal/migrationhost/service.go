package migrationhost

import (
	"agentfusion/native/internal/kernel/persistence"

	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type App interface {
	IsPilotDeleted(context.Context, string) (bool, error)
	http.Handler
	Close() error
}
type Factory func(ctx context.Context, root, endpoint string, publish func(thread, topic, sender string, payload any, persistent bool) error) (App, error)
type Options struct {
	Standalone                            bool
	DataRoot, Endpoint, Version, Protocol string
	Open                                  Factory
}
type Instance struct {
	BaseURL, Token string
	Done           chan struct{}
	stop           context.CancelFunc
	server         *http.Server
	app            App
	events         *bus
	owner          *os.File
	once           sync.Once
	err            error
	gate           sync.Mutex
	stopping       bool
	handlers       sync.WaitGroup
}

func Start(parent context.Context, o Options) (*Instance, error) {
	if parent == nil || o.Open == nil {
		return nil, errors.New("missing pilot service dependencies")
	}
	protocol, e := NormalizeProtocol(o.Protocol)
	if e != nil {
		return nil, e
	}
	prepare := PrepareRoot
	if o.Standalone {
		prepare = PrepareStandalone
	}
	root, e := prepare(o.DataRoot)
	if e != nil {
		return nil, e
	}
	owner, e := lockOwner(filepath.Join(root, "pilot-owner.lock"))
	if e != nil {
		return nil, fmt.Errorf("另一个 Go 试用会话正在使用此数据根：%w", e)
	}
	ready := false
	defer func() {
		if !ready {
			owner.Close()
		}
	}()
	endpoint := ""
	if !o.Standalone {
		endpoint, e = VerifyEndpoint(parent, o.Endpoint)
	}
	if e != nil {
		return nil, e
	}
	openBus := newBus
	if o.Standalone {
		openBus = newDurableBus
	}
	bus, e := openBus(root)
	if e != nil {
		return nil, e
	}
	defer func() {
		if !ready {
			bus.close()
		}
	}()
	key := make([]byte, 32)
	if _, e = rand.Read(key); e != nil {
		return nil, e
	}
	ln, e := net.Listen("tcp4", "127.0.0.1:0")
	if e != nil {
		return nil, e
	}
	ctx, stop := context.WithCancel(parent)
	backend, e := o.Open(ctx, root, endpoint, bus.publish)
	if e == nil && backend != nil {
		e = bus.reconcile(ctx, backend.IsPilotDeleted)
		if e == nil && o.Standalone {
			if sink, ok := backend.(interface {
				BindTerminalSink(func(persistence.TerminalBatch) (bool, error)) error
			}); ok {
				e = sink.BindTerminalSink(bus.publishTerminal)
			}
		}
		if e != nil {
			_ = backend.Close()
		}
	}
	if e == nil && backend == nil {
		e = errors.New("missing pilot backend")
	}
	if e != nil {
		stop()
		ln.Close()
		bus.close()
		return nil, e
	}
	p := &Instance{BaseURL: "http://" + ln.Addr().String(), Token: hex.EncodeToString(key), Done: make(chan struct{}), stop: stop, events: bus, app: backend, owner: owner}
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	began := time.Now()
	var requests atomic.Uint64
	p.server = &http.Server{ReadHeaderTimeout: 4 * time.Second, IdleTimeout: 40 * time.Second, MaxHeaderBytes: 16 << 10, BaseContext: func(net.Listener) context.Context { return ctx }}
	p.server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.gate.Lock()
		if p.stopping {
			p.gate.Unlock()
			reject(w, 503, "stopping")
			return
		}
		p.handlers.Add(1)
		p.gate.Unlock()
		defer p.handlers.Done()
		requests.Add(1)
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		hostname, portValue, er := net.SplitHostPort(r.Host)
		if er != nil || portValue != port || (hostname != "127.0.0.1" && hostname != "localhost" && hostname != "::1") {
			reject(w, 403, "invalid host")
			return
		}
		if r.URL.IsAbs() && (r.URL.Host != r.Host || r.URL.Scheme != "http") {
			reject(w, 400, "invalid target")
			return
		}
		if len(r.Header.Values("Authorization")) != 1 || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+p.Token)) != 1 {
			reject(w, 401, "unauthorized")
			return
		}
		if _, ok := r.Header["Origin"]; ok || r.Header.Get("Sec-Fetch-Site") == "cross-site" || r.Header.Get("Sec-Fetch-Site") == "same-site" {
			reject(w, 403, "desktop only")
			return
		}
		if r.Method == "OPTIONS" {
			w.WriteHeader(204)
			return
		}
		path := r.URL.Path
		if !strings.HasPrefix(path, "/api/") {
			reject(w, 404, "not found")
			return
		}
		limit := int64(2 << 20)
		if r.Method == "POST" && (path == "/api/sessions" || strings.HasPrefix(path, "/api/sessions/") && strings.HasSuffix(path, "/messages")) {
			limit = 10 << 20
		}
		r.Body = http.MaxBytesReader(w, r.Body, limit)
		if o.Standalone && strings.HasPrefix(path, "/api/thread/") && strings.HasSuffix(path, "/events") {
			bus.serveThread(w, r)
			return
		}
		if path == "/api/events" {
			if r.Method != "GET" {
				reject(w, 405, "method not allowed")
				return
			}
			bus.serveEvents(w, r)
			return
		}
		if o.Standalone || path == "/api/automation/status" || path == "/api/automation/kill" || path == "/api/approval/mode" || path == "/api/approvals" || strings.HasPrefix(path, "/api/approvals/") || path == "/api/sessions" || strings.HasPrefix(path, "/api/sessions/") || path == "/api/artifacts" || strings.HasPrefix(path, "/api/artifacts/") || strings.HasPrefix(path, "/api/projects/") && strings.HasSuffix(path, "/artifacts") {
			backend.ServeHTTP(w, r)
			return
		}
		if r.Method != "GET" {
			reject(w, http.StatusNotImplemented, "Go pilot does not support this operation")
			return
		}
		work := filepath.Join(root, "workspace")
		switch path {
		case "/api/health":
			writeJSON(w, 200, map[string]any{"status": "ok", "service": "agentfusion", "version": o.Version, "model": ModelID, "default_model": ModelID, "data_root": root, "workspace_root": work, "kernel": "go-pilot", "kernel_version": "pilot-1", "gateway": map[string]any{"ok": true, "models": 1, "url": endpoint}, "requests": requests.Load(), "uptime_ms": time.Since(began).Milliseconds(), "wiring": map[string]any{"mode": "explicit-loopback-fixture", "node": false}, "errors": []string{}})
		case "/api/projects":
			writeJSON(w, 200, map[string]any{"active_project_id": ProjectID, "projects": []any{map[string]any{"id": ProjectID, "name": "Go 合成试用", "root_path": work, "active": true, "exists": true}}})
		case "/api/presets":
			writeJSON(w, 200, map[string]any{"default_preset": "collaborate", "presets": []any{map[string]any{"key": "collaborate", "label": "隔离工作区", "description": "仅本机合成模型与指定的试用目录", "allow_subagents": true, "subagents": []string{"worker", "explore", "researcher", "reviewer"}}}})
		case "/api/models":
			writeJSON(w, 200, map[string]any{"object": "list", "data": []any{map[string]any{"id": ModelID, "name": ModelID, "source": "local-fixture", "api": protocol, "input": []string{"text"}}}, "current_model": ModelID, "provider": "local-fixture", "gateway_url": endpoint, "gateway_ok": true})
		case "/api/settings":
			writeJSON(w, 200, map[string]any{"model": ModelID, "provider": "local-fixture", "gateway_url": endpoint, "api_key_configured": false, "credential_persistence": "none", "workspace_root": work, "data_root": root, "kernel": "go-pilot", "kernel_version": "pilot-1", "version": o.Version, "aux": nil})
		default:
			reject(w, 501, "Go pilot does not support this operation")
		}
	})
	ready = true
	go func() {
		if er := p.server.Serve(ln); er != nil && !errors.Is(er, http.ErrServerClosed) {
			go p.Shutdown()
		}
	}()
	go func() {
		select {
		case <-parent.Done():
			p.Shutdown()
		case <-p.Done:
		}
	}()
	return p, nil
}
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func reject(w http.ResponseWriter, status int, why string) {
	writeJSON(w, status, map[string]string{"error": why})
}

// Shutdown first denies new work and cancels the service/request contexts.
// Closing all sockets also reclaims accepted-but-unused connections (Go's
// graceful HTTP shutdown otherwise waits up to 5s for StateNew). Release the
// writer lock only after every active handler and background run has stopped.
func (p *Instance) Shutdown() error {
	p.once.Do(func() {
		p.gate.Lock()
		p.stopping = true
		p.gate.Unlock()
		p.stop()
		p.events.close()
		go func() {
			defer close(p.Done)
			if e := p.server.Close(); e != nil && !errors.Is(e, http.ErrServerClosed) {
				p.err = e
			}
			p.handlers.Wait()
			if e := p.app.Close(); p.err == nil {
				p.err = e
			}
			if e := p.owner.Close(); p.err == nil {
				p.err = e
			}
		}()
	})
	select {
	case <-p.Done:
		return p.err
	case <-time.After(8 * time.Second):
		return errors.New("pilot stop still draining; writer lock remains held")
	}
}

// NormalizeProtocol rejects unknown pilot routes before any local request or state write.
func NormalizeProtocol(s string) (string, error) {
	switch s {
	case "", "openai-completions":
		return "openai-completions", nil
	case "openai-responses", "anthropic-messages":
		return s, nil
	default:
		return "", errors.New("不支持的 Go 试用协议")
	}
}
