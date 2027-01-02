package persistence

import (
	"encoding/json"
	"errors"
	"strings"
	"time"

	view "agentfusion/native/internal/kernel/context"
)

// Only the main runner's selected ancestry belongs in model context. UI
// transcript, sibling branches and old tool calls never substitute for it.
func importedBranch(kernel *DB, sid string, fallback []map[string]any) ([]map[string]any, bool, error) {
	id := "kernel:" + sid + ":main"
	rs, e := kernel.query("SELECT 1 FROM kernel_sessions WHERE session_id=?", id)
	if e != nil {
		return nil, false, e
	}
	if len(rs) == 0 {
		return fallback, false, nil
	}
	cap, e := kernel.query("SELECT count(*),coalesce(sum(length(CAST(payload_json AS BLOB))),0) FROM kernel_entries WHERE session_id=?", id)
	if e != nil {
		return nil, false, e
	}
	if cap[0][0].value.(int64) > 200000 || cap[0][1].value.(int64) > 128<<20 {
		return nil, false, errors.New("kernel history exceeds offline projection bounds")
	}
	entries, e := kernel.Branch(id, nil, false)
	if e != nil {
		return nil, false, e
	}
	br := make([]view.Object, 0, len(entries))
	for _, ent := range entries {
		var p view.Object
		if ent.Kind == "message" || ent.Kind == "compaction" {
			if json.Unmarshal(ent.Payload, &p) != nil || p == nil {
				return nil, false, errors.New("invalid selected entry")
			}
			if ent.Kind == "message" {
				if _, ok := p["message"].(map[string]any); !ok {
					return nil, false, errors.New("unknown selected message format")
				}
			}
		}
		br = append(br, view.Object{"entryId": ent.ID, "kind": ent.Kind, "createdAt": ent.CreatedAt, "payload": p})
	}
	snapshot, e := view.ReplayBranch(br, func() time.Time { return time.Unix(0, 0) })
	if e != nil {
		return nil, false, e
	}
	out := []map[string]any{}
	for _, m := range snapshot.Messages {
		role, _ := m["role"].(string)
		if role != "user" && role != "assistant" {
			continue
		}
		var texts []string
		switch x := m["content"].(type) {
		case string:
			texts = append(texts, x)
		case []any:
			for _, b := range x {
				v, _ := b.(map[string]any)
				if v["type"] == "text" {
					if s, ok := v["text"].(string); ok {
						texts = append(texts, s)
					}
				}
			}
		}
		if len(texts) > 0 {
			out = append(out, map[string]any{"role": role, "content": []any{map[string]any{"type": "text", "text": strings.Join(texts, "\n")}}})
		}
	}
	return out, true, nil
}
