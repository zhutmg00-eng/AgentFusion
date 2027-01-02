package contextview

import (
	"context"
	"errors"
)

// Counts come from the source holder, not the model. The Go planner independently
// applies the established quarter-token heuristic and chooses any view transitions.
// No bytes, paths, identifiers or second writer are added to the bridge.
type wireCost struct {
	Base  int64      `json:"base"`
	Terms [][3]int64 `json:"terms"`
}
type wireRow struct {
	Costs []wireCost `json:"costs"`
	Edges [][3]int   `json:"edges"`
}
type wireFacts struct {
	Version int       `json:"version"`
	Prelude wireCost  `json:"prelude"`
	Rows    []wireRow `json:"rows"`
}
type ownedHeader int
type rowViews struct {
	costs []int
	edges map[[2]int]int
	index int
}

const factsKey = "__localContextViews"

var badFacts = errors.New("invalid bounded context facts")

func (w wireCost) charge() (int, error) {
	if w.Base < 0 || w.Base > 1<<45 || len(w.Terms) > 200000 {
		return 0, badFacts
	}
	cost := w.Base
	for _, t := range w.Terms {
		u, wide, minimum := t[0], t[1], t[2]
		if u < 0 || u > 1<<31 || wide < 0 || wide > u || (minimum != 0 && minimum != 8) {
			return 0, badFacts
		}
		cost += max(minimum, (u+3*wide+3)/4)
		if cost > 1<<49 {
			return 0, badFacts
		}
	}
	return int(cost), nil
}
func (w *ownedInput) unpackFacts(ctx context.Context) error {
	f := w.Facts
	if f == nil {
		return nil
	}
	if f.Version != 1 || w.System != "" || len(w.Tools) != 0 || len(f.Rows) != len(w.Messages) {
		return badFacts
	}
	head, err := f.Prelude.charge()
	if err != nil {
		return err
	}
	historyCap := max(32, (w.Budget.Available()-head)/4)
	w.Tools = []any{ownedHeader(head)}
	total := int64(head)
	for i, r := range f.Rows {
		if i&255 == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		m := w.Messages[i]
		if len(m) != 1 || m["role"] == nil || len(r.Costs) < 1 || len(r.Costs) > 12 || len(r.Edges) > 20 {
			return badFacts
		}
		if m["role"] != "tool" && (len(r.Costs) != 1 || len(r.Edges) != 0) {
			return badFacts
		}
		v := rowViews{costs: make([]int, len(r.Costs)), edges: map[[2]int]int{}}
		peak := 0
		for j, c := range r.Costs {
			if c.Base < 4 {
				return badFacts
			}
			v.costs[j], err = c.charge()
			if err != nil {
				return err
			}
			peak = max(peak, v.costs[j])
		}
		total += int64(peak)
		if total > 1<<50 {
			return badFacts
		}
		for _, e := range r.Edges {
			from, cap, to := e[0], e[1], e[2]
			if from < 0 || to <= from || to >= len(r.Costs) || (cap != historyCap && cap != 64 && cap != 256 && cap != -1) {
				return badFacts
			}
			k := [2]int{from, cap}
			if _, ok := v.edges[k]; ok {
				return badFacts
			}
			v.edges[k] = to
		}
		m[factsKey] = v
	}
	return nil
}
func applyView(m Object, v rowViews, cap int) (Object, bool) {
	to, ok := v.edges[[2]int{v.index, cap}]
	if !ok {
		return m, false
	}
	v.index = to
	out := copyObject(m)
	out[factsKey] = v
	return out, true
}
