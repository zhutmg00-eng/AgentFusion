package external

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

type Target struct {
	Name           string `json:"name"`
	Kind           Kind   `json:"kind"`
	Tool           string `json:"tool,omitempty"`
	Server         string `json:"server,omitempty"`
	Script         string `json:"script,omitempty"`
	SHA256         string `json:"sha256,omitempty"`
	PluginID       string `json:"plugin,omitempty"`
	ManifestSHA256 string `json:"manifestHash,omitempty"`
}
type BridgeConfig struct {
	InstallDir, Node, DataRoot string
	Targets                    []Target
	OnStart                    func(Kind, int)
	OnClose                    func(Kind, int)
}
type observedWorker struct {
	Worker
	once  sync.Once
	after func()
}

func (w *observedWorker) Close() error { e := w.Worker.Close(); w.once.Do(w.after); return e }

// BridgeFactory is lazy: selecting a profile, listing tools or a chat with
// no external call neither looks up Node nor launches a process. Config is
// supplied by privileged host code once. No arbitrary command, PATH lookup,
// runtime args, shell, MCP endpoint or code string can be chosen by a caller.
func BridgeFactory(c BridgeConfig) (Factory, error) {
	if !filepath.IsAbs(c.InstallDir) || !filepath.IsAbs(c.DataRoot) {
		return nil, errors.New("absolute install and data roots required")
	}
	targets := map[Kind][]Target{}
	seen := map[string]bool{}
	for _, t := range c.Targets {
		if t.Name == "" || strings.HasPrefix(t.Name, "__") || seen[t.Name] {
			return nil, ErrDenied
		}
		seen[t.Name] = true
		switch t.Kind {
		case Browser:
			if t.Tool != "" && t.Tool != t.Name || !strings.HasPrefix(t.Name, "browser_") {
				return nil, ErrDenied
			}
		case MCP:
			if t.Server == "" || t.Tool == "" || t.Script == "" || !filepath.IsLocal(filepath.FromSlash(t.Script)) || len(t.SHA256) != 64 {
				return nil, ErrDenied
			}
		case Plugin:
			if t.PluginID == "" || t.Tool == "" || len(t.SHA256) != 64 || len(t.ManifestSHA256) != 64 {
				return nil, ErrDenied
			}
		default:
			return nil, ErrDenied
		}
		targets[t.Kind] = append(targets[t.Kind], t)
	}
	return func(ctx context.Context, session string, k Kind) (Worker, error) {
		if len(targets[k]) == 0 || !filepath.IsAbs(c.Node) {
			return nil, ErrUnavailable
		}
		bridge := filepath.Join(c.InstallDir, "src", "desktop", "migration_external_bridge.js")
		if f, e := os.Stat(bridge); e != nil || !f.Mode().IsRegular() {
			return nil, ErrUnavailable
		}
		tmp := filepath.Join(c.DataRoot, "temp")
		if e := os.MkdirAll(tmp, 0700); e != nil {
			return nil, e
		}
		w, e := NewProcess(ctx, ProcessSpec{Program: c.Node, Args: []string{bridge}, Dir: c.InstallDir, Env: map[string]string{"FUSION_DATA_ROOT": c.DataRoot, "TEMP": tmp, "TMP": tmp, "TMPDIR": tmp}})
		if e != nil {
			return nil, e
		}
		pid := w.(*lineWorker).cmd.Process.Pid
		if c.OnStart != nil {
			c.OnStart(k, pid)
		}
		tracked := &observedWorker{Worker: w, after: func() {
			if c.OnClose != nil {
				c.OnClose(k, pid)
			}
		}}
		configuration, e := json.Marshal(struct {
			Kind    Kind     `json:"kind"`
			Targets []Target `json:"targets"`
		}{k, targets[k]})
		if e == nil {
			_, e = w.Call(ctx, Invocation{ID: "init", Session: session, Name: "__init__", Args: configuration})
		}
		if e != nil {
			tracked.Close()
			return nil, ErrUnavailable
		}
		return tracked, nil
	}, nil
}
