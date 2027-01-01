package usage

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

func fixtures[T any](t *testing.T, file string) []T {
	t.Helper()
	b, err := os.ReadFile("testdata/" + file + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []T
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) == 0 {
		t.Fatal("missing migration cases")
	}
	return cases
}

// Compare the complete wire object. Dropping a zero-valued field is a change.
func check(t *testing.T, got Usage, want map[string]float64) {
	t.Helper()
	b, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]float64
	if err := json.Unmarshal(b, &fields); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(fields, want) {
		t.Fatalf("got %s, want %v", b, want)
	}
}

func TestProviderUsage(t *testing.T) {
	type fixture struct {
		Name    string
		API     string
		Samples []map[string]any
		Want    map[string]float64
	}
	for _, c := range fixtures[fixture](t, "providers") {
		t.Run(c.Name, func(t *testing.T) {
			if len(c.Samples) == 0 {
				t.Fatal("empty stream")
			}
			var got Usage
			for _, sample := range c.Samples {
				switch c.API {
				case "openai-completions":
					got = Chat(sample)
				case "openai-responses":
					got = Responses(sample)
				case "anthropic-messages":
					got = Anthropic(got, sample)
				default:
					t.Fatalf("unknown protocol %q", c.API)
				}
			}
			check(t, got, c.Want)
		})
	}
}

func TestSumUsage(t *testing.T) {
	type fixture struct {
		Name string
		A, B Usage
		Want map[string]float64
	}
	for _, c := range fixtures[fixture](t, "sums") {
		t.Run(c.Name, func(t *testing.T) {
			check(t, c.A.Add(c.B), c.Want)
			check(t, c.B.Add(c.A), c.Want)
		})
	}
}

func TestPatchDoesNotChangePrevious(t *testing.T) {
	start := Anthropic(Usage{}, map[string]any{"input_tokens": json.Number("12"), "output_tokens": 1})
	last := Anthropic(start, map[string]any{"output_tokens": 9})
	if start.Total != 13 || last.Total != 21 || Anthropic(last, nil) != last {
		t.Fatalf("bad patch: start=%+v last=%+v", start, last)
	}
}

func BenchmarkChat(b *testing.B) {
	raw := map[string]any{"prompt_tokens": 4096.0, "completion_tokens": 128.0,
		"prompt_tokens_details": map[string]any{"cached_tokens": 1024.0}}
	b.ReportAllocs()
	for b.Loop() {
		if Chat(raw).Input != 3072 {
			b.Fatal("unexpected fresh input")
		}
	}
}
