package contextview

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBoundedSummaryPages(t *testing.T) {
	b, _ := os.ReadFile("testdata/contract.json")
	var raw struct {
		SummaryPages struct {
			Model, First, Text, Last, Other                          string
			Cap, Window, Output, Max, Repeat, OtherRepeat, WantPages int
		}
	}
	if e := json.Unmarshal(b, &raw); e != nil {
		t.Fatal(e)
	}
	f := raw.SummaryPages
	body := f.First + strings.Repeat(f.Text, f.Repeat) + "\n\n" + strings.Repeat(f.Other, f.OtherRepeat) + f.Last
	var seen []string
	stream := func(ctx context.Context, q Object, emit func(Object) error) error {
		if len(array(q["tools"])) != 0 || q["purpose"] != "summary" || q["thinkingLevel"] != "off" {
			t.Error("summary escaped scope")
		}
		content := st(q["messages"].(Messages)[0]["content"])
		seen = append(seen, content)
		_ = emit(Object{"type": "usage", "usage": Object{"input": 1, "output": 1, "total": 2}})
		s := "summary" + string(rune('0'+len(seen)))
		return emit(Object{"type": "finish", "message": Object{"stopReason": "stop", "content": []any{Object{"type": "text", "text": s}}}})
	}
	run := NewGatewaySummarizer(stream, f.Model, Budget{f.Window, f.Output, 0, .8}, PageLimits{MaxTranscriptChars: f.Cap})
	s, u, e := run(context.Background(), Messages{{"role": "user", "content": body}}, f.Max, "auto")
	if e != nil || len(seen) != f.WantPages || s != "summary3" || u["total"] != float64(6) {
		t.Fatalf("summary result %q %d %v %v", s, len(seen), u, e)
	}
	if !strings.Contains(seen[0], f.First) || !strings.Contains(seen[1], "[上一段摘要] summary1") || !strings.Contains(seen[2], f.Last) {
		t.Fatal("dropped a page or summary carry")
	}
	stop, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, e = run(stop, nil, 80, "")
	if !errors.Is(e, context.Canceled) || len(seen) != 3 {
		t.Fatal("cancelled prior to request")
	}
	_, _, e = run(context.Background(), Messages{{"role": "user", "content": strings.Repeat("x", 10000)}}, 80, "")
	if e == nil || len(seen) != 3 {
		t.Fatal("unbounded page count")
	}
}
func TestImmutablePrivateArchive(t *testing.T) {
	root := t.TempDir()
	m := Messages{{"role": "assistant", "content": []any{Object{"type": "thinking", "text": "do-not-archive"}, Object{"type": "tool_call", "name": "read", "args": Object{"safe": 1}}}}, {"role": "tool", "toolCallId": "x", "isError": true, "content": []any{Object{"type": "text", "text": strings.Repeat("evidence-", 90) + "tail-marker"}, Object{"type": "image", "data": "image-secret"}}}}
	at := time.Unix(0, 0)
	body := RenderArchive(m, "a", "auto", at, 42)
	if !strings.Contains(body, "tail-marker") || strings.Contains(body, "do-not-archive") || strings.Contains(body, "image-secret") {
		t.Fatal("archive or privacy mismatch")
	}
	a, e := WriteArchive(root, "a", at, body, "Next steps:\nverify")
	if e != nil {
		t.Fatal(e)
	}
	second, e := WriteArchive(root, "a", at, "new", "new work")
	if e != nil || second.File == a.File {
		t.Fatal("overwritten archive")
	}
	s, e := ReadArchive(root, "a", a, a.Path)
	if e != nil || s != body {
		t.Fatal("archive mismatch")
	}
	if s, e = ReadArchive(root, "a", a, ActiveWorkPath); e != nil || !strings.Contains(s, "verify") {
		t.Fatal("active work mismatch")
	}
	if _, e = ReadArchive(root, "other", a, a.Path); e == nil {
		t.Fatal("other session read archive")
	}
	if _, e = WriteArchive(root, "..", at, body, "x"); e == nil {
		t.Fatal("unsafe session accepted")
	}
	if e = os.WriteFile(filepath.Join(root, "a", a.File), []byte(strings.Repeat("x", len(body))), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e = ReadArchive(root, "a", a, a.Path); e == nil {
		t.Fatal("tampered archive accepted")
	}
}
