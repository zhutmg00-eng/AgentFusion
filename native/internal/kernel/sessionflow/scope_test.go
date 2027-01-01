package sessionflow

import (
	"agentfusion/native/internal/kernel/extensions"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestExtensionScopeAtModelBoundary(t *testing.T) {
	seen := make(chan []byte, 3)
	g := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req M
		if e := json.NewDecoder(r.Body).Decode(&req); e != nil {
			t.Error(e)
		}
		raw, _ := json.Marshal(req["messages"])
		seen <- raw
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(M{"choices": []any{M{"finish_reason": "stop", "message": M{"role": "assistant", "content": "ok"}}}})
	}))
	defer g.Close()
	root := t.TempDir()
	v, e := Open(context.Background(), root, g.URL, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer v.Close()
	for _, id := range []string{"a", "b"} {
		wire(t, v, "POST", "/api/sessions", M{"session_id": id, "allow_empty": true}, 201)
	}
	const marker = "synthetic scoped note"
	ss, e := extensions.Load(extensions.Scope{ProjectID: "pilot-project", SessionID: "a", Role: "main", Root: v.workspace, Memory: []extensions.MemoryRow{{Scope: "room", RoomID: "a", Content: marker}, {Scope: "room", RoomID: "b", Content: "other isolated note"}}})
	if e != nil {
		t.Fatal(e)
	}
	if e = v.SetSessionExtensions("b", ss); e == nil {
		t.Fatal("adopted other session snapshot")
	}
	if e = v.SetSessionExtensions("a", ss); e != nil {
		t.Fatal(e)
	}
	for _, id := range []string{"a", "b"} {
		wire(t, v, "POST", "/api/sessions/"+id+"/messages", M{"content": "question"}, 202)
		state := idle(t, v, id)
		if state["state"] != "idle" {
			t.Fatal("request failed", state["error"])
		}
		var ms []M
		if e = json.Unmarshal(<-seen, &ms); e != nil {
			t.Fatal(e)
		}
		count := 0
		for _, m := range ms {
			body := contentText(m["content"])
			if strings.Contains(body, "other isolated note") {
				t.Fatal("cross session content")
			}
			if strings.Contains(body, marker) {
				count++
				if m["role"] != "user" {
					t.Fatal("memory promoted to trusted instructions")
				}
			}
		}
		if (count == 1) != (id == "a") {
			t.Fatal("unexpected scope", id, count)
		}
		raw, _ := json.Marshal(state["messages"])
		if strings.Contains(string(raw), marker) {
			t.Fatal("ephemeral memory persisted")
		}
	}
}
