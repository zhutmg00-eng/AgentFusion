package chatresp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"strings"
	"testing"
)

type cutReader struct {
	b    []byte
	step int
	end  error
}

func (r *cutReader) Read(b []byte) (int, error) {
	if len(r.b) == 0 {
		return 0, r.end
	}
	n := min(len(b), r.step, len(r.b))
	copy(b, r.b[:n])
	r.b = r.b[n:]
	return n, nil
}

func normal(a any) {
	switch v := a.(type) {
	case []any:
		for _, x := range v {
			normal(x)
		}
	case map[string]any:
		for k, x := range v {
			if k == "timestamp" {
				if _, ok := x.(float64); ok {
					v[k] = "<clock>"
				}
			} else if k == "argumentsError" && strings.HasPrefix(str(x), "工具参数不是合法 JSON：") {
				v[k] = "invalid_json"
			} else {
				normal(x)
			}
		}
	}
}
func TestSharedResponseOracle(t *testing.T) {
	var cs []struct {
		Name, Format, Body string
		Broken             bool
		AbortAfter         int
		Expected           []any
	}
	b, err := os.ReadFile("testdata/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(b, &cs); err != nil {
		t.Fatal(err)
	}
	for _, c := range cs {
		t.Run(c.Name, func(t *testing.T) {
			for _, step := range []int{1, 3, 7, 8192} {
				ctx, cancel := context.WithCancel(t.Context())
				end := error(io.EOF)
				if c.Broken {
					end = errors.New("fixture interrupted synthetic-credential")
				}
				ct := "text/event-stream"
				if c.Format == "json" {
					ct = "application/json; charset=utf-8"
				}
				got := []any{}
				e := Decode(ctx, "fixture", ct, &cutReader{[]byte(c.Body), step, end}, "synthetic-credential", func(ev map[string]any) error {
					b, er := json.Marshal(ev)
					if er != nil {
						return er
					}
					var x any
					if er = json.Unmarshal(b, &x); er != nil {
						return er
					}
					normal(x)
					got = append(got, x)
					if c.AbortAfter == len(got) {
						cancel()
					}
					return nil
				})
				cancel()
				if e != nil || !reflect.DeepEqual(got, c.Expected) {
					g, _ := json.Marshal(got)
					w, _ := json.Marshal(c.Expected)
					t.Fatalf("chunk=%d error=%v\ngot  %s\nwant %s", step, e, g, w)
				}
			}
		})
	}
}
func TestSinkFailureAndTermination(t *testing.T) {
	fail := errors.New("sink intentionally stopped")
	for _, wire := range []string{"data: [DONE]\n\n", "data: {\"error\":{\"message\":\"fail\"}}\n\n", "data: {\"choices\":[{\"delta\":{\"content\":\"x\"}}]}\n\n"} {
		n := 0
		e := Decode(t.Context(), "fixture", "text/event-stream", strings.NewReader(wire), "", func(ev map[string]any) error {
			n++
			if n == 2 {
				return fail
			}
			return nil
		})
		if !errors.Is(e, fail) || n != 2 {
			t.Fatalf("got %v, count=%d", e, n)
		}
	}
}
func TestManyOutOfOrderToolCalls(t *testing.T) {
	const N = 80
	var w bytes.Buffer
	for i := N - 1; i >= 0; i-- {
		fmt.Fprintf(&w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":%d,\"id\":\"t%d\",\"function\":{\"name\":\"read\",\"arguments\":\"{\\\"n\\\":\"}}]}}]}\n\n", i, i)
	}
	for i := 0; i < N; i++ {
		fmt.Fprintf(&w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":%d,\"function\":{\"arguments\":\"%d}\"}}]}}]}\n\n", i, i)
	}
	w.WriteString("data: [DONE]")
	start, end, done := 0, 0, 0
	e := Decode(t.Context(), "fixture", "text/event-stream", &w, "", func(ev map[string]any) error {
		switch ev["type"] {
		case "tool_call_start":
			start++
		case "tool_call_end":
			i := end
			end++
			if ev["id"] != fmt.Sprintf("t%d", i) || obj(ev["args"])["n"] != float64(i) {
				return fmt.Errorf("unexpected ownership at index %d", i)
			}
		case "finish":
			done++
			if ev["reason"] != "tool_calls" || len(obj(ev["message"])["content"].([]event)) != N {
				return errors.New("bad completed message")
			}
		}
		return nil
	})
	if e != nil || start != N || end != N || done != 1 {
		t.Fatalf("got %v, %d/%d/%d", e, start, end, done)
	}
}
func TestPerFrameLimitYieldsOnlyError(t *testing.T) {
	wire := "data: " + strings.Repeat("a", 8<<20)
	var types []string
	if e := Decode(t.Context(), "fixture", "text/event-stream", strings.NewReader(wire), "", func(ev map[string]any) error { types = append(types, str(ev["type"])); return nil }); e != nil || strings.Join(types, ",") != "start,error" {
		t.Fatal(e, types)
	}
}
func TestJSONBodyLimit(t *testing.T) {
	var types []string
	r := io.LimitReader(spaceReader{}, maxResponseBytes+200)
	if e := Decode(t.Context(), "fixture", "application/json", r, "", func(ev map[string]any) error {
		types = append(types, str(ev["type"]))
		if ev["type"] == "error" && ev["message"] != "Chat response exceeds byte limit" {
			t.Errorf("%v", ev["message"])
		}
		return nil
	}); e != nil || strings.Join(types, ",") != "start,error" {
		t.Fatal(e, types)
	}
}

type spaceReader struct{}

func (spaceReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = ' '
	}
	return len(p), nil
}
func BenchmarkSmallChat(b *testing.B) {
	w := []byte("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")
	b.ReportAllocs()
	b.SetBytes(int64(len(w)))
	for i := 0; i < b.N; i++ {
		if e := Decode(context.Background(), "fixture", "text/event-stream", bytes.NewReader(w), "", func(map[string]any) error { return nil }); e != nil {
			b.Fatal(e)
		}
	}
}
