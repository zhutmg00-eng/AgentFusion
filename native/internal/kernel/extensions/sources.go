package extensions

import (
	"context"
	"encoding/json"
	"errors"
)

// Host keys indicate equality only. Source labels classify authorized inputs;
// this table, not directory enumeration order or a host-supplied score,
// owns priority as well as each family's first/last tie policy.
var priorities = map[string]map[string]int{
	"skill":   {"user": 4, "shared": 3, "repo": 2, "builtin": 1},
	"profile": {"builtin": 1, "user": 2, "project": 3},
	"plugin":  {"builtin": 1, "global": 2, "project": 3},
}

func SelectSources(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	var p struct {
		Kind string
		Rows []struct {
			Key    *int   `json:"k"`
			Source string `json:"s"`
		}
	}
	if len(raw) > 4<<20 || json.Unmarshal(raw, &p) != nil || p.Rows == nil || len(p.Rows) > 65536 {
		return nil, errors.New("invalid extension sources")
	}
	ranks := priorities[p.Kind]
	if ranks == nil {
		return nil, errors.New("unknown source family")
	}
	wins := make([]int, 0)
	for i, row := range p.Rows {
		if i%128 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		r, ok := ranks[row.Source]
		if row.Key == nil || !ok {
			return nil, errors.New("invalid source label")
		}
		k := *row.Key
		if k < 0 || k > len(wins) {
			return nil, errors.New("invalid source slot")
		}
		if k == len(wins) {
			wins = append(wins, i)
			continue
		}
		prev := ranks[p.Rows[wins[k]].Source]
		if r > prev || r == prev && p.Kind != "skill" {
			wins[k] = i
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"slots": wins})
}
