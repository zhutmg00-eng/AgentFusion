package views

import (
	"testing"
	"time"
)

// Report only a mode observed over health. Reusing one About page here catches
// stale reactive reads and missing equality fields on rollback/reconnection.
func TestAboutShowsObservedSessionComputeScope(t *testing.T) {
	m := demoModel(StateReady)
	m.OpenSettings(SettingsAbout)
	tt := openTester(t, m, Actions{}, 1140, 800)
	defer tt.Close()
	const scope = "Go 负责回合决策、工具分批、审批答复判定和子任务分派校验。"
	const fallback = "仅回退会话计算：退出后用 --session-compute=node 启动。"
	for _, x := range []struct {
		mode, label             string
		showScope, showRollback bool
	}{
		{"go-session-v2", "Go（第二阶段会话决策）", false, true},
		{"go-stable-v1", "Go（四项决策）", true, true},
		{"go-pure-v1", "Go（扩展试用）", false, true},
		{"node", "Node.js", false, false},
		{"unrecognized", "未识别", false, false},
		{"", "", false, false},
	} {
		st := m.Settings.Peek()
		st.SessionCompute = x.mode
		m.SetSettings(st, false)
		tt.Advance(48 * time.Millisecond)
		if tt.HasText("会话计算") != (x.label != "") || x.label != "" && !tt.HasText(x.label) || tt.HasText(scope) != x.showScope || tt.HasText(fallback) != x.showRollback {
			t.Fatalf("mode %q: %v", x.mode, tt.Texts())
		}
	}
}
