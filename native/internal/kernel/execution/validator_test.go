package execution

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func TestLiveSchemaSnapshot(t *testing.T) {
	var schemas map[string]M
	var cases []struct {
		Tool, Name string
		Args, Want M
		Valid      bool
	}
	b, e := os.ReadFile("testdata/tool-schemas.json")
	if e != nil || json.Unmarshal(b, &schemas) != nil || len(schemas) != 45 {
		t.Fatal(e, len(schemas))
	}
	b, e = os.ReadFile("testdata/schema-cases.json")
	if e != nil || json.Unmarshal(b, &cases) != nil || len(cases) < 340 {
		t.Fatal(e, len(cases))
	}
	vs := map[string]*Validator{}
	for k, s := range schemas {
		v, e := CompileSchema(s)
		if e != nil {
			t.Fatal(k, e)
		}
		vs[k] = v
	}
	for _, c := range cases {
		t.Run(c.Tool+"/"+c.Name, func(t *testing.T) {
			got, e := vs[c.Tool].Check(c.Args, true)
			if (e == nil) != c.Valid {
				t.Fatalf("%s %s error %v", c.Tool, c.Name, e)
			}
			if c.Want != nil {
				b, e := json.Marshal(got)
				if e != nil {
					t.Fatal(e)
				}
				var cmp M
				if json.Unmarshal(b, &cmp) != nil || !reflect.DeepEqual(cmp, c.Want) {
					t.Fatal(cmp, c.Want)
				}
			}
		})
	}
}
func TestUnsupportedSchemasNeverAuthorize(t *testing.T) {
	for _, bad := range []M{{"$ref": "http://invalid.test/schema"}, {"if": M{}, "then": M{}}, {"pattern": "(?:sample)"}, {"$schema": "unknown"}, {"type": "not-a-type"}, {"allOf": []any{}}, {"unevaluatedProperties": false}, {"$async": true}, {"minItems": -1}, {"enum": []any{}}} {
		if _, e := CompileSchema(bad); e == nil {
			t.Fatalf("accepted unsupported schema %v", bad)
		}
	}
}
func TestPrecisionAndApprovalOrder(t *testing.T) {
	cfg := Config{Root: t.TempDir(), SessionID: "s", Allowed: []string{"probe"}, Authorize: permit}
	counter, asked := 0, 0
	cfg.Approve = func(ctx context.Context, r Request) (Decision, error) {
		asked++
		return Decision{r.SessionID, r.CallID, r.Nonce, true}, nil
	}
	cfg.Foreground = map[string]Foreground{"probe": {Parameters: M{"type": "object", "properties": M{"rows": M{"type": "array", "items": M{"type": "object", "required": []string{"n"}, "properties": M{"n": M{"type": "number"}}}}}, "required": []string{"rows"}}, Validate: func(M) error { return nil }, Run: func(context.Context, Request) (string, error) { counter++; return "ok", nil }}}
	x := setup(t, cfg)
	for i := 0; i < 32; i++ {
		for j, raw := range []string{"[{\"n\":1,\"\\u006e\":12}]", "[{\"n\":9007199254740993}]", "[{\"n\":1e999}]", "[{\"n\":" + strconv.Itoa(i) + ".25}]"} {
			r := x.Execute(context.Background(), call(strconv.Itoa(4*i+j), "probe", M{"rows": raw}))
			if (r["isError"] == true) != (j != 3) {
				t.Fatal(i, j, r)
			}
		}
	}
	if asked != 32 || counter != 32 {
		t.Fatal(asked, counter)
	}
	v, _ := CompileSchema(M{"type": "object", "properties": M{"n": M{"type": "number"}}})
	for _, n := range []json.Number{"9007199254740993", "1e999", "0.100000000000000000001"} {
		if _, e := v.Check(M{"n": n}, true); e == nil {
			t.Fatal(n)
		}
	}
}
func TestScopedLinkAndFrozenAliases(t *testing.T) {
	base := t.TempDir()
	workspace := filepath.Join(base, "workspace")
	if e := os.Mkdir(workspace, 0700); e != nil {
		t.Fatal(e)
	}
	target := filepath.Join(workspace, "frozen")
	if e := os.WriteFile(target, []byte("original"), 0600); e != nil {
		t.Fatal(e)
	}
	x := setup(t, Config{Root: workspace, Allowed: []string{"read", "write"}, Authorize: permit, ProtectedPaths: []string{"frozen"}})
	ctx := context.Background()
	if e := os.Link(target, filepath.Join(workspace, "alias")); e != nil {
		t.Fatal(e)
	}
	res := x.Execute(ctx, call("w", "write", M{"path": "alias", "content": "new"}))
	if kind(res) != "permission" {
		t.Fatalf("alias of explicitly frozen source not blocked %v", res)
	}
	data, _ := os.ReadFile(target)
	if string(data) != "original" {
		t.Fatal("modified frozen bytes")
	}
	a, _ := os.Stat(target)
	b, _ := os.Stat(filepath.Join(workspace, "alias"))
	if !os.SameFile(a, b) {
		t.Fatal("frozen alias changed")
	}
	read := x.Execute(ctx, call("r", "read", M{"path": "alias"}))
	if kind(read) != "permission" {
		t.Fatal("reading multiple-link target should fail closed", read)
	}
	t.Run("synthetic-directory-link", func(t *testing.T) {
		other := filepath.Join(base, "other")
		if e := os.Mkdir(other, 0700); e != nil {
			t.Fatal(e)
		}
		if e := os.Symlink(other, filepath.Join(workspace, "linked")); e != nil {
			t.Skip("account lacks platform symlink creation capability")
		}
		r := x.Execute(ctx, call("not-sent", "write", M{"path": "linked/sample.txt", "content": "unused"}))
		if kind(r) != "permission" {
			t.Fatal(r)
		}
		items, _ := os.ReadDir(other)
		if len(items) != 0 {
			t.Fatal("unexpected write")
		}
	})
}
func TestDeniedRequestsAreBoundedNotRetried(t *testing.T) {
	asked := 0
	x := setup(t, Config{Allowed: []string{"probe"}, Authorize: permit, Approve: func(context.Context, Request) (Decision, error) { asked++; return Decision{}, nil }, Foreground: map[string]Foreground{"probe": {Parameters: M{"type": "object"}, Validate: func(M) error { return nil }, Run: func(context.Context, Request) (string, error) { t.Fatal("unexpected execution"); return "", nil }}}})
	for i, k := range []string{"permission", "permission", "loop"} {
		if r := x.Execute(context.Background(), call(strconv.Itoa(i), "probe", M{})); !strings.EqualFold(kind(r), k) {
			t.Fatal(r)
		}
	}
	if asked != 2 {
		t.Fatal(asked)
	}
}
