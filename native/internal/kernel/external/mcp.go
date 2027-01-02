package external

import (
	"context"
	"encoding/json"
	"fmt"
)

// MCP stdio uses one outstanding JSON-RPC request per worker. No server-
// initiated sampling, roots, elicitation or tools/list can widen the grant.
type mcpWorker struct {
	*lineWorker
	methods map[string]string
	seq     int
}

func (w *mcpWorker) send(method string, params any, id int) error {
	frame := map[string]any{"jsonrpc": "2.0", "method": method, "params": params}
	if id != 0 {
		frame["id"] = id
	}
	if json.NewEncoder(w.in).Encode(frame) != nil {
		return ErrUnavailable
	}
	return nil
}

func (w *mcpWorker) request(method string, params any) (json.RawMessage, error) {
	w.seq++
	if err := w.send(method, params, w.seq); err != nil {
		return nil, err
	}
	remaining := maxReply
	for n := 0; n < 64; n++ {
		b, e := readLimited(w.reader)
		remaining -= len(b)
		var reply struct {
			JSONRPC       string
			ID            json.RawMessage
			Method        string
			Result, Error json.RawMessage
		}
		if e != nil || remaining < 0 || json.Unmarshal(b, &reply) != nil || reply.JSONRPC != "2.0" {
			return nil, ErrProtocol
		}
		if reply.Method != "" && reply.ID == nil && reply.Result == nil && reply.Error == nil {
			continue
		}
		if reply.Method != "" || string(reply.ID) != fmt.Sprint(w.seq) || reply.Error != nil || len(reply.Result) == 0 || reply.Result[0] != '{' {
			return nil, ErrProtocol
		}
		return reply.Result, nil
	}
	return nil, ErrProtocol
}

func (w *mcpWorker) Call(ctx context.Context, in Invocation) (json.RawMessage, error) {
	name, ok := w.methods[in.Name]
	if !ok {
		return nil, ErrDenied
	}
	return w.exchange(ctx, func() (json.RawMessage, error) {
		if w.seq == 0 {
			result, e := w.request("initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": struct{}{}, "clientInfo": map[string]string{"name": "AgentFusion", "version": "1"}})
			var init struct {
				ProtocolVersion string
				Capabilities    struct{ Tools map[string]any }
			}
			if e != nil || json.Unmarshal(result, &init) != nil || init.Capabilities.Tools == nil {
				return nil, ErrProtocol
			}
			switch init.ProtocolVersion {
			case "2024-11-05", "2025-03-26", "2025-06-18":
			default:
				return nil, ErrProtocol
			}
			if e = w.send("notifications/initialized", struct{}{}, 0); e != nil {
				return nil, e
			}
		}
		result, e := w.request("tools/call", map[string]any{"name": name, "arguments": in.Args})
		if e != nil {
			return nil, e
		}
		var out struct {
			IsError bool
			Content []json.RawMessage
		}
		if json.Unmarshal(result, &out) != nil || out.IsError || out.Content == nil {
			return nil, ErrProtocol
		}
		return result, nil
	})
}
