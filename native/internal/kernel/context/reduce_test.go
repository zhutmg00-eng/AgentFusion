package contextview

import (
	"context"
	"encoding/json"
	"testing"
)

func TestScalarRejectsMixedMalformedOrMissingFacts(t *testing.T) {
	base := map[string]any{"version": 2, "mode": "view", "phase": "measure", "budget": Budget{4096, 256, 0, .8}, "head": 0, "total": 10, "lastUsage": map[string]any{}, "suspension": nil, "hasCompaction": false, "added": 0, "addedCost": 0, "switched": false, "failedSteps": -1, "keep": 4, "minSteps": 2, "count": 0, "aligned": false}
	for k, f := range map[string]func(map[string]any){
		"none": func(map[string]any) {}, "raw leaked": func(q map[string]any) { q["system"] = "synthetic" },
		"missing": func(q map[string]any) { delete(q, "total") }, "oversize": func(q map[string]any) { q["total"] = int64(1) << 52 },
		"bad phase": func(q map[string]any) { q["phase"] = "resolve" }, "bad state": func(q map[string]any) { q["lastUsage"] = map[string]any{"raw": "text"} },
		"bad bound": func(q map[string]any) { q["addedCost"] = 10000 }, "complex": func(q map[string]any) { q["suspension"] = map[string]any{"baselineTokens": map[string]any{}} },
	} {
		q := map[string]any{}
		for x, y := range base {
			q[x] = y
		}
		f(q)
		b, _ := json.Marshal(q)
		_, e := HandlePrepare(context.Background(), b)
		if (k == "none") != (e == nil) {
			t.Errorf("%s = %v", k, e)
		}
	}
}
