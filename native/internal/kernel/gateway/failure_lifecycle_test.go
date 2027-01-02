package gateway

import (
	"agentfusion/native/internal/kernel/catalog"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// M07b Item 4: failure, cancellation (G1), offline startup, manual model restart,
// default model disappearance, and preview isolation on Go Runtime/Gateway.

func TestFailureSameConfigKeepsCache(t *testing.T) {
	var fail atomic.Bool
	var lastModel atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			if fail.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"data":[{"id":"m1"},{"id":"m2"}]}`)
		case "/v1/chat/completions":
			var body Obj
			_ = json.NewDecoder(r.Body).Decode(&body)
			lastModel.Store(body["model"])
			fmt.Fprint(w, "data: [DONE]\n\n")
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()

	cfg := catalog.Config{Provider: "custom", Base: srv.URL + "/v1", Key: "fixture-key"}
	rt := NewRuntime(srv.Client(), nil)
	ctx := context.Background()

	if err := rt.Refresh(ctx, cfg, "m2"); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(rt.Gateway().ModelIDs(), []string{"m1", "m2"}) || rt.Gateway().Selected() != "m2" {
		t.Fatalf("unexpected initial state: ids=%v sel=%q", rt.Gateway().ModelIDs(), rt.Gateway().Selected())
	}

	// Same-config Refresh failure retains cached models and selected default.
	fail.Store(true)
	if err := rt.Refresh(ctx, cfg, "m2"); err == nil {
		t.Fatal("expected HTTP 503 error")
	}
	if !reflect.DeepEqual(rt.Gateway().ModelIDs(), []string{"m1", "m2"}) || rt.Gateway().Selected() != "m2" {
		t.Fatalf("same-config Refresh failure mutated cache: ids=%v sel=%q", rt.Gateway().ModelIDs(), rt.Gateway().Selected())
	}

	// Same-config ApplySelection (without ManualID) failure also retains cache.
	if err := rt.ApplySelection(ctx, cfg, Selection{RetainIDs: []string{"m1"}, DefaultID: "m1"}); err == nil {
		t.Fatal("expected HTTP 503 error from ApplySelection")
	}
	if !reflect.DeepEqual(rt.Gateway().ModelIDs(), []string{"m1", "m2"}) || rt.Gateway().Selected() != "m2" {
		t.Fatalf("same-config ApplySelection failure mutated cache: ids=%v sel=%q", rt.Gateway().ModelIDs(), rt.Gateway().Selected())
	}

	res, err := rt.Gateway().GenerateOnce(ctx, Obj{"messages": []any{}})
	if err != nil || !res.OK || lastModel.Load() != "m2" {
		t.Fatalf("cached default model broken after failure: res=%+v err=%v model=%v", res, err, lastModel.Load())
	}
}

func TestFailureSwitchSourceClearsCache(t *testing.T) {
	var aComps atomic.Int32
	srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			if r.Header.Get("Authorization") == "Bearer key-bad" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			fmt.Fprint(w, `{"data":[{"id":"a1"},{"id":"a2"}]}`)
			return
		}
		aComps.Add(1)
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srvA.Close()

	srvB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srvB.Close()

	ctx := context.Background()
	rt := NewRuntime(nil, nil)
	cfgA := catalog.Config{Provider: "custom", Base: srvA.URL + "/v1", Key: "key-a"}
	cfgB := catalog.Config{Provider: "custom", Base: srvB.URL + "/v1", Key: "key-b"}

	if err := rt.Refresh(ctx, cfgA, "a2"); err != nil {
		t.Fatal(err)
	}
	if err := rt.Refresh(ctx, cfgB, "a2"); err == nil {
		t.Fatal("expected B 503 failure")
	}
	if len(rt.Gateway().ModelIDs()) != 0 || rt.Gateway().Selected() != "" {
		t.Fatalf("switching to failing B retained stale A cache: ids=%v sel=%q", rt.Gateway().ModelIDs(), rt.Gateway().Selected())
	}
	// Retrying failing B keeps cache empty.
	if err := rt.Refresh(ctx, cfgB, ""); err == nil || len(rt.Gateway().ModelIDs()) != 0 {
		t.Fatalf("retrying failing B should stay empty: err=%v ids=%v", err, rt.Gateway().ModelIDs())
	}
	res, err := rt.Gateway().GenerateOnce(ctx, Obj{"modelId": "a2", "messages": []any{}})
	if err != nil || res.OK || aComps.Load() != 0 {
		t.Fatalf("retired A still callable: res=%+v err=%v comps=%d", res, err, aComps.Load())
	}

	// Reload A, then rotate to invalid key (401) -> clears cache immediately.
	if err := rt.Refresh(ctx, cfgA, "a1"); err != nil {
		t.Fatal(err)
	}
	if err := rt.Refresh(ctx, catalog.Config{Provider: "custom", Base: srvA.URL + "/v1", Key: "key-bad"}, "a1"); err == nil {
		t.Fatal("expected 401 on rotated key")
	}
	if len(rt.Gateway().ModelIDs()) != 0 || rt.Gateway().Selected() != "" {
		t.Fatalf("key change failure kept stale cache: ids=%v sel=%q", rt.Gateway().ModelIDs(), rt.Gateway().Selected())
	}
}

func TestOfflineStartupStartsEmpty(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	deadURL := srv.URL + "/v1"
	srv.Close()

	rt := NewRuntime(nil, nil)
	err := rt.Refresh(context.Background(), catalog.Config{Provider: "custom", Base: deadURL, Key: "key-offline"}, "")
	if err == nil {
		t.Fatal("expected offline error")
	}
	if len(rt.Gateway().ModelIDs()) != 0 || rt.Gateway().Selected() != "" {
		t.Fatalf("offline startup fabricated models: ids=%v sel=%q", rt.Gateway().ModelIDs(), rt.Gateway().Selected())
	}
	res, gerr := rt.Gateway().GenerateOnce(context.Background(), Obj{"messages": []any{}})
	if gerr != nil || res.OK {
		t.Fatalf("offline gateway must have no model: res=%+v err=%v", res, gerr)
	}
}

func TestManualModelRestartAndNoResurrection(t *testing.T) {
	var seenModel atomic.Value
	srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var body Obj
		_ = json.NewDecoder(r.Body).Decode(&body)
		seenModel.Store(body["model"])
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srvA.Close()

	srvB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			fmt.Fprint(w, `{"data":[{"id":"b1"}]}`)
			return
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srvB.Close()

	ctx := context.Background()
	cfgA := catalog.Config{Provider: "custom", Base: srvA.URL + "/v1", Key: "key-a"}
	cfgB := catalog.Config{Provider: "custom", Base: srvB.URL + "/v1", Key: "key-b"}

	// Simulate fresh runtime startup restoring explicit manual model when /models returns 404.
	restarted := NewRuntime(nil, nil)
	if err := restarted.ApplySelection(ctx, cfgA, Selection{
		RetainIDs: []string{},
		ManualID:  "manual-x",
		DefaultID: "manual-x",
	}); err != nil {
		t.Fatalf("manual model restore failed: %v", err)
	}
	if !reflect.DeepEqual(restarted.Gateway().ModelIDs(), []string{"manual-x"}) || restarted.Gateway().Selected() != "manual-x" {
		t.Fatalf("unexpected manual state: ids=%v sel=%q", restarted.Gateway().ModelIDs(), restarted.Gateway().Selected())
	}
	res, err := restarted.Gateway().GenerateOnce(ctx, Obj{"messages": []any{}})
	if err != nil || !res.OK || seenModel.Load() != "manual-x" {
		t.Fatalf("manual model completion failed: res=%+v err=%v model=%v", res, err, seenModel.Load())
	}

	// Switching to provider B never resurrects A's manual model.
	if err := restarted.Refresh(ctx, cfgB, ""); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(restarted.Gateway().ModelIDs(), []string{"b1"}) || restarted.Gateway().Selected() != "b1" {
		t.Fatalf("switch to B resurrected manual model: ids=%v sel=%q", restarted.Gateway().ModelIDs(), restarted.Gateway().Selected())
	}
}

func TestDefaultModelDisappearsFallsBackToFirst(t *testing.T) {
	var mu sync.Mutex
	catalogIDs := []string{"m1", "m2"}
	var lastModel atomic.Value

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			mu.Lock()
			ids := append([]string(nil), catalogIDs...)
			mu.Unlock()
			rows := make([]Obj, len(ids))
			for i, id := range ids {
				rows[i] = Obj{"id": id}
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(Obj{"data": rows})
		case "/v1/chat/completions":
			var body Obj
			_ = json.NewDecoder(r.Body).Decode(&body)
			lastModel.Store(body["model"])
			fmt.Fprint(w, "data: [DONE]\n\n")
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()

	cfg := catalog.Config{Provider: "custom", Base: srv.URL + "/v1", Key: "key-a"}
	rt := NewRuntime(srv.Client(), nil)
	ctx := context.Background()

	if err := rt.Refresh(ctx, cfg, "m2"); err != nil {
		t.Fatal(err)
	}
	if rt.Gateway().Selected() != "m2" {
		t.Fatalf("expected m2 selected, got %q", rt.Gateway().Selected())
	}

	// Upstream removes m2 -> Refresh updates catalog to [m1, m3] and falls back to m1.
	mu.Lock()
	catalogIDs = []string{"m1", "m3"}
	mu.Unlock()
	if err := rt.Refresh(ctx, cfg, "m2"); err != nil {
		t.Fatalf("Refresh should fall back when previous default disappears, got error: %v", err)
	}
	if !reflect.DeepEqual(rt.Gateway().ModelIDs(), []string{"m1", "m3"}) || rt.Gateway().Selected() != "m1" {
		t.Fatalf("unexpected fallback state: ids=%v sel=%q", rt.Gateway().ModelIDs(), rt.Gateway().Selected())
	}
	res, err := rt.Gateway().GenerateOnce(ctx, Obj{"messages": []any{}})
	if err != nil || !res.OK || lastModel.Load() != "m1" {
		t.Fatalf("default fallback completion failed: res=%+v err=%v model=%v", res, err, lastModel.Load())
	}

	// Explicit ApplySelection with an absent DefaultID must still fail.
	if err := rt.ApplySelection(ctx, cfg, Selection{RetainIDs: []string{"m1", "m3"}, DefaultID: "m2"}); err == nil || !strings.Contains(err.Error(), "default model is absent") {
		t.Fatalf("expected default model is absent on explicit ApplySelection, got %v", err)
	}
}

func TestCancelRefreshSelectionAndPreview(t *testing.T) {
	var hang atomic.Bool
	entered := make(chan struct{}, 8)

	srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			if hang.Load() {
				entered <- struct{}{}
				<-r.Context().Done()
				return
			}
			fmt.Fprint(w, `{"data":[{"id":"m1"},{"id":"m2"}]}`)
			return
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srvA.Close()

	srvB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			entered <- struct{}{}
			<-r.Context().Done()
			return
		}
		w.WriteHeader(404)
	}))
	defer srvB.Close()

	cfgA := catalog.Config{Provider: "custom", Base: srvA.URL + "/v1", Key: "key-a"}
	cfgB := catalog.Config{Provider: "custom", Base: srvB.URL + "/v1", Key: "key-b"}
	rt := NewRuntime(nil, nil)
	if err := rt.Refresh(context.Background(), cfgA, "m2"); err != nil {
		t.Fatal(err)
	}

	// 1. Same-config cancel keeps cached models & selected default intact.
	hang.Store(true)
	c1, cancel1 := context.WithCancel(context.Background())
	err1 := make(chan error, 1)
	go func() { err1 <- rt.Refresh(c1, cfgA, "m2") }()
	select {
	case <-entered:
		cancel1()
	case <-time.After(2 * time.Second):
		cancel1()
		t.Fatal("same-config refresh did not start")
	}
	if err := <-err1; !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if !reflect.DeepEqual(rt.Gateway().ModelIDs(), []string{"m1", "m2"}) || rt.Gateway().Selected() != "m2" {
		t.Fatalf("same-config cancel corrupted cache: ids=%v sel=%q", rt.Gateway().ModelIDs(), rt.Gateway().Selected())
	}

	// 2. Preview cancel returns promptly and never mutates active runtime.
	cPrev, cancelPrev := context.WithCancel(context.Background())
	errPrev := make(chan error, 1)
	go func() {
		_, e := Preview(cPrev, cfgB, nil)
		errPrev <- e
	}()
	select {
	case <-entered:
		cancelPrev()
	case <-time.After(2 * time.Second):
		cancelPrev()
		t.Fatal("preview did not start")
	}
	if err := <-errPrev; !errors.Is(err, context.Canceled) {
		t.Fatalf("expected preview context.Canceled, got %v", err)
	}
	if !reflect.DeepEqual(rt.Gateway().ModelIDs(), []string{"m1", "m2"}) || rt.Gateway().Selected() != "m2" {
		t.Fatalf("preview cancel corrupted runtime: ids=%v sel=%q", rt.Gateway().ModelIDs(), rt.Gateway().Selected())
	}

	// 3. ApplySelection with ManualID canceled mid-flight must NOT register ManualID.
	cSel, cancelSel := context.WithCancel(context.Background())
	errSel := make(chan error, 1)
	go func() {
		errSel <- rt.ApplySelection(cSel, cfgA, Selection{RetainIDs: []string{}, ManualID: "manual-canceled", DefaultID: "manual-canceled"})
	}()
	select {
	case <-entered:
		cancelSel()
	case <-time.After(2 * time.Second):
		cancelSel()
		t.Fatal("ApplySelection did not start")
	}
	if err := <-errSel; !errors.Is(err, context.Canceled) {
		t.Fatalf("expected ApplySelection context.Canceled, got %v", err)
	}
	if !reflect.DeepEqual(rt.Gateway().ModelIDs(), []string{"m1", "m2"}) || rt.Gateway().Selected() != "m2" {
		t.Fatalf("canceled ApplySelection mutated runtime: ids=%v sel=%q", rt.Gateway().ModelIDs(), rt.Gateway().Selected())
	}

	// 4. Switch-config cancel retires old A immediately and leaves gateway empty (never resurrects A).
	cSwitch, cancelSwitch := context.WithCancel(context.Background())
	errSwitch := make(chan error, 1)
	go func() { errSwitch <- rt.Refresh(cSwitch, cfgB, "") }()
	select {
	case <-entered:
		cancelSwitch()
	case <-time.After(2 * time.Second):
		cancelSwitch()
		t.Fatal("switch-config refresh did not start")
	}
	if err := <-errSwitch; !errors.Is(err, context.Canceled) {
		t.Fatalf("expected switch context.Canceled, got %v", err)
	}
	if len(rt.Gateway().ModelIDs()) != 0 || rt.Gateway().Selected() != "" {
		t.Fatalf("canceled switch must leave gateway cleared: ids=%v sel=%q", rt.Gateway().ModelIDs(), rt.Gateway().Selected())
	}
}

func TestPreviewNeverMutatesDefaultOrCatalog(t *testing.T) {
	srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			fmt.Fprint(w, `{"data":[{"id":"a1"},{"id":"a2"}]}`)
			return
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srvA.Close()

	srvB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"data":[{"id":"b1"}]}`)
	}))
	defer srvB.Close()

	srvC := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srvC.Close()

	ctx := context.Background()
	rt := NewRuntime(nil, nil)
	if err := rt.Refresh(ctx, catalog.Config{Provider: "custom", Base: srvA.URL + "/v1", Key: "key-a"}, "a2"); err != nil {
		t.Fatal(err)
	}

	rows, err := Preview(ctx, catalog.Config{Provider: "custom", Base: srvB.URL + "/v1", Key: "key-b"}, nil)
	if err != nil || len(rows) != 1 || rows[0]["id"] != "b1" {
		t.Fatalf("Preview B failed: rows=%v err=%v", rows, err)
	}
	if _, err := Preview(ctx, catalog.Config{Provider: "custom", Base: srvC.URL + "/v1", Key: "key-c"}, nil); err == nil {
		t.Fatal("expected Preview C 503 failure")
	}

	if !reflect.DeepEqual(rt.Gateway().ModelIDs(), []string{"a1", "a2"}) || rt.Gateway().Selected() != "a2" {
		t.Fatalf("Preview mutated active catalog/default: ids=%v sel=%q", rt.Gateway().ModelIDs(), rt.Gateway().Selected())
	}
}
