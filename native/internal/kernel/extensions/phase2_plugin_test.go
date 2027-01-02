package extensions

import (
	"context"
	"encoding/json"
	"testing"
)

func TestPluginDecisionFlags(t *testing.T) {
	names := []string{"active", "enabled", "bound", "scopeOK", "readOnly", "toolReadOnly"}
	for mask := 0; mask < 64; mask++ {
		p := map[string]bool{}
		for i, k := range names {
			p[k] = mask&(1<<i) != 0
		}
		raw, _ := json.Marshal(p)
		out, err := PluginAdmission(context.Background(), raw)
		var v map[string]bool
		if err != nil || json.Unmarshal(out, &v) != nil || v["permit"] != (mask == 15 || mask == 47 || mask == 63) {
			t.Fatalf("mask=%d out=%s err=%v", mask, out, err)
		}
	}
	if _, e := PluginAdmission(context.Background(), []byte("{}")); e == nil {
		t.Fatal("missing flags")
	}
	c, cancel := context.WithCancel(context.Background())
	cancel()
	if _, e := PluginAdmission(c, []byte("{}")); e != context.Canceled {
		t.Fatal(e)
	}
}
