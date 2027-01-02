package gateway

import (
	"agentfusion/native/internal/kernel/catalog"
	"context"
	"errors"
	"net/http"
	"sync"
)

// Runtime owns a strongly bound catalog generation. A changed credential or
// endpoint retires the old generation before probing; a slow older probe
// cannot overwrite the result of a new one.
type Runtime struct {
	mu       sync.Mutex
	gw       *Gateway
	config   catalog.Config
	revision uint64
	client   *http.Client
}

func NewRuntime(client *http.Client, sink UsageSink) *Runtime {
	g, _ := NewWithUsage(nil, "", "", client, sink)
	return &Runtime{gw: g, client: client}
}
func (r *Runtime) Gateway() *Gateway { return r.gw }
func (r *Runtime) Refresh(ctx context.Context, cfg catalog.Config, selected string) error {
	c, e := catalog.Normalize(cfg)
	if e != nil {
		return e
	}
	r.mu.Lock()
	r.revision++
	gen := r.revision
	if c != r.config {
		r.config = c
		_ = r.gw.Replace(nil, "", "")
	}
	r.mu.Unlock()
	rows, e := catalog.Discover(ctx, c, r.client)
	if e != nil {
		return e
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.revision != gen {
		return errors.New("catalog refresh superseded")
	}
	effective := ""
	if selected != "" {
		for _, m := range rows {
			if id, _ := m["id"].(string); id == selected {
				effective = selected
				break
			}
		}
	}
	return r.gw.Replace(rows, effective, c.Key)
}
