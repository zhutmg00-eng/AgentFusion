package execution

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func TestReadOnlySearchVectors(t *testing.T) {
	var f struct {
		Files map[string]string
		Cases []struct {
			Name, Text     string
			Count, Matches int
			Args           M
		}
	}
	b, e := os.ReadFile("testdata/search.json")
	if e != nil || json.Unmarshal(b, &f) != nil {
		t.Fatal(e)
	}
	dir := t.TempDir()
	for name, text := range f.Files {
		p := filepath.Join(dir, name)
		if os.MkdirAll(filepath.Dir(p), 0700) != nil || os.WriteFile(p, []byte(text), 0600) != nil {
			t.Fatal(name)
		}
	}
	x := setup(t, Config{Root: dir, ReadOnly: true, Allowed: []string{"find", "grep"}})
	for i, c := range f.Cases {
		r := x.Execute(context.Background(), call(strconv.Itoa(i), c.Name, c.Args))
		if r["isError"] != false || r["content"].([]any)[0].(M)["text"] != c.Text {
			t.Fatalf("case %d: %#v want %q", i, r, c.Text)
		}
		d := r["details"].(M)
		if c.Name == "grep" && d["matches"] != c.Matches || c.Name == "find" && d["count"] != c.Count {
			t.Fatal(d)
		}
	}
}
