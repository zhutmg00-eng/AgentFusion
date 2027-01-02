package execution

import (
	"strings"
	"testing"
)

func TestPhase2BatchAllBoundaries(t *testing.T) {
	checked := 0
	var walk func(string)
	walk = func(s string) {
		r, e := PlanBatch(M{"classes": s})
		if e != nil {
			t.Fatal(e)
		}
		marks := map[int]bool{}
		prev := 0
		for _, n := range r["ends"].([]int) {
			if n <= prev || n > len(s) {
				t.Fatal("nonmonotone")
			}
			marks[n] = true
			prev = n
		}
		for i := 1; i <= len(s); i++ {
			cut := i == len(s) || s[i-1] != 'R' || s[i] != 'R'
			if marks[i] != cut {
				t.Fatalf("wrong fence in %s at %d", s, i)
			}
		}
		checked++
		if len(s) < 7 {
			for _, v := range []byte("RSX") {
				walk(s + string(v))
			}
		}
	}
	walk("")
	if checked != 3280 {
		t.Fatal(checked)
	}
	if _, e := PlanBatch(M{"classes": strings.Repeat("R", 8192)}); e != nil {
		t.Fatal(e)
	}
	for _, p := range []M{{"classes": strings.Repeat("R", 8193)}, {"classes": "RW"}, {"classes": "Ｒ"}, {"classes": "R", "force": true}, {"classes": nil}} {
		if _, e := PlanBatch(p); e == nil {
			t.Fatal("accepted unexpected descriptor")
		}
	}
}
