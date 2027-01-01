package catalog

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestManyModelsDedupAndBounds(t *testing.T) {
	const n = 512
	list := make([]any, 0, 4*n)
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("fixture-text-%03d", i)
		list = append(list, Obj{"id": id, "input": []any{"text", "image/png", "image"}}, id, Obj{"id": id + " bad"}, Obj{"id": id + "-other", "type": "embedding"})
	}
	b, _ := json.Marshal(Obj{"data": list})
	cl := &http.Client{Transport: transport(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(b)))}, nil
	})}
	got, e := Discover(context.Background(), Config{"custom", "http://127.0.0.1:4242/v1", ""}, cl)
	if e != nil || len(got) != n {
		t.Fatal(len(got), e)
	}
	for i, m := range got {
		if m["id"] != fmt.Sprintf("fixture-text-%03d", i) || m["index"] != i || len(m["input"].([]string)) != 2 {
			t.Fatal(i, m["id"])
		}
	}
}
