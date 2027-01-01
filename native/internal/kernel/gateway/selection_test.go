package gateway

import (
	"agentfusion/native/internal/kernel/catalog"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestDiscoveryIsNotRetention(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			ls := make([]string, 112)
			for i := range ls {
				ls[i] = fmt.Sprintf("\"fixture-%d\"", i)
			}
			fmt.Fprintf(w, "{\"data\":[%s]}", strings.Join(ls, ","))
			return
		}
		requests.Add(1)
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()
	cfg := catalog.Config{Provider: "custom", Base: srv.URL + "/v1"}
	rt := NewRuntime(srv.Client(), nil)
	ctx := context.Background()
	xs, e := Preview(ctx, cfg, srv.Client())
	if e != nil || len(xs) != 112 {
		t.Fatal(len(xs), e)
	}
	once := func(id string) bool {
		v, e := rt.Gateway().GenerateOnce(ctx, Obj{"modelId": id, "messages": []any{}})
		if e != nil {
			t.Fatal(e)
		}
		return v.OK
	}
	if once("fixture-7") || requests.Load() != 0 {
		t.Fatal("preview mutated routing")
	}
	if e = rt.ApplySelection(ctx, cfg, Selection{RetainIDs: []string{"fixture-7", "fixture-71"}, DefaultID: "fixture-7"}); e != nil {
		t.Fatal(e)
	}
	if !once("") || !once("fixture-71") || once("fixture-11") || requests.Load() != 2 {
		t.Fatal("retention mismatch")
	}
	if e = rt.ApplySelection(ctx, cfg, Selection{RetainIDs: []string{}, ManualID: "manual-explicit", DefaultID: "manual-explicit"}); e != nil {
		t.Fatal(e)
	}
	if once("fixture-7") || !once("manual-explicit") || requests.Load() != 3 {
		t.Fatal("manual retained old list")
	}
	if e = rt.ApplySelection(ctx, cfg, Selection{RetainIDs: []string{}}); e != nil {
		t.Fatal(e)
	}
	if once("manual-explicit") {
		t.Fatal("empty retention must clear")
	}
}
