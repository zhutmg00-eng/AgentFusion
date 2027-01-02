package gateway

import (
	"agentfusion/native/internal/kernel/catalog"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"unicode/utf8"
)

type gatewayIDRuleCase struct {
	Name              string `json:"name"`
	ID                string `json:"id"`
	Runes             int    `json:"runes"`
	Catalog           bool   `json:"catalog"`
	Manual            bool   `json:"manual"`
	TrimmedByDiscover bool   `json:"trimmedByDiscover"`
}

func TestGatewayAndSelectionIDRules(t *testing.T) {
	var doc struct {
		Cases []gatewayIDRuleCase `json:"cases"`
	}
	buf, err := os.ReadFile("../catalog/testdata/id_rules_parity.json")
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(buf, &doc); err != nil {
		t.Fatal(err)
	}

	// 1. Gateway.Replace enforces the catalog ID rule (1..256 runes, valid UTF-8,
	// no ASCII whitespace/control/DEL) rather than UTF-8 byte length.
	for _, c := range doc.Cases {
		t.Run("replace/"+c.Name, func(t *testing.T) {
			if utf8.RuneCountInString(c.ID) != c.Runes {
				t.Fatalf("rune mismatch")
			}
			g, err := New([]Obj{{"id": c.ID, "baseUrl": "http://127.0.0.1:3425/v1"}}, c.ID, "", nil)
			if c.Catalog && (err != nil || g == nil) {
				t.Fatalf("Replace rejected valid catalog ID %s: %v", c.Name, err)
			}
			if !c.Catalog && err == nil {
				t.Fatalf("Replace admitted invalid catalog ID %s", c.Name)
			}
		})
	}
	if _, err := New([]Obj{{"id": string([]byte{0xff, 0xfe}), "baseUrl": "http://127.0.0.1:3425/v1"}}, "", "", nil); err == nil {
		t.Fatal("Replace must reject invalid UTF-8")
	}

	// 2. ApplySelection RetainIDs uses the catalog ID rule (allowing 201/256 ASCII,
	// 100 Chinese >256 UTF-8 bytes, 129 emoji C4, and symbols discovered in catalog),
	// while ManualID uses the strict 1..200 ASCII rule.
	discovered := []string{
		strings.Repeat("a", 200),
		strings.Repeat("a", 201),
		strings.Repeat("a", 256),
		strings.Repeat("中", 100),
		strings.Repeat("😀", 129),
		"org@v1+beta",
	}
	payload, _ := json.Marshal(discovered)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(payload)
			return
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	cfg := catalog.Config{Provider: "custom", Base: srv.URL + "/v1", Key: "fixture-key"}
	ctx := context.Background()
	rt := NewRuntime(srv.Client(), nil)

	// Retain every discovered catalog model including non-ASCII and >200 ASCII IDs.
	if err := rt.ApplySelection(ctx, cfg, Selection{
		RetainIDs: discovered,
		DefaultID: discovered[4], // 129 emoji (C4)
	}); err != nil {
		t.Fatalf("ApplySelection RetainIDs rejected valid catalog IDs: %v", err)
	}
	for _, id := range discovered {
		res, err := rt.Gateway().GenerateOnce(ctx, Obj{"modelId": id, "messages": []any{}})
		if err != nil || !res.OK {
			t.Fatalf("retained catalog ID %q failed: res=%+v err=%v", id, res, err)
		}
	}

	// RetainIDs still rejects invalid catalog IDs (whitespace, control, >256 runes).
	for _, bad := range []string{"", "bad id", "bad\nid", strings.Repeat("a", 257), strings.Repeat("中", 257), strings.Repeat("😀", 257)} {
		if err := rt.ApplySelection(ctx, cfg, Selection{RetainIDs: []string{bad}}); err == nil {
			t.Fatalf("RetainIDs admitted invalid catalog ID %q", bad)
		}
	}

	// ManualID accepts 200 ASCII not in catalog.
	manual200 := strings.Repeat("m", 200)
	if err := rt.ApplySelection(ctx, cfg, Selection{
		RetainIDs: []string{},
		ManualID:  manual200,
		DefaultID: manual200,
	}); err != nil {
		t.Fatalf("ManualID rejected 200 ASCII: %v", err)
	}

	// ManualID rejects 201 ASCII, Chinese, emoji, leading punctuation, extra symbols, whitespace/control.
	for _, badManual := range []string{
		strings.Repeat("m", 201),
		strings.Repeat("m", 256),
		"中文模型-1",
		strings.Repeat("😀", 10),
		"-leading-dash",
		"org@v1",
		"bad id",
		"bad\nid",
	} {
		if err := rt.ApplySelection(ctx, cfg, Selection{RetainIDs: []string{}, ManualID: badManual, DefaultID: badManual}); err == nil {
			t.Fatalf("ManualID admitted invalid manual ID %q", badManual)
		}
	}
}
