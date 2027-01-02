package sessionflow

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"
)

func TestPhase2ControlVectors(t *testing.T) {
	b, e := os.ReadFile("testdata/phase2_control.json")
	if e != nil {
		t.Fatal(e)
	}
	var cases []struct {
		Name  string
		Phase string
		Facts map[string]bool
		Want  controlDecision
	}
	if e = json.Unmarshal(b, &cases); e != nil {
		t.Fatal(e)
	}
	for _, v := range cases {
		t.Run(v.Phase+"/"+v.Name, func(t *testing.T) {
			raw, e := json.Marshal(controlInput{v.Phase, v.Facts})
			if e != nil {
				t.Fatal(e)
			}
			b, e := HandleControl(context.Background(), raw)
			if e != nil {
				t.Fatal(e)
			}
			var got controlDecision
			if e = json.Unmarshal(b, &got); e != nil || got != v.Want {
				t.Fatalf("got %s want %+v", b, v.Want)
			}
			var fields map[string]any
			_ = json.Unmarshal(raw, &fields)
			for k := range v.Facts {
				backup := v.Facts[k]
				delete(v.Facts, k)
				short, _ := json.Marshal(controlInput{v.Phase, v.Facts})
				if _, e := HandleControl(context.Background(), short); e == nil {
					t.Fatal("missing field accepted", k)
				}
				v.Facts[k] = backup
			}
		})
	}
}
func TestControlInvalidAndCancelled(t *testing.T) {
	for _, b := range [][]byte{nil, []byte(`{"phase":"finish","facts":{"stopped":null}}`), []byte(`{"phase":"unknown","facts":{}}`), []byte(`{"phase":"finish","facts":{},"text":"no"}`), bytes.Repeat([]byte("x"), 4097)} {
		if _, e := HandleControl(context.Background(), b); e == nil {
			t.Fatal("invalid frame")
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, e := HandleControl(ctx, nil); e == nil {
		t.Fatal("ignored cancel")
	}
}

// Standalone stdin/stdout test adapter for cross-process acceptance only.
// No host services, user data, sockets or model access. Never compiled in the application.
func TestPhase2Pipe(t *testing.T) {
	if os.Getenv("AF_CHECK_M11_PIPE") != "v1" {
		return
	}
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		out, e := HandleControl(context.Background(), in.Bytes())
		if e != nil {
			fmt.Println(`{"error":true}`)
		} else {
			fmt.Println(string(out))
		}
	}
	if e := in.Err(); e != nil {
		t.Fatal(e)
	}
}
