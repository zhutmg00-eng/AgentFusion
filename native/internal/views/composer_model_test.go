package views

import (
	"testing"
	"time"
)

// 新对话工具条的默认模型下拉：选项与选中值来自 SettingsState；点选只上抛
// OnSelectModel，不改状态；模型未配置时不渲染。

func TestNewTaskModelSelect(t *testing.T) {
	rec := &recorder{}
	m := demoModel(StateIdle)
	m.SelectSession("")
	m.SetSettings(SettingsState{
		Model: "gpt-x",
		Models: []ModelOption{
			{ID: "gpt-x", Name: "GPT X", Source: "catalog"},
			{ID: "gpt-y", Name: "GPT Y", Source: "catalog"},
		},
	}, false)
	tt := openTester(t, m, rec.actions(), 1320, 860)
	defer tt.Close()

	if !tt.HasText("GPT X") {
		t.Fatalf("默认模型名没有显示: %q", tt.Texts())
	}
	// 会话页只读显示会话模型，新对话页才有切换下拉。
	if _, ok := tt.AccessNamed("新对话模型"); !ok {
		t.Fatal("新对话工具条缺模型下拉")
	}
	// 打开下拉选 GPT Y：只上抛 id，视图自己不改 Settings。
	if err := tt.Click("新对话模型"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(200 * time.Millisecond)
	if err := tt.Click("GPT Y"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(200 * time.Millisecond)
	if len(rec.models) != 1 || rec.models[0] != "gpt-y" {
		t.Fatalf("点选没有上抛: %v", rec.models)
	}
	if m.Settings.Get().Model != "gpt-x" {
		t.Fatalf("视图不应自己改默认模型: %q", m.Settings.Get().Model)
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("未跟踪的读取: %v", u)
	}
}

func TestNewTaskModelSelectHiddenWithoutCatalog(t *testing.T) {
	rec := &recorder{}
	m := demoModel(StateIdle)
	m.SelectSession("")
	tt := openTester(t, m, rec.actions(), 1320, 860)
	defer tt.Close()

	if _, ok := tt.AccessNamed("新对话模型"); ok {
		t.Fatal("模型目录为空时不应渲染下拉")
	}
}

func TestSessionComposerKeepsModelReadOnly(t *testing.T) {
	rec := &recorder{}
	m := demoModel(StateRunning) // 选中 s1：会话输入区
	m.SetSettings(SettingsState{
		Model:  "gpt-x",
		Models: []ModelOption{{ID: "gpt-x", Name: "GPT X"}},
	}, false)
	tt := openTester(t, m, rec.actions(), 1320, 860)
	defer tt.Close()

	// 会话模型是创建时锁定的信息，不是开关：只显示文字，没有下拉。
	if _, ok := tt.AccessNamed("新对话模型"); ok {
		t.Fatal("会话输入区不应有模型下拉")
	}
	if !tt.HasText("gpt-x") {
		t.Fatalf("会话模型名没有显示: %q", tt.Texts())
	}
}
