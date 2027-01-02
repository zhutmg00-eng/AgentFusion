package execution

import (
	"context"
	"errors"
	"testing"
)

// A deterministic cancel signal during normalization, sort, merge or scan,
// not a timing race with a small CPU-only fixture.
type rankCancelAt struct {
	context.Context
	checks int
	at     int
}

func (c *rankCancelAt) Err() error {
	c.checks++
	if c.checks >= c.at {
		return context.Canceled
	}
	return nil
}
func TestRankRejectsLateAndInterruptedWork(t *testing.T) {
	a := make([]any, 50000)
	for i := range a {
		a[i] = (i * 719) % 319
	}
	p := M{"values": a, "offset": 7, "limit": 100}
	for _, cut := range []int{1, 110, 260, 700, 2000} {
		ctx := &rankCancelAt{Context: context.Background(), at: cut}
		got, err := RankRowsContext(ctx, p)
		if !errors.Is(err, context.Canceled) || got != nil {
			t.Fatalf("cut %d checks %d", cut, ctx.checks)
		}
	}
}
