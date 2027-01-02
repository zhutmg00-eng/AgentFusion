package contextview

import (
	"context"
	"encoding/json"
	"testing"
)

func TestBoundedFactValidationAndNoRawData(t *testing.T) {
	good := func() ownedInput {
		return ownedInput{Version: 1, Mode: "view", Messages: Messages{{"role": "user"}},
			Budget: Budget{10000, 128, 0, .8}, Facts: &wireFacts{Version: 1, Prelude: wireCost{0, [][3]int64{{2, 1, 0}}},
				Rows: []wireRow{{Costs: []wireCost{{4, [][3]int64{{5, 1, 0}}}}}}}}
	}
	exec := func(w ownedInput) (ownedOutput, error) {
		b, _ := json.Marshal(w)
		out, e := HandlePrepare(context.Background(), b)
		var v ownedOutput
		if e == nil {
			e = json.Unmarshal(out, &v)
		}
		return v, e
	}
	w := good()
	v, e := exec(w)
	if e != nil || v.FactsVersion != 1 || v.Measurement.EstimatedTokens != 8 {
		t.Fatal("lost character-class charge or handshake")
	}
	cases := []func(*ownedInput){
		func(w *ownedInput) { w.Facts.Version++ },
		func(w *ownedInput) { w.System = "raw" },
		func(w *ownedInput) { w.Messages[0]["content"] = "raw" },
		func(w *ownedInput) { w.Facts.Rows[0].Costs[0].Base = 3 },
		func(w *ownedInput) { w.Facts.Rows[0].Costs[0].Terms[0] = [3]int64{1, 2, 0} },
		func(w *ownedInput) { w.Facts.Rows[0].Edges = [][3]int{{0, 64, 0}} },
		func(w *ownedInput) { w.Messages[0]["role"] = "tool"; w.Facts.Rows[0].Edges = [][3]int{{0, 64, 2000}} },
		func(w *ownedInput) {
			w.Messages[0]["role"] = "tool"
			w.Facts.Rows[0].Costs = append(w.Facts.Rows[0].Costs, wireCost{4, nil})
			w.Facts.Rows[0].Edges = [][3]int{{0, 999, 1}}
		},
	}
	for i, f := range cases {
		w := good()
		f(&w)
		if _, e := exec(w); e == nil {
			t.Fatalf("malformed transition/shape %d accepted", i)
		}
	}
}
