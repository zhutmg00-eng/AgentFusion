package catalog

import "testing"

// DeepSeek V4 / V4.1 serve a 1M window; a profile sealed with the old 128K
// heuristic is raised on load, and GET /models' context_window is honoured.
func TestDeepSeekV4Window(t *testing.T) {
	m := Obj{"id": "deepseek-v4.1-flash", "contextWindow": float64(128000), "context_length": float64(128000)}
	UpgradeCachedModel(m, Config{Provider: "openai", Base: "https://api.deepseek.com"})
	if num(m["contextWindow"]) != 1000000 || num(m["context_length"]) != 1000000 {
		t.Fatalf("cached window not raised: %v", m)
	}
	big := Obj{"id": "deepseek-v4.1-flash", "contextWindow": float64(1048576)}
	UpgradeCachedModel(big, Config{Provider: "openai", Base: "https://api.deepseek.com"})
	if num(big["contextWindow"]) != 1048576 {
		t.Fatal("explicit larger window must stay")
	}
	old := Obj{"id": "deepseek-chat", "contextWindow": float64(64000)}
	UpgradeCachedModel(old, Config{Provider: "openai", Base: "https://api.deepseek.com"})
	if num(old["contextWindow"]) != 64000 {
		t.Fatal("non-V4 DeepSeek models keep their window")
	}
}
