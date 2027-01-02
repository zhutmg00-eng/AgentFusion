package execution

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestPhase2ExecutionVectors(t *testing.T) {
	var f struct {
		Decisions []struct {
			Name    string
			Input   M
			Allowed bool
		}
		Ranks []struct {
			Name            string
			Input, Expected M
		}
	}
	data, err := os.ReadFile("testdata/phase2_execution.json")
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(data, &f); err != nil {
		t.Fatal(err)
	}
	for _, d := range f.Decisions {
		t.Run("approval/"+d.Name, func(t *testing.T) {
			if got := ReviewReply(d.Input); got["allowed"] != d.Allowed {
				t.Fatalf("got %v want %v", got, d.Allowed)
			}
		})
	}
	for _, d := range f.Ranks {
		t.Run("rank/"+d.Name, func(t *testing.T) {
			got, e := RankRows(d.Input)
			if e != nil {
				t.Fatal(e)
			}
			raw, e := json.Marshal(got)
			if e != nil {
				t.Fatal(e)
			}
			var back M
			json.Unmarshal(raw, &back)
			if !reflect.DeepEqual(back, d.Expected) {
				t.Fatalf("%v != %v", back, d.Expected)
			}
		})
	}
	for _, bad := range []M{{"values": []any{true}, "offset": 0, "limit": 1}, {"values": []any{math.NaN()}, "offset": 0, "limit": 1}, {"values": make([]any, 50001), "offset": 0, "limit": 1}, {"values": []any{}, "offset": -1, "limit": 1}, {"values": []any{}, "offset": 0, "limit": 101}, {"values": []any{}, "offset": 0, "limit": 1, "session": "spoof"}} {
		if _, err := RankRows(bad); err == nil {
			t.Fatal("accepted invalid rank")
		}
	}
	for _, k := range []string{"aborted", "ok", "model", "answer"} {
		d := M{"aborted": false, "ok": true, "answer": "ALLOW", "model": "judge"}
		delete(d, k)
		if ReviewReply(d)["allowed"] != false {
			t.Fatal(k)
		}
	}
	if ReviewReply(M{"aborted": false, "ok": true, "answer": "ALLOW", "model": strings.Repeat("x", 1025)})["allowed"] != false {
		t.Fatal("overlong model")
	}
}
func TestPhase2RankMaxWithTies(t *testing.T) {
	v := make([]any, 50000)
	for i := range v {
		if i%5 != 0 {
			v[i] = i % 100
		}
	}
	r, e := RankRows(M{"values": v, "offset": 490, "limit": 20})
	if e != nil {
		t.Fatal(e)
	}
	ix := r["indices"].([]int)
	for j := 0; j < 10; j++ {
		if ix[j] != 99+(490+j)*100 || ix[j+10] != 98+j*100 {
			t.Fatal(ix)
		}
	}
	if r["stats"].(M)["count"] != 40000 {
		t.Fatal(r["stats"])
	}
}

// No action/prompt or untrusted tool content can be substituted for a once-only human decision.
func TestPhase2ApprovalAuditFailureHasNoEffect(t *testing.T) {
	b := NewApprovalBroker(time.Second)
	if err := b.AttachAudit(nil, func(M) error { return os.ErrPermission }); err != nil {
		t.Fatal(err)
	}
	var decision bool
	done := make(chan struct{})
	got := make(chan M, 1)
	go func() {
		defer close(done)
		decision, _ = b.AskNotify(context.Background(), "fixture", "turn1", "call1", "computer_click", "private coords", func(topic string, p M) {
			if topic == "approval_requested" {
				got <- p
			}
		})
	}()
	p := <-got
	status, _, _ := b.HTTP("POST", "/api/approvals/"+p["id"].(string), nil, M{"decision": "allow", "scope": "once", "by": "user"})
	<-done
	if status != 503 || decision {
		t.Fatalf("%d %v", status, decision)
	}
}
