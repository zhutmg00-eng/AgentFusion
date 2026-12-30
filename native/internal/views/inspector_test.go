package views

import (
	"testing"
	"time"
)

// TestInspectorCardsEmpty：没有数据时每张卡写「暂无数据」，不显示 0。
func TestInspectorCardsEmpty(t *testing.T) {
	m := demoModel(StateRunning)
	d := demoDetail("s1", titleFirst, StateRunning)
	d.Inputs, d.Deliverables, d.Usage, d.Mode = nil, nil, ContextUsage{}, ""
	m.SetDetail(d)
	tt := openTester(t, m, Actions{}, 1320, 860)
	defer tt.Close()

	for _, want := range []string{"交付物", "输入资料", "暂无数据"} {
		if !tt.HasText(want) {
			t.Errorf("文件页缺 %q: %q", want, tt.Texts())
		}
	}
	if err := tt.Click("上下文"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(100 * time.Millisecond)
	for _, want := range []string{"上下文水位与用量", "任务信息", "暂无数据", "产品研发"} {
		if !tt.HasText(want) {
			t.Errorf("上下文页缺 %q: %q", want, tt.Texts())
		}
	}
	if tt.HasText("0 tokens") || tt.HasText("上下文占用 · 0%") {
		t.Error("没有数据不应显示 0")
	}

	// 有数据：总量 + 主/子代理分账。
	m.SetDetail(demoDetail("s1", titleFirst, StateRunning))
	tt.Advance(300 * time.Millisecond)
	for _, want := range []string{"上下文占用 · 24%", "22,528 tokens", "8,192 tokens", "分账"} {
		if !tt.HasText(want) {
			t.Errorf("用量卡缺 %q: %q", want, tt.Texts())
		}
	}
}
