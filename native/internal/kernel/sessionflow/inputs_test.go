package sessionflow

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestPrivateInputCreateBoundaries(t *testing.T) {
	d := func(name, txt string) M { return M{"name": name, "content": txt} }
	one := func(n, c string) M { return M{"inputs": []any{d(n, c)}} }
	good := []M{one("empty.TXT", ""), one(strings.Repeat("𠮷", 88)+".txt", strings.Repeat("x", 102400)), {"markdown_input": strings.Repeat("𠮷", 500000)}, {"prompt": strings.Repeat("🌙", 8000)}, {"inputs": []any{d("a.TXT", "1"), d("a.TXT", "2"), d("s.yml", "\n")}, "markdown_input": "    report。\r\n X  "}}
	for i, m := range good {
		r, _, e := startRecord(m)
		if e != nil {
			t.Fatalf("allowed boundary %d: %v", i, e)
		}
		if i == 4 && (len(r.Inputs) != 4 || r.Title != "report" || r.Inputs[0].Path == r.Inputs[1].Path) {
			t.Fatal("duplicate names and markdown lost")
		}
	}
	bads := []M{one("bad.png", ""), one("b/secret.txt", "x"), one("D:\\a.txt", "x"), one("a\x1a.md", "x"), one(strings.Repeat("𠮷", 89)+".txt", ""), one("f.md", strings.Repeat("界", 34134)), {"inputs": []any{d("a.md", ""), d("b.md", ""), d("c.md", ""), d("d.md", "")}}, {"inputs": []any{M{"name": "a.txt", "path": "D:\\x"}}}, {"inputs": []any{M{"name": "a.md", "content": 1}}}, {"markdown_input": strings.Repeat("A", 2_000_001)}, {"markdown_input": "\uFEFF \r\t"}, {"markdown_input": nil}, {"prompt": strings.Repeat("🌙", 8001)}, {"prompt": "/goal", "inputs": []any{d("a.md", "x")}}}
	for i, m := range bads {
		if _, _, e := startRecord(m); e == nil {
			t.Fatalf("invalid boundary %d accepted", i)
		}
	}
}
func TestPrivateInputPagedUnicodeAndScope(t *testing.T) {
	original := strings.Repeat("🌙界z", 4001)
	f := privateInput{ID: "own", Path: "inputs/1-file.txt", Content: "line1\r\n" + original + "\rtrailer\nfound"}
	args := M{"file_id": "own", "start_line": 2, "line_count": 1}
	built := ""
	for j := 0; j < 12; j++ {
		src, e := privatePage(f, args)
		if e != nil {
			t.Fatal(e)
		}
		_, after, _ := strings.Cut(src, "\n\n")
		part, clause, has := strings.Cut(after, "\n\n未读完；继续使用 task_file_read(")
		built += part
		if !has {
			t.Fatalf("line 2 should continue to 3; got %d", j)
		}
		if e = json.Unmarshal([]byte(strings.TrimSuffix(clause, ")。")), &args); e != nil {
			t.Fatal(e)
		}
		if numberV(args["start_line"]) == 3 {
			break
		}
	}
	if built != original {
		t.Fatalf("rune drift or loss: %d, wanted %d", len(built), len(original))
	}
	filtered, e := privatePage(f, M{"file_id": "own", "contains": "found"})
	if e != nil || !strings.Contains(filtered, "[4] found") {
		t.Fatal(e, filtered)
	}
	for _, m := range []M{{"start_line": 0}, {"line_count": 101}, {"start_column": 22222}, {"start_line": 1.2}, {"contains": "x", "start_column": 2}, {"contains": "\n"}} {
		if _, e = privatePage(f, m); e == nil {
			t.Fatalf("invalid args accepted %v", m)
		}
	}
	own := record{ID: "a", Active: "t", Inputs: []privateInput{f}}
	peer := record{ID: "b", Active: "t", Inputs: []privateInput{{ID: "other", Path: f.Path, Content: "SECRET-B"}}}
	s := &Server{records: map[string]record{"a": own, "b": peer}}
	for _, name := range []string{"task_file_read", "task_file_list"} {
		c := M{"name": name, "args": M{}}
		if name == "task_file_read" {
			c["args"] = M{"file_id": "other"}
		}
		o := s.readTaskInput(context.Background(), "a", "t", c)
		raw, _ := json.Marshal(o)
		if strings.Contains(string(raw), "SECRET-B") || strings.Contains(string(raw), "other") || name == "task_file_read" && o["isError"] != true {
			t.Fatal("scope crossed", string(raw))
		}
	}
	if o := s.readTaskInput(context.Background(), "b", "stale", M{"name": "task_file_read", "args": M{"file_id": "other"}}); o["isError"] != true {
		t.Fatal("stale read allowed")
	}
}
