package host

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"

	"agentfusion/native/internal/kernel/gateway"
	"agentfusion/native/internal/protocol"
)

// A bridge belongs to one launched child, never to a data root or a restart.
// The stdout pump only assembles frames. Network IO runs outside its lock.
const (
	maxModelRequests = 16
	maxModelRequest  = 64 << 20
	maxModelEvent    = 32 << 20
	modelEventChunk  = 45 << 10 // base64 plus framing fits a 64 KiB stdin line
)

type modelBridge struct {
	mu     sync.Mutex
	lastID int64
	active map[int64]*modelCall
	closed bool
	write  func(any) error
	client *http.Client
}

type modelCall struct {
	id      int64
	ctx     context.Context
	cancel  context.CancelFunc
	next    chan struct{}
	part    int
	raw     []byte
	running bool
}

type modelFrame struct {
	Type string `json:"type"`
	ID   int64  `json:"id"`
	Part int    `json:"part"`
	More bool   `json:"more"`
	Data []byte `json:"data"`
}

func (modelFrame) String() string     { return "model frame (redacted)" }
func (f modelFrame) GoString() string { return f.String() }

func newModelBridge(write func(any) error) *modelBridge {
	// Match the desktop child's direct connection. Its environment deliberately
	// excludes proxy variables, and a new child must start with a fresh pool.
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	return &modelBridge{
		active: make(map[int64]*modelCall), write: write,
		client: &http.Client{Transport: transport},
	}
}

func (b *modelBridge) close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = true
	for _, c := range b.active {
		c.cancel()
	}
	clear(b.active)
	b.client.CloseIdleConnections()
}

func (b *modelBridge) handle(frame protocol.Frame) {
	var f modelFrame
	if json.Unmarshal(frame.Raw, &f) != nil || f.ID <= 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	c := b.active[f.ID]
	switch frame.Type {
	case protocol.TypeModelCancel:
		if c != nil {
			c.cancel()
			delete(b.active, f.ID)
		}
		return
	case protocol.TypeModelPull:
		if c != nil && c.running {
			select {
			case c.next <- struct{}{}:
			default:
			}
		}
		return
	case protocol.TypeModelRequest:
	default:
		return
	}
	if c == nil {
		// First parts are written in ID order. A delayed or repeated fragment
		// must never start a second POST, even after the first call finished.
		if f.ID <= b.lastID {
			return
		}
		b.lastID = f.ID
		if len(b.active) >= maxModelRequests || f.Part != 0 {
			go b.reject(f.ID)
			return
		}
		ctx, cancel := context.WithCancel(context.Background())
		c = &modelCall{id: f.ID, ctx: ctx, cancel: cancel, next: make(chan struct{}, 1)}
		b.active[f.ID] = c
	}
	if c.running {
		return
	}
	if c.part != f.Part || len(f.Data) == 0 || len(c.raw)+len(f.Data) > maxModelRequest {
		c.cancel()
		delete(b.active, f.ID)
		go b.reject(f.ID)
		return
	}
	c.raw = append(c.raw, f.Data...)
	c.part++
	if !f.More {
		c.running = true
		go b.run(c)
	}
}

func (b *modelBridge) reject(id int64) {
	_ = b.event(id, gateway.Obj{"type": "error", "message": "桌面模型请求无效或超过限制", "retryable": false})
}

func (b *modelBridge) event(id int64, event gateway.Obj) error {
	raw, err := json.Marshal(event)
	if err != nil || len(raw) > maxModelEvent {
		return errors.New("invalid model event")
	}
	for part := 0; len(raw) > 0; part++ {
		n := min(len(raw), modelEventChunk)
		f := modelFrame{Type: protocol.TypeModelEvent, ID: id, Part: part, More: n < len(raw), Data: raw[:n]}
		if err := b.write(f); err != nil {
			return err
		}
		raw = raw[n:]
	}
	return nil
}

func (b *modelBridge) run(c *modelCall) {
	defer func() {
		c.cancel()
		b.mu.Lock()
		delete(b.active, c.id)
		b.mu.Unlock()
	}()
	var input struct {
		Model   gateway.Obj `json:"model"`
		APIKey  string      `json:"apiKey"`
		Request gateway.Obj `json:"request"`
	}
	err := json.Unmarshal(c.raw, &input)
	c.raw = nil
	if c.ctx.Err() != nil {
		return
	}
	id, _ := input.Model["id"].(string)
	api, _ := input.Model["api"].(string)
	if err != nil || id == "" || input.Request["modelId"] != id ||
		(api != "openai-completions" && api != "openai-responses" && api != "anthropic-messages") {
		b.reject(c.id)
		return
	}
	// Each request carries its own frozen model and credential. Never reuse a
	// mutable binding when the settings page replaces a provider mid-stream.
	g, err := gateway.New([]gateway.Obj{input.Model}, id, input.APIKey, b.client)
	if err != nil {
		b.reject(c.id)
		return
	}
	err = g.Stream(c.ctx, input.Request, func(ev gateway.Obj) error {
		if err := c.ctx.Err(); err != nil {
			return err
		}
		terminal := ev["type"] == "finish" || ev["type"] == "error"
		if ev["type"] == "error" {
			// The provider might have accepted the request before the failure.
			// Prevent the harness from replaying it on an ambiguous outcome.
			ev["retryable"] = false
		}
		if err := b.event(c.id, ev); err != nil {
			return err
		}
		if terminal {
			return nil
		}
		// The consumer grants one credit after consuming the complete event.
		select {
		case <-c.ctx.Done():
			return c.ctx.Err()
		case <-c.next:
			return nil
		}
	})
	if err != nil && c.ctx.Err() == nil {
		b.reject(c.id)
	}
}
