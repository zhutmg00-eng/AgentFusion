package app

import (
	"net/http"
	"strings"
	"testing"

	"agentfusion/native/internal/views"
)

func TestCreateTaskOmitsBrowserSetting(t *testing.T) {
	f := newFake(t)
	l := &fakeLauncher{}
	c := newController(t, f, l)
	c.Start()
	waitFor(t, "进入工作台", func() bool { return c.Phase() == PhaseWorkbench })

	c.Actions().OnCreateTask(views.NewTaskSubmit{Prompt: "不需要浏览器的任务"})

	waitFor(t, "发出创建请求", func() bool {
		return len(f.requestsWith("/api/sessions", http.MethodPost)) == 1
	})
	if strings.Contains(f.requestsWith("/api/sessions", http.MethodPost)[0].Body, "allow_browser") {
		t.Fatal("默认提交不应带 allow_browser（由服务端按需挂载）")
	}
}
