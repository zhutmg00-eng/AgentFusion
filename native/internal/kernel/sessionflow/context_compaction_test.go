package sessionflow

import (
	cv "agentfusion/native/internal/kernel/context"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestBoundedContextTrialThroughRealSession(t *testing.T) {
	for _, mode := range []string{"success", "stale", "gateway_error", "exhausted", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			var norm, pages atomic.Int32
			first := make(chan struct{})
			release := make(chan struct{})
			var once sync.Once
			var mu sync.Mutex
			var observed []string
			g := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/models" {
					w.Header().Set("X-AgentFusion-Pilot-Fixture", "1")
					fmt.Fprint(w, `{"data":[{"id":"pilot-chat"}]}`)
					return
				}
				var q M
				if e := json.NewDecoder(r.Body).Decode(&q); e != nil {
					t.Error(e)
				}
				ms := q["messages"].([]any)
				prompt := ""
				for _, m := range ms {
					if o(m)["role"] == "system" || o(m)["role"] == "developer" {
						prompt += " " + contentText(o(m)["content"])
					}
				}
				ans := "done"
				if strings.Contains(prompt, "上下文压缩器") || strings.Contains(prompt, "合并历史摘要") {
					pages.Add(1)
					once.Do(func() { close(first) })
					if mode == "stale" || mode == "cancel" {
						select {
						case <-release:
						case <-r.Context().Done():
							return
						}
					}
					if mode == "gateway_error" {
						http.Error(w, "synthetic failure", 400)
						return
					}
					if x, ok := q["tools"].([]any); ok && len(x) > 0 {
						t.Fatal("tools leak to summary")
					}
					ans = "## 已完成的工作\n- 核过样本\n## 未完成事项与下一步\n- 核对合计"
				} else {
					norm.Add(1)
					raw, _ := json.Marshal(ms)
					mu.Lock()
					observed = append(observed, string(raw))
					mu.Unlock()
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(M{"choices": []any{M{"message": M{"role": "assistant", "content": ans}, "finish_reason": "stop"}}})
			}))
			defer g.Close()
			ctx := context.Background()
			v, e := Open(ctx, root, g.URL, nil)
			if e != nil {
				t.Fatal(e)
			}
			defer v.Close()
			sid := "s"
			p := "/api/sessions/s"
			wire(t, v, "POST", "/api/sessions", M{"session_id": sid, "allow_empty": true}, 201)
			for i := 0; i < 7; i++ {
				wire(t, v, "POST", p+"/messages", M{"content": fmt.Sprintf("RAW-%d-", i) + strings.Repeat("测试资料", 105)}, 202)
				st := idle(t, v, sid)
				if st["state"] != "idle" {
					t.Fatal("seeding failed", st["error"])
				}
			}
			if pages.Load() != 0 || norm.Load() != 7 {
				t.Fatal("implicit summary request")
			}
			before := norm.Load()
			opts := ContextTrial{Window: 2800, Output: 320, Reserve: 48, TranscriptChars: 600, Archive: true, MaxSummaryRequests: 16}
			if mode == "exhausted" {
				opts.MaxSummaryRequests = 1
			}
			if e := v.SetContextTrial(ctx, sid, &opts); e != nil {
				t.Fatal(e)
			}
			wire(t, v, "POST", p+"/messages", M{"content": "continue fixture"}, 202)
			if mode == "stale" || mode == "cancel" {
				select {
				case <-first:
				case <-time.After(6 * time.Second):
					close(release)
					t.Fatal("summary request not sent")
				}
				if mode == "stale" {
					v.mu.Lock()
					r := clone(v.records[sid])
					r.History = append(r.History, M{"role": "user", "content": "synthetic competing writer"})
					e = v.save(r)
					v.mu.Unlock()
					if e != nil {
						t.Fatal(e)
					}
				} else {
					wire(t, v, "POST", p+"/abort", nil, 200)
				}
				close(release)
			}
			st := idle(t, v, sid)
			v.mu.Lock()
			r := clone(v.records[sid])
			v.mu.Unlock()
			if r.SummaryRequests != int(pages.Load()) || pages.Load() == 0 {
				t.Fatalf("budget mismatch %d %d (%v %v)", r.SummaryRequests, pages.Load(), st["state"], st["error"])
			}
			if mode == "success" {
				if len(r.Compactions) != 1 || st["state"] != "idle" || norm.Load() != before+1 || pages.Load() < 2 {
					t.Fatalf("no committed bounded compaction: %d pages %d normal %d state %v err %v", len(r.Compactions), pages.Load(), norm.Load(), st["state"], st["error"])
				}
				a := r.Compactions[0].Archive
				if a == nil {
					t.Fatal("committed compaction has no archive")
				}
				m := M{"name": "read", "id": "archive", "args": M{"path": a.Path, "offset": 1, "limit": 1000}}
				res, ok := v.contextArchiveRead(ctx, sid, m)
				if !ok || res["isError"] == true || !strings.Contains(contentText(res["content"]), "RAW-0-") {
					t.Fatal("did not restore folded source")
				}
				res, ok = v.contextArchiveRead(ctx, "other", m)
				if !ok || res["isError"] != true {
					t.Fatal("foreign archive disclosed")
				}
				m["args"] = M{"path": cv.ActiveWorkPath}
				res, _ = v.contextArchiveRead(ctx, sid, m)
				if !strings.Contains(contentText(res["content"]), "核对合计") {
					t.Fatal("missing active work index")
				}
				mu.Lock()
				last := observed[len(observed)-1]
				mu.Unlock()
				if !strings.Contains(last, "system-reminder") || !strings.Contains(last, a.Path) {
					t.Fatal("missing one-shot resume/committed pointer")
				}
				raw, _ := json.Marshal(r.History)
				if !strings.Contains(string(raw), "RAW-0-") || strings.Contains(string(raw), "system-reminder") {
					t.Fatal("history overwritten by transient projection")
				}
				if e = v.Close(); e != nil {
					t.Fatal(e)
				}
				next, e := Open(ctx, root, g.URL, nil)
				if e != nil {
					t.Fatal(e)
				}
				defer next.Close()
				next.mu.Lock()
				restored, e := contextSnapshot(next.records[sid])
				next.mu.Unlock()
				if e != nil || len(restored.Messages) == 0 || restored.Messages[0]["synthetic"] != true || !strings.Contains(contentText(restored.Messages[0]["content"]), a.Path) {
					t.Fatal("restart compaction mismatch", e)
				}
			} else {
				if len(r.Compactions) != 0 || norm.Load() != before {
					t.Fatalf("failed summary rewrote or sent budget-violating input: %s %d %d", mode, len(r.Compactions), norm.Load())
				}
				h, _ := json.Marshal(r.History)
				if !strings.Contains(string(h), "RAW-0-") {
					t.Fatal("old history lost")
				}
				if mode == "exhausted" && pages.Load() != 1 {
					t.Fatal("exceeded hard allowance")
				}
				if mode == "cancel" && st["state"] != "idle" {
					t.Error("cancel not terminal idle")
				}
				if mode == "stale" && !strings.Contains(string(h), "synthetic competing writer") {
					t.Fatal("overwrote later input")
				}
			}
		})
	}
}
func TestNoGrantForUnmarkedSummaryBackend(t *testing.T) {
	g := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"data":[{"id":"pilot-chat"}]}`) }))
	defer g.Close()
	v, e := Open(context.Background(), t.TempDir(), g.URL, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer v.Close()
	wire(t, v, "POST", "/api/sessions", M{"session_id": "n", "allow_empty": true}, 201)
	if v.SetContextTrial(context.Background(), "n", &ContextTrial{Window: 2000, Output: 200, MaxSummaryRequests: 1}) == nil {
		t.Fatal("ordinary local gateway gained additional paid side effects")
	}
}

var _ = os.ErrClosed
