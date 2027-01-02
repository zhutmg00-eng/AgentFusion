package gateway

import (
	"agentfusion/native/internal/kernel/catalog"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// M07b Item 1: catalog queries (Preview, Refresh, ApplySelection) must never
// trigger completion POSTs, and explicit catalog.Verify issues at most one POST
// without mutating the active gateway generation.
func TestQueryRefreshNeverInfersAndVerifyIsIsolated(t *testing.T) {
	var getModels, postChat atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/models" {
			getModels.Add(1)
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"data":[{"id":"catalog-m1"}]}`)
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/v1/chat/completions" {
			postChat.Add(1)
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"OK"}}]}`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	cfg := catalog.Config{Provider: "custom", Base: srv.URL + "/v1", Key: "fixture-key"}
	rt := NewRuntime(srv.Client(), nil)
	ctx := context.Background()

	rows, err := Preview(ctx, cfg, srv.Client())
	if err != nil || len(rows) != 1 || postChat.Load() != 0 {
		t.Fatalf("Preview err=%v rows=%d post=%d", err, len(rows), postChat.Load())
	}
	if err = rt.Refresh(ctx, cfg, "catalog-m1"); err != nil || postChat.Load() != 0 {
		t.Fatalf("Refresh err=%v post=%d", err, postChat.Load())
	}
	if err = rt.ApplySelection(ctx, cfg, Selection{RetainIDs: []string{"catalog-m1"}, DefaultID: "catalog-m1"}); err != nil || postChat.Load() != 0 {
		t.Fatalf("ApplySelection err=%v post=%d", err, postChat.Load())
	}
	if getModels.Load() != 3 || postChat.Load() != 0 {
		t.Fatalf("expected 3 GET /models and 0 POST completions, got get=%d post=%d", getModels.Load(), postChat.Load())
	}

	// Explicit Verify sends exactly 1 POST and does not mutate the active catalog.
	res := catalog.Verify(ctx, cfg, "manual-m2", catalog.VerifyOptions{}, srv.Client())
	if !res.OK || postChat.Load() != 1 {
		t.Fatalf("Verify res=%+v post=%d", res, postChat.Load())
	}
	check, err := rt.Gateway().GenerateOnce(ctx, Obj{"modelId": "manual-m2", "messages": []any{}})
	if err != nil || check.OK || postChat.Load() != 1 {
		t.Fatalf("Verify must not register model into active gateway: check=%+v err=%v post=%d", check, err, postChat.Load())
	}
}
