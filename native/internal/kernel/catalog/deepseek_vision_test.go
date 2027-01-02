package catalog

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

func TestDeepSeekV4MultimodalAndCachedUpgrade(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[
			{"id":"deepseek-v4.1-flash"},
			{"id":"deepseek-v4-flash"},
			{"id":"deepseek-v4-pro"},
			{"id":"deepseek-flash"},
			{"id":"deepseek-chat"},
			{"id":"deepseek-reasoner"}
		]}`))
	}))
	defer srv.Close()

	cfg := Config{Provider: "custom", Base: srv.URL + "/v1", Key: "test-key"}
	models, err := Discover(context.Background(), cfg, srv.Client())
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	byID := map[string]Obj{}
	for _, m := range models {
		byID[ss(m["id"])] = m
	}
	for _, visID := range []string{"deepseek-v4.1-flash", "deepseek-v4-flash", "deepseek-v4-pro", "deepseek-flash"} {
		in, _ := byID[visID]["input"].([]string)
		if !slices.Contains(in, "image") {
			t.Fatalf("%s expected image capability, got %v", visID, byID[visID]["input"])
		}
	}
	for _, txtID := range []string{"deepseek-chat", "deepseek-reasoner"} {
		in, _ := byID[txtID]["input"].([]string)
		if slices.Contains(in, "image") {
			t.Fatalf("%s should stay text-only, got %v", txtID, in)
		}
	}

	// Verify UpgradeCachedModel upgrades previously sealed JSON profiles (where input is []any{"text"}).
	cached := Obj{
		"id":           "deepseek-v4.1-flash",
		"api":          "openai-completions",
		"input":        []any{"text"},
		"display_name": "DeepSeek v4.1 Flash",
	}
	UpgradeCachedModel(cached, Config{Provider: "deepseek", Base: "https://api.deepseek.com/v1"})
	in, _ := cached["input"].([]string)
	if !slices.Contains(in, "image") {
		t.Fatalf("cached deepseek-v4.1-flash was not upgraded with image input: %#v", cached["input"])
	}
	compat, _ := cached["compat"].(Obj)
	if compat == nil || compat["thinkingFormat"] != "deepseek" {
		t.Fatalf("cached deepseek-v4.1-flash missing deepseek thinking compat: %#v", cached["compat"])
	}
}
