package contextview

import (
	"strings"
	"testing"
)

// A long read-heavy turn: every step reads another ~4k-token file. The fold
// boundary must not move on every step (that breaks the provider's prefix
// cache each request), and folded outputs must say they were read before.
func TestPruneBoundaryIsSteppedAndSignposted(t *testing.T) {
	model := Object{"id": "m", "contextWindow": 128000, "maxOutputTokens": 32768}
	chapter := strings.Repeat("统计学第一章 描述统计 均值 方差 标准差。", 300)
	msgs := Messages{{"role": "user", "content": []any{Object{"type": "text", "text": "读完所有章节后写复习资料"}}}}
	var prevFolded string
	changes, folded := 0, 0
	for step := 0; step < 40; step++ {
		id := "c" + string(rune('a'+step))
		msgs = append(msgs,
			Object{"role": "assistant", "content": []any{Object{"type": "tool_call", "id": id, "name": "read", "args": Object{"path": "ch.txt"}}}},
			Object{"role": "tool", "toolCallId": id, "toolName": "read", "content": []any{Object{"type": "text", "text": chapter}}},
		)
		out := Prepare(Input{Snapshot: Snapshot{Messages: msgs, LastCompaction: -1}, Model: model, Override: msgs})
		if out.Measurement.OverBudget {
			t.Fatalf("step %d over budget: %+v", step, out.Measurement)
		}
		var marks []byte
		for _, m := range out.Messages {
			if m["role"] != "tool" {
				continue
			}
			txt := jsString(obj(array(m["content"])[0])["text"])
			if strings.HasPrefix(txt, "[较早的工具输出已折叠") {
				marks = append(marks, '1')
				folded++
			} else {
				marks = append(marks, '0')
			}
		}
		// Compare only the prefix that existed before this step.
		cur := string(marks)
		if prevFolded != "" && cur[:len(prevFolded)] != prevFolded {
			changes++
		}
		prevFolded = cur
	}
	if folded == 0 {
		t.Fatal("expected folded outputs once over the threshold")
	}
	t.Logf("boundary changes: %d of 40 steps", changes)
	if changes > 14 {
		t.Fatalf("fold boundary moved on %d of 40 steps; want stepped changes", changes)
	}
}
