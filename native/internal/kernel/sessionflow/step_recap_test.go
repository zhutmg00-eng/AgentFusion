package sessionflow

import (
	"strings"
	"testing"
)

func TestStepLimitRecap(t *testing.T) {
	h := []M{
		{"role": "user", "content": []any{M{"type": "text", "text": "做复习资料"}}},
		{"role": "assistant", "content": []any{M{"type": "text", "text": "先读资料。"}, M{"type": "tool_call", "name": "read", "args": M{"path": "extract/第一章.txt"}}}},
		{"role": "tool", "isError": false},
		{"role": "assistant", "content": []any{M{"type": "tool_call", "name": "write", "args": M{"path": `D:\work\outline.py`}}, M{"type": "tool_call", "name": "powershell", "args": M{"command": "python outline.py"}}}},
		{"role": "tool", "isError": false},
		{"role": "tool", "isError": true},
	}
	got := stepLimitRecap(h, 120)
	for _, want := range []string{"120 步", "read ×1", "write ×1", "powershell ×1", "1 次出错", "outline.py", "先读资料", "继续"} {
		if !strings.Contains(got, want) {
			t.Fatalf("recap missing %q:\n%s", want, got)
		}
	}
}
