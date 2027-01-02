package extensions

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
)

func TestSourceBindings(t *testing.T) {
	for _, v := range []struct {
		k, hi, lo string
		want      []int
	}{{"skill", "user", "shared", []int{0, 1}}, {"profile", "project", "user", []int{3, 5}}, {"plugin", "project", "global", []int{3, 5}}} {
		rows := []map[string]any{{"k": 0, "s": v.hi}, {"k": 1, "s": v.hi}, {"k": 0, "s": v.lo}, {"k": 0, "s": v.hi}, {"k": 1, "s": v.lo}, {"k": 1, "s": v.hi}}
		p, _ := json.Marshal(map[string]any{"kind": v.k, "rows": rows})
		b, e := SelectSources(context.Background(), p)
		var out struct{ Slots []int }
		if e != nil || json.Unmarshal(b, &out) != nil || !reflect.DeepEqual(out.Slots, v.want) {
			t.Fatalf("%s wrong winners %v, %v", v.k, out, e)
		}
		c, stop := context.WithCancel(context.Background())
		stop()
		if _, e := SelectSources(c, p); e == nil {
			t.Fatal("cancelled source selection")
		}
	}
	for _, s := range []string{`{"kind":"other","rows":[]}`, `{"kind":"plugin","rows":[{"k":0,"s":"global"},{"k":2,"s":"project"}]}`, `{"kind":"skill","rows":[{"k":0,"s":"project"}]}`, `{"kind":"plugin","rows":[{"s":"builtin"}]}`, `{"kind":"profile","rows":[{"k":null,"s":"user"}]}`} {
		if _, e := SelectSources(context.Background(), []byte(s)); e == nil {
			t.Fatalf("accepted %s", s)
		}
	}
}

func TestEmptySourceFamily(t *testing.T) {
	for _, k := range []string{"skill", "profile", "plugin"} {
		b, _ := json.Marshal(map[string]any{"kind": k, "rows": []any{}})
		out, e := SelectSources(context.Background(), b)
		if e != nil || string(out) != "{\"slots\":[]}" {
			t.Fatalf("empty %s %s %v", k, out, e)
		}
	}
}
