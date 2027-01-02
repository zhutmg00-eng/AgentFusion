package app

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestApprovalPageTargets(t *testing.T) {
	target, detail := summarizeApprovalInput(json.RawMessage(`{"urls":["https://docs.example.com/a","https://docs.example.com/b","https://news.example.com/c"]}`))
	if target != "3 个网页 · docs.example.com、news.example.com" || !strings.Contains(detail, "docs.example.com/b") || !strings.Contains(detail, "news.example.com/c") {
		t.Fatal(target, detail)
	}
}
