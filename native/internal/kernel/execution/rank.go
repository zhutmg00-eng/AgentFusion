package execution

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"slices"
)

// RankRows executes the CPU-only substep of data_analyze / browser_read_pages.
// The host retains all path/URL policy, parsing, row data and IO ownership.
// Input is the JS-normalized numeric column (nil for a missing/invalid value).
func RankRows(in M) (M, error) { return RankRowsContext(context.Background(), in) }

func RankRowsContext(ctx context.Context, in M) (M, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	values, ok := in["values"].([]any)
	if !ok || len(values) > 50000 || len(in) != 3 {
		return nil, errors.New("invalid rank column")
	}
	integer := func(v any) (float64, bool) {
		n, ok := rankNumber(v)
		return n, ok && n >= 0 && n <= 9007199254740991 && n == math.Trunc(n)
	}
	off, ok := integer(in["offset"])
	if !ok {
		return nil, errors.New("invalid rank offset")
	}
	limit, ok := integer(in["limit"])
	if !ok || limit < 1 || limit > 100 {
		return nil, errors.New("invalid rank limit")
	}
	type entry struct {
		index int
		n     float64
		valid bool
	}
	ranked := make([]entry, len(values))
	for i, v := range values {
		if i%256 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		ranked[i].index = i
		if v == nil {
			continue
		}
		n, ok := rankNumber(v)
		if !ok {
			return nil, errors.New("invalid rank value")
		}
		ranked[i].n, ranked[i].valid = n, true
	}
	// Stable chunk sorts bound cancellation latency; a stable merge joins
	// chunks before computing the sum in the original Node order.
	compare := func(a, b entry) int {
		if a.valid != b.valid {
			if a.valid {
				return -1
			}
			return 1
		}
		if a.n > b.n {
			return -1
		}
		if a.n < b.n {
			return 1
		}
		return 0
	}
	const block = 128
	for start := 0; start < len(ranked); start += block {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		slices.SortStableFunc(ranked[start:min(start+block, len(ranked))], compare)
	}
	if len(ranked) > block {
		tmp := make([]entry, len(ranked))
		for span := block; span < len(ranked); span *= 2 {
			for lo := 0; lo < len(ranked); lo += 2 * span {
				mid, hi := min(lo+span, len(ranked)), min(lo+2*span, len(ranked))
				i, j := lo, mid
				for k := lo; k < hi; k++ {
					if k%256 == 0 {
						if err := ctx.Err(); err != nil {
							return nil, err
						}
					}
					if j >= hi || i < mid && compare(ranked[i], ranked[j]) <= 0 {
						tmp[k] = ranked[i]
						i++
					} else {
						tmp[k] = ranked[j]
						j++
					}
				}
			}
			ranked, tmp = tmp, ranked
		}
	}
	sum := float64(0)
	count := 0
	for i, r := range ranked {
		if i%256 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		if !r.valid {
			break
		}
		sum += r.n
		count++
	}
	stat := M{"count": count}
	if count != 0 {
		stat["max"] = ranked[0].n
		stat["min"] = ranked[count-1].n
		if math.IsInf(sum, 0) || math.IsNaN(sum) {
			stat["sum"] = nil
			stat["mean"] = nil
		} else {
			stat["sum"] = sum
			stat["mean"] = sum / float64(count)
		}
	}
	start := len(ranked)
	if off < float64(start) {
		start = int(off)
	}
	end := min(len(ranked), start+int(limit))
	ix := make([]int, 0, end-start)
	for _, r := range ranked[start:end] {
		ix = append(ix, r.index)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return M{"total": len(values), "indices": ix, "stats": stat}, nil
}
func rankNumber(v any) (float64, bool) {
	var n float64
	switch t := v.(type) {
	case int:
		n = float64(t)
	case float64:
		n = t
	case json.Number:
		var e error
		n, e = t.Float64()
		if e != nil {
			return 0, false
		}
	default:
		return 0, false
	}
	return n, !math.IsInf(n, 0) && !math.IsNaN(n)
}
