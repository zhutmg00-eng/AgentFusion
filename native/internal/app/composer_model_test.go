package app

import (
	"net/http"
	"strings"
	"testing"
)

// 新对话工具条的模型下拉（W2 补齐）：启动时拉取默认模型与目录；
// 从工具条切换（设置未打开）成功更新默认值，失败落中栏反馈条。

func TestStartupLoadsDefaultModelAndCatalog(t *testing.T) {
	f := newFake(t)
	l := &fakeLauncher{}
	c := newController(t, f, l)
	c.Start()
	waitFor(t, "进入工作台", func() bool { return c.Phase() == PhaseWorkbench })

	waitFor(t, "设置与模型目录就位", func() bool {
		st := c.Model().Settings.Get()
		return st.Model == "gpt-x" && len(st.Models) == 2 && st.GatewayOK
	})
	st := c.Model().Settings.Get()
	if st.Models[0].Name != "GPT X" {
		t.Fatalf("模型目录 = %+v", st.Models)
	}
}

func TestComposerModelSwitchUpdatesDefault(t *testing.T) {
	f := newFake(t)
	l := &fakeLauncher{}
	c := newController(t, f, l)
	c.Start()
	waitFor(t, "进入工作台", func() bool { return c.Phase() == PhaseWorkbench })
	waitFor(t, "模型目录就位", func() bool { return len(c.Model().Settings.Get().Models) == 2 })

	// 设置未打开：模拟工具条下拉的切换。
	c.Actions().OnSelectModel("gpt-y")

	waitFor(t, "发出更新默认模型请求", func() bool {
		return len(f.requestsWith("/api/settings", http.MethodPut)) == 1
	})
	req := f.requestsWith("/api/settings", http.MethodPut)[0]
	if !strings.Contains(req.Body, `"model":"gpt-y"`) {
		t.Fatalf("请求体 = %s", req.Body)
	}
	waitFor(t, "默认模型换到 gpt-y", func() bool {
		return c.Model().Settings.Get().Model == "gpt-y"
	})
	// 成功不打横幅：下拉标签自己会换。
	if msg := c.Model().WorkbenchNotice.Get(); msg != "" {
		t.Fatalf("成功不应留横幅: %q", msg)
	}
	if msg := c.Model().WorkbenchError.Get(); msg != "" {
		t.Fatalf("成功不应有失败横幅: %q", msg)
	}
}

func TestComposerModelSwitchFailureShowsWorkbenchBanner(t *testing.T) {
	f := newFake(t)
	f.mu.Lock()
	f.failSettingsPUT = "该模型不在账号返回的列表中，请先通过推理验证再设为默认。"
	f.mu.Unlock()
	l := &fakeLauncher{}
	c := newController(t, f, l)
	c.Start()
	waitFor(t, "进入工作台", func() bool { return c.Phase() == PhaseWorkbench })

	c.Actions().OnSelectModel("gpt-z")

	waitFor(t, "失败反馈出现在中栏反馈条", func() bool {
		return strings.Contains(c.Model().WorkbenchError.Get(), "切换模型失败")
	})
	msg := c.Model().WorkbenchError.Get()
	if !strings.Contains(msg, "请先通过推理验证") {
		t.Fatalf("反馈 = %q", msg)
	}
	// 默认值没被换掉，横幅之外没有谎报。
	if c.Model().Settings.Get().Model != "gpt-x" {
		t.Fatalf("失败后默认模型不应变化: %q", c.Model().Settings.Get().Model)
	}
}
