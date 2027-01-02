package sessionflow

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// On a desktop host a long session is compacted with the session's own model
// instead of failing the turn with "context summary required".
func TestDesktopSessionCompactsWithOwnModel(t *testing.T) {
	var summaries, normal atomic.Int32
	g := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/models" {
			fmt.Fprint(w, `{"data":[{"id":"pilot-chat"}]}`)
			return
		}
		var q M
		_ = json.NewDecoder(r.Body).Decode(&q)
		prompt := ""
		for _, m := range q["messages"].([]any) {
			if o(m)["role"] == "system" || o(m)["role"] == "developer" {
				prompt += contentText(o(m)["content"])
			}
		}
		ans := "done"
		if strings.Contains(prompt, "上下文压缩器") || strings.Contains(prompt, "合并历史摘要") {
			summaries.Add(1)
			ans = "## 已完成的工作\n- 读完资料\n## 未完成事项与下一步\n- 写复习提纲"
		} else {
			normal.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(M{"choices": []any{M{"message": M{"role": "assistant", "content": ans}, "finish_reason": "stop"}}})
	}))
	defer g.Close()
	ctx := context.Background()
	v, e := Open(ctx, t.TempDir(), g.URL, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer v.Close()
	v.desktop = &desktopState{client: &http.Client{}, profile: desktopProfile{Model: "pilot-chat", Models: []M{{"id": "pilot-chat", "contextWindow": 6000, "maxOutputTokens": 320, "reserveTokens": 48}}}}
	sid, p := "s", "/api/sessions/s"
	wire(t, v, "POST", "/api/sessions", M{"session_id": sid, "allow_empty": true}, 201)
	for i := 0; i < 14; i++ {
		wire(t, v, "POST", p+"/messages", M{"content": fmt.Sprintf("RAW-%d-", i) + strings.Repeat("测试资料", 105)}, 202)
		if st := idle(t, v, sid); st["state"] != "idle" {
			t.Fatalf("turn %d failed: %v", i, st["error"])
		}
	}
	v.mu.Lock()
	r := clone(v.records[sid])
	v.mu.Unlock()
	if summaries.Load() == 0 || len(r.Compactions) == 0 {
		t.Fatalf("expected a committed compaction: summaries=%d compactions=%d", summaries.Load(), len(r.Compactions))
	}
	if r.Compactions[len(r.Compactions)-1].Archive == nil {
		t.Fatal("compaction should keep an archive the model can re-read")
	}
}
