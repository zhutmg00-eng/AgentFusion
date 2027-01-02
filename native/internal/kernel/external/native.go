package external

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
)

// NativeSpec is trusted local configuration, never read from the model or
// negotiated with an external program. Each kind owns one worker per turn.
type NativeSpec struct {
	Kind         Kind         `json:"kind"`
	Program      string       `json:"program"`
	SHA256       string       `json:"sha256"`
	Script       string       `json:"script,omitempty"`
	ScriptSHA256 string       `json:"script_sha256,omitempty"`
	Tools        []NativeTool `json:"tools"`
}
type NativeTool struct {
	Name        string         `json:"name"`
	Method      string         `json:"method,omitempty"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}
type manifest struct {
	Version  int          `json:"version"`
	Runtimes []NativeSpec `json:"runtimes"`
}

var toolID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)
var mcpName = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,128}$`)
var browserName = regexp.MustCompile(`^browser_(open|snapshot|find|wait|tab_list|tab_select|screenshot|click|type|press|scroll|table_rows|read_pages|eval|close)$`)

func localFile(path string) bool {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || strings.ContainsAny(path, "\r\n\x00") {
		return false
	}
	if runtime.GOOS == "windows" && (len(filepath.VolumeName(path)) != 2 || strings.Contains(path[2:], ":")) {
		return false
	}
	return true
}

func validBinding(path, hash string) bool {
	b, e := hex.DecodeString(hash)
	return localFile(path) && e == nil && len(b) == sha256.Size
}

func LoadNative(file string) ([]NativeSpec, error) {
	if !localFile(file) {
		return nil, ErrDenied
	}
	st, e := os.Lstat(file)
	if e != nil || !st.Mode().IsRegular() || st.Size() > 256<<10 {
		return nil, ErrDenied
	}
	f, e := os.Open(file)
	if e != nil {
		return nil, ErrDenied
	}
	defer f.Close()
	r := &io.LimitedReader{R: f, N: (256 << 10) + 1}
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	var m manifest
	if dec.Decode(&m) != nil || dec.Decode(new(any)) != io.EOF || r.N == 0 || m.Version != 1 || len(m.Runtimes) == 0 {
		return nil, ErrDenied
	}
	kinds := map[Kind]int{}
	seen := map[string]bool{}
	for _, s := range m.Runtimes {
		if (s.Kind == Browser && kinds[s.Kind] > 0) || kinds[s.Kind] >= 4 || !validBinding(s.Program, s.SHA256) || runtime.GOOS == "windows" && !strings.EqualFold(filepath.Ext(s.Program), ".exe") || len(s.Tools) == 0 {
			return nil, ErrDenied
		}
		if (s.Script != "" || s.ScriptSHA256 != "") && !validBinding(s.Script, s.ScriptSHA256) {
			return nil, ErrDenied
		}
		kinds[s.Kind]++
		for _, t := range s.Tools {
			if seen[t.Name] || len(seen) >= 32 || !toolID.MatchString(t.Name) || strings.TrimSpace(t.Description) == "" || len(t.Description) > 1024 || t.Parameters["type"] != "object" || t.Parameters["additionalProperties"] != false {
				return nil, ErrDenied
			}
			seen[t.Name] = true
			switch s.Kind {
			case Browser:
				if !browserName.MatchString(t.Name) || t.Method != "" {
					return nil, ErrDenied
				}
			case MCP:
				if !strings.HasPrefix(t.Name, "mcp__") || !mcpName.MatchString(t.Method) {
					return nil, ErrDenied
				}
			case Plugin:
				if !strings.HasPrefix(t.Name, "plugin__") || t.Method != "" {
					return nil, ErrDenied
				}
			default:
				return nil, ErrDenied
			}
		}
	}
	return m.Runtimes, nil
}

func verifyBinding(ctx context.Context, path, hash string) bool {
	st, e := os.Lstat(path)
	if e != nil || !st.Mode().IsRegular() || st.Size() > 1<<30 {
		return false
	}
	f, e := os.Open(path)
	if e != nil {
		return false
	}
	defer f.Close()
	h := sha256.New()
	var buf [65536]byte
	for ctx.Err() == nil {
		n, e := f.Read(buf[:])
		h.Write(buf[:n])
		if e == io.EOF {
			return strings.EqualFold(hex.EncodeToString(h.Sum(nil)), hash)
		}
		if e != nil {
			return false
		}
	}
	return false
}

// NativeFactory snapshots the process and method bindings from LoadNative.
// Do not run an interpreter, read its script, or access a profile on startup.
func NativeFactory(root string, specs []NativeSpec) Factory {
	byKind := map[Kind][]NativeSpec{}
	for _, s := range specs {
		s.Tools = append([]NativeTool(nil), s.Tools...)
		byKind[s.Kind] = append(byKind[s.Kind], s)
	}
	return func(ctx context.Context, scope string, k Kind) (Worker, error) {
		selected := byKind[k]
		if len(selected) == 0 {
			return nil, ErrUnavailable
		}
		if len(selected) > 1 {
			if ctx == nil {
				return nil, ErrUnavailable
			}
			if e := ctx.Err(); e != nil {
				return nil, e
			}
			r := &routedWorkers{
				factories: map[string]int{},
				live:      map[int]Worker{},
				kind:      k,
				scope:     scope,
			}
			for i, s := range selected {
				r.new = append(r.new, NativeFactory(root, []NativeSpec{s}))
				for _, t := range s.Tools {
					if _, dup := r.factories[t.Name]; dup {
						return nil, ErrDenied
					}
					r.factories[t.Name] = i
				}
			}
			return r, nil
		}
		s := selected[0]
		if !verifyBinding(ctx, s.Program, s.SHA256) {
			return nil, ErrUnavailable
		}
		var args []string
		if s.Script != "" {
			if !verifyBinding(ctx, s.Script, s.ScriptSHA256) {
				return nil, ErrUnavailable
			}
			args = []string{s.Script}
		}
		// Per-worker disposable cwd and profile. The runtime is trusted code;
		// process containment is for lifetime control, not a filesystem sandbox.
		dir, e := os.MkdirTemp(root, ".external-")
		if e != nil {
			return nil, ErrUnavailable
		}
		cleanup := func() {
			for range 20 {
				if os.RemoveAll(dir) == nil {
					return
				}
				time.Sleep(25 * time.Millisecond)
			}
			_ = os.RemoveAll(dir)
		}
		p, e := NewProcess(ctx, ProcessSpec{Program: s.Program, Args: args, Dir: dir, Env: map[string]string{"TEMP": dir, "TMP": dir, "TMPDIR": dir, "HOME": dir, "USERPROFILE": dir}})
		if e != nil {
			cleanup()
			return nil, ErrUnavailable
		}
		if k == MCP {
			methods := map[string]string{}
			for _, t := range s.Tools {
				methods[t.Name] = t.Method
			}
			p = &mcpWorker{lineWorker: p.(*lineWorker), methods: methods}
		}
		return &observedWorker{Worker: &boundedWorker{p}, after: cleanup}, nil
	}
}

type routedWorkers struct {
	mu        sync.Mutex
	factories map[string]int
	new       []Factory
	live      map[int]Worker
	kind      Kind
	scope     string
	closed    bool
}

func (r *routedWorkers) Call(ctx context.Context, in Invocation) (json.RawMessage, error) {
	if ctx == nil {
		return nil, ErrDenied
	}
	if e := ctx.Err(); e != nil {
		return nil, e
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil, ErrStopped
	}
	idx, ok := r.factories[in.Name]
	if !ok || idx < 0 || idx >= len(r.new) {
		r.mu.Unlock()
		return nil, ErrDenied
	}
	w := r.live[idx]
	start := r.new[idx]
	r.mu.Unlock()

	if w == nil {
		started, e := start(ctx, r.scope, r.kind)
		if e != nil {
			return nil, e
		}
		if started == nil {
			return nil, ErrUnavailable
		}
		r.mu.Lock()
		if r.closed {
			r.mu.Unlock()
			_ = started.Close()
			return nil, ErrStopped
		}
		if prev := r.live[idx]; prev != nil {
			r.mu.Unlock()
			_ = started.Close()
			w = prev
		} else {
			r.live[idx] = started
			r.mu.Unlock()
			w = started
		}
	}

	res, e := w.Call(ctx, in)
	if e != nil {
		r.mu.Lock()
		if r.live[idx] == w {
			delete(r.live, idx)
		}
		r.mu.Unlock()
		_ = w.Close()
		return nil, e
	}
	return res, nil
}

func (r *routedWorkers) Close() error {
	r.mu.Lock()
	r.closed = true
	workers := make([]Worker, 0, len(r.live))
	for idx, w := range r.live {
		if w != nil {
			workers = append(workers, w)
		}
		delete(r.live, idx)
	}
	r.mu.Unlock()
	var errs []error
	for _, w := range workers {
		errs = append(errs, w.Close())
	}
	return errors.Join(errs...)
}

type observedWorker struct {
	Worker
	once  sync.Once
	after func()
}

func (w *observedWorker) Close() error { e := w.Worker.Close(); w.once.Do(w.after); return e }

type boundedWorker struct{ Worker }

func (w *boundedWorker) Call(ctx context.Context, in Invocation) (json.RawMessage, error) {
	op, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	return w.Worker.Call(op, in)
}
