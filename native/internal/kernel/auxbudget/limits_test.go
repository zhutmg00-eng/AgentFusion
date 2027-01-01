package auxbudget

import (
	"agentfusion/native/internal/kernel/gateway"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestFreeIsExplicitAndManagedUsageOnce(t *testing.T) {
	var provider, sink atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { provider.Add(1); answer(w, true) }))
	defer srv.Close()
	g, e := gateway.NewWithUsage(models(srv.URL), "main", "", srv.Client(), func(gateway.UsageRecord) { sink.Add(1) })
	if e != nil {
		t.Fatal(e)
	}
	d, _ := dbAt(t)
	defer d.Close()
	conf := cfg(0)
	s := makeService(t, g, d, conf)
	if _, e = s.Generate(t.Context(), "paid", "title", "", "u", ""); e == nil || provider.Load() != 0 {
		t.Fatal("zero-limit paid call", e)
	}
	conf.Prices = &Prices{}
	s = makeService(t, g, d, conf)
	out, e := s.Generate(t.Context(), "free", "title", "", "u", "")
	if e != nil || out.Receipt.ChargedPico != 0 || out.Receipt.Charged.Input != 12 || provider.Load() != 1 {
		t.Fatal(out, e)
	}
	v, e := s.Snapshot(t.Context())
	if e != nil || v.Calls != 1 || v.SpentPico != 0 || sink.Load() != 0 {
		t.Fatal("duplicate external sink or missing local receipt", v, e, sink.Load())
	}
}
func TestCorruptLedgerIsNotReset(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); answer(w, false) }))
	defer srv.Close()
	d, _ := dbAt(t)
	defer d.Close()
	bad := json.RawMessage(`{"Version":77,"Entries":{}}`)
	if e := d.UpdatePilotAux(t.Context(), func(json.RawMessage) (json.RawMessage, error) { return bad, nil }); e != nil {
		t.Fatal(e)
	}
	s := makeService(t, gw(t, srv, ""), d, cfg(1))
	if _, e := s.Generate(context.Background(), "x", "title", "test", "test", ""); e == nil || hits.Load() != 0 {
		t.Fatal("unknown ledger version overwritten")
	}
	if e := d.UpdatePilotAux(t.Context(), func(v json.RawMessage) (json.RawMessage, error) {
		if string(v) != string(bad) {
			t.Fatal("original bytes changed")
		}
		return nil, nil
	}); e != nil {
		t.Fatal(e)
	}
}
func TestDispatchFitsIntegerBoundary(t *testing.T) {
	for n := int64(0); n < 1024; n++ {
		if !fits(n, n*2, n*3, n*6) || n > 0 && fits(n, n*2, n*3, n*6-1) {
			t.Fatalf("integer ceiling at %d", n)
		}
	}
}

func TestBothPriceFieldsRequired(t *testing.T) {
	for _, s := range []string{`{}`, `{"inputPerMillion":1,"inputPerMillion":0,"outputPerMillion":0}`, `{"inputPerMillion":1e-400,"outputPerMillion":0}`, `{"inputPerMillion":0}`, `{"inputPerMillion":1,"outputPerMillion":null}`, `{"inputPerMillion":"0","outputPerMillion":1}`, `{"inputPerMillion":-1,"outputPerMillion":1}`} {
		if _, e := DecodePrices([]byte(s)); e == nil {
			t.Fatal("missing or untrusted price accepted", s)
		}
	}
	if v, e := DecodePrices([]byte(`{"inputPerMillion":0,"outputPerMillion":0}`)); e != nil || v == nil {
		t.Fatal(v, e)
	}
}

func TestCustomLimitsNeverRestoreMissingDefaults(t *testing.T) {
	d, _ := dbAt(t)
	defer d.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("unexpected request") }))
	defer srv.Close()
	for _, tc := range []struct {
		counts map[string]int
		caps   map[string]Tokens
		want   Tokens
	}{{map[string]int{"title": 1}, nil, Tokens{320, 32}}, {map[string]int{}, nil, Tokens{}}, {nil, map[string]Tokens{"title": {10, 3}}, Tokens{500, 150}}, {nil, map[string]Tokens{}, Tokens{}}} {
		c := cfg(1)
		c.DailyCounts = tc.counts
		c.Caps = tc.caps
		s := makeService(t, gw(t, srv, ""), d, c)
		if s.daily != tc.want {
			t.Fatal("broadened configured limits", s.daily, tc.want)
		}
		if tc.caps != nil && s.Plan("reflection", "", "x", "").Fits {
			t.Fatal("enabled missing purpose")
		}
	}
}
