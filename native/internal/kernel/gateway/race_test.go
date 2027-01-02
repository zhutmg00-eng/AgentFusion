package gateway

import (
	"agentfusion/native/internal/kernel/catalog"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// M07b Item 3: configuration races across Refresh, ApplySelection, key rotation,
// in-flight completions, and FrozenAux using two loopback servers sharing model ID "same".

func TestRaceRefreshAndApplySelectionCrossProvider(t *testing.T) {
	cases := []struct {
		name       string
		slowAction func(ctx context.Context, rt *Runtime, cfg catalog.Config) error
		fastAction func(ctx context.Context, rt *Runtime, cfg catalog.Config) error
		aStatus    int
	}{
		{
			name: "slow-refresh-A-vs-fast-selection-B",
			slowAction: func(ctx context.Context, rt *Runtime, cfg catalog.Config) error {
				return rt.Refresh(ctx, cfg, "same")
			},
			fastAction: func(ctx context.Context, rt *Runtime, cfg catalog.Config) error {
				return rt.ApplySelection(ctx, cfg, Selection{RetainIDs: []string{"same"}, DefaultID: "same"})
			},
			aStatus: 200,
		},
		{
			name: "slow-selection-A-vs-fast-refresh-B",
			slowAction: func(ctx context.Context, rt *Runtime, cfg catalog.Config) error {
				return rt.ApplySelection(ctx, cfg, Selection{RetainIDs: []string{"same", "only-a"}, DefaultID: "same"})
			},
			fastAction: func(ctx context.Context, rt *Runtime, cfg catalog.Config) error {
				return rt.Refresh(ctx, cfg, "same")
			},
			aStatus: 200,
		},
		{
			name: "slow-selection-A-vs-fast-selection-B",
			slowAction: func(ctx context.Context, rt *Runtime, cfg catalog.Config) error {
				return rt.ApplySelection(ctx, cfg, Selection{RetainIDs: []string{"same"}, DefaultID: "same"})
			},
			fastAction: func(ctx context.Context, rt *Runtime, cfg catalog.Config) error {
				return rt.ApplySelection(ctx, cfg, Selection{RetainIDs: []string{"same", "only-b"}, DefaultID: "same"})
			},
			aStatus: 200,
		},
		{
			name: "slow-manual-selection-A-404-vs-fast-refresh-B",
			slowAction: func(ctx context.Context, rt *Runtime, cfg catalog.Config) error {
				return rt.ApplySelection(ctx, cfg, Selection{RetainIDs: []string{}, ManualID: "same", DefaultID: "same"})
			},
			fastAction: func(ctx context.Context, rt *Runtime, cfg catalog.Config) error {
				return rt.Refresh(ctx, cfg, "same")
			},
			aStatus: 404,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			keyA, keyB := "key-origin-A", "key-origin-B"
			entered := make(chan struct{})
			release := make(chan struct{})
			var aHits, bHits, badAuth atomic.Int32

			srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer "+keyA {
					badAuth.Add(1)
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				switch r.URL.Path {
				case "/v1/models":
					close(entered)
					<-release
					if tc.aStatus != 200 {
						w.WriteHeader(tc.aStatus)
						return
					}
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprint(w, `{"data":[{"id":"same"},{"id":"only-a"}]}`)
				case "/v1/chat/completions":
					aHits.Add(1)
					fmt.Fprint(w, "data: [DONE]\n\n")
				default:
					w.WriteHeader(404)
				}
			}))
			defer srvA.Close()

			srvB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer "+keyB {
					badAuth.Add(1)
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				switch r.URL.Path {
				case "/v1/models":
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprint(w, `{"data":[{"id":"same"},{"id":"only-b"}]}`)
				case "/v1/chat/completions":
					bHits.Add(1)
					fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"B"},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
				default:
					w.WriteHeader(404)
				}
			}))
			defer srvB.Close()

			rt := NewRuntime(nil, nil)
			cfgA := catalog.Config{Provider: "custom", Base: srvA.URL + "/v1", Key: keyA}
			cfgB := catalog.Config{Provider: "custom", Base: srvB.URL + "/v1", Key: keyB}
			ctx := context.Background()

			slowErrCh := make(chan error, 1)
			go func() {
				slowErrCh <- tc.slowAction(ctx, rt, cfgA)
			}()
			select {
			case <-entered:
			case <-time.After(2 * time.Second):
				close(release)
				t.Fatal("slow A did not start")
			}

			if err := tc.fastAction(ctx, rt, cfgB); err != nil {
				close(release)
				t.Fatalf("fast B failed: %v", err)
			}
			close(release)
			slowErr := <-slowErrCh
			if slowErr == nil || !strings.Contains(slowErr.Error(), "superseded") {
				t.Fatalf("expected slow A superseded error, got %v", slowErr)
			}

			// B must remain authoritative; only-a must not exist; completions hit B with keyB.
			res, err := rt.Gateway().GenerateOnce(ctx, Obj{"modelId": "same", "messages": []any{}})
			if err != nil || !res.OK || res.Text != "B" {
				t.Fatalf("active same model failed: res=%+v err=%v", res, err)
			}
			staleOnlyA, err := rt.Gateway().GenerateOnce(ctx, Obj{"modelId": "only-a", "messages": []any{}})
			if err != nil || staleOnlyA.OK {
				t.Fatalf("only-a leaked from stale A: %+v %v", staleOnlyA, err)
			}
			if aHits.Load() != 0 || bHits.Load() != 1 || badAuth.Load() != 0 {
				t.Fatalf("hits mismatch a=%d b=%d badAuth=%d", aHits.Load(), bHits.Load(), badAuth.Load())
			}
		})
	}
}

func TestRaceSameEndpointKeyRotation(t *testing.T) {
	key1, key2 := "key-rotate-1", "key-rotate-2"
	entered := make(chan struct{})
	release := make(chan struct{})
	var mu sync.Mutex
	var completionAuths []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		switch r.URL.Path {
		case "/v1/models":
			if auth == "Bearer "+key1 {
				close(entered)
				<-release
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"data":[{"id":"same"}]}`)
		case "/v1/chat/completions":
			mu.Lock()
			completionAuths = append(completionAuths, auth)
			mu.Unlock()
			fmt.Fprint(w, "data: [DONE]\n\n")
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()

	rt := NewRuntime(srv.Client(), nil)
	ctx := context.Background()
	errCh := make(chan error, 1)
	go func() {
		errCh <- rt.Refresh(ctx, catalog.Config{Provider: "custom", Base: srv.URL + "/v1", Key: key1}, "same")
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("key1 refresh did not enter")
	}
	if err := rt.Refresh(ctx, catalog.Config{Provider: "custom", Base: srv.URL + "/v1", Key: key2}, "same"); err != nil {
		close(release)
		t.Fatalf("key2 refresh failed: %v", err)
	}
	close(release)
	if err := <-errCh; err == nil || !strings.Contains(err.Error(), "superseded") {
		t.Fatalf("expected superseded on stale key1 refresh, got %v", err)
	}

	res, err := rt.Gateway().GenerateOnce(ctx, Obj{"modelId": "same", "messages": []any{}})
	if err != nil || !res.OK {
		t.Fatalf("completion after rotation failed: %+v %v", res, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(completionAuths) != 1 || completionAuths[0] != "Bearer "+key2 {
		t.Fatalf("unexpected completion auth headers: %v", completionAuths)
	}
}

func TestRaceInFlightCompletionAndFrozenAuxIsolation(t *testing.T) {
	keyA, keyB := "key-inflight-A", "key-inflight-B"
	enteredComp := make(chan struct{})
	releaseComp := make(chan struct{})
	var badAuth, aComps, bComps atomic.Int32

	srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+keyA {
			badAuth.Add(1)
			w.WriteHeader(401)
			return
		}
		if r.URL.Path == "/v1/models" {
			fmt.Fprint(w, `{"data":[{"id":"same"}]}`)
			return
		}
		aComps.Add(1)
		close(enteredComp)
		<-releaseComp
		fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"from-A"},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
	}))
	defer srvA.Close()

	srvB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+keyB {
			badAuth.Add(1)
			w.WriteHeader(401)
			return
		}
		if r.URL.Path == "/v1/models" {
			fmt.Fprint(w, `{"data":[{"id":"same"}]}`)
			return
		}
		bComps.Add(1)
		fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"from-B"},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
	}))
	defer srvB.Close()

	rt := NewRuntime(nil, nil)
	ctx := context.Background()
	if err := rt.Refresh(ctx, catalog.Config{Provider: "custom", Base: srvA.URL + "/v1", Key: keyA}, "same"); err != nil {
		t.Fatal(err)
	}
	frozenA, err := rt.Gateway().FreezeAux("same")
	if err != nil {
		t.Fatal(err)
	}

	inFlight := make(chan OnceResult, 1)
	go func() {
		r, _ := rt.Gateway().GenerateOnce(ctx, Obj{"modelId": "same", "messages": []any{}})
		inFlight <- r
	}()
	select {
	case <-enteredComp:
	case <-time.After(2 * time.Second):
		close(releaseComp)
		t.Fatal("in-flight completion did not reach A")
	}

	// Switch to B while A's completion is still in flight.
	if err := rt.Refresh(ctx, catalog.Config{Provider: "custom", Base: srvB.URL + "/v1", Key: keyB}, "same"); err != nil {
		close(releaseComp)
		t.Fatal(err)
	}
	close(releaseComp)

	// In-flight A call finishes on A with keyA; new calls go to B with keyB; FrozenAux on A fails closed.
	rA := <-inFlight
	if !rA.OK || rA.Text != "from-A" {
		t.Fatalf("in-flight A drifted: %+v", rA)
	}
	rB, err := rt.Gateway().GenerateOnce(ctx, Obj{"modelId": "same", "messages": []any{}})
	if err != nil || !rB.OK || rB.Text != "from-B" {
		t.Fatalf("post-switch B call failed: %+v %v", rB, err)
	}
	if _, err := frozenA.Generate(ctx, "title", "", "hi", 16, func(context.Context) error { return nil }); err == nil || !strings.Contains(err.Error(), "retired") {
		t.Fatalf("FrozenAux from A must be retired after switch to B, got %v", err)
	}
	if badAuth.Load() != 0 || aComps.Load() != 1 || bComps.Load() != 1 {
		t.Fatalf("unexpected counts badAuth=%d a=%d b=%d", badAuth.Load(), aComps.Load(), bComps.Load())
	}
}

func TestRaceSlowAOverFailedBStaysCleared(t *testing.T) {
	keyA, keyB := "key-slow-A", "key-fail-B"
	entered := make(chan struct{})
	release := make(chan struct{})

	srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			close(entered)
			<-release
			fmt.Fprint(w, `{"data":[{"id":"same"}]}`)
			return
		}
		t.Error("stale A must not receive completions")
	}))
	defer srvA.Close()

	srvB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srvB.Close()

	rt := NewRuntime(nil, nil)
	ctx := context.Background()
	slowA := make(chan error, 1)
	go func() {
		slowA <- rt.Refresh(ctx, catalog.Config{Provider: "custom", Base: srvA.URL + "/v1", Key: keyA}, "same")
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("slow A did not start")
	}
	if err := rt.Refresh(ctx, catalog.Config{Provider: "custom", Base: srvB.URL + "/v1", Key: keyB}, "same"); err == nil {
		close(release)
		t.Fatal("expected B 503 failure")
	}
	close(release)
	if err := <-slowA; err == nil || !strings.Contains(err.Error(), "superseded") {
		t.Fatalf("expected superseded on slow A, got %v", err)
	}
	res, err := rt.Gateway().GenerateOnce(ctx, Obj{"modelId": "same", "messages": []any{}})
	if err != nil || res.OK {
		t.Fatalf("stale A resurrected catalog over failed B: %+v %v", res, err)
	}
}
