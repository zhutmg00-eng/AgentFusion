package app

import (
	"testing"

	"agentfusion/native/internal/views"
)

// TestEffortChangeCallsHook：切换思考强度会通知入口（cmd 用来写偏好），
// 没有钩子时不崩。
func TestEffortChangeCallsHook(t *testing.T) {
	f := newFake(t)
	l := &fakeLauncher{}
	c := newController(t, f, l)
	var got []views.Effort
	c.opts.OnEffortChange = func(e views.Effort) { got = append(got, e) }
	c.Actions().OnChangeEffort(views.EffortHigh)
	c.Actions().OnChangeEffort(views.EffortLow)
	if len(got) != 2 || got[0] != views.EffortHigh || got[1] != views.EffortLow {
		t.Fatalf("hook = %v", got)
	}
	// 没有钩子时不应 panic。
	c.opts.OnEffortChange = nil
	c.Actions().OnChangeEffort(views.EffortMedium)
}

// TestRootThemePrefsHooks：初始明暗来自 InitialDark，点击「切换主题」后
// OnThemeChange 收到切换后的状态（cmd 用来写偏好）。
func TestRootThemePrefsHooks(t *testing.T) {
	f := newFake(t)
	l := &fakeLauncher{}
	c := newController(t, f, l)
	var changes []bool
	tt := openRoot(t, RootOptions{
		DataRoot:      `D:\AgentFusion`,
		Controller:    c,
		InitialDark:   func() bool { return true },
		OnThemeChange: func(dark bool) { changes = append(changes, dark) },
	})
	defer tt.Close()
	pump(t, tt, "工作台出现", func() bool { return tt.HasText("切换主题") })
	if err := tt.Click("切换主题"); err != nil {
		t.Fatalf("Click: %v", err)
	}
	if len(changes) != 1 || changes[0] != false {
		t.Fatalf("OnThemeChange = %v, want [false]", changes)
	}
	if err := tt.Click("切换主题"); err != nil {
		t.Fatalf("Click 2: %v", err)
	}
	if len(changes) != 2 || changes[1] != true {
		t.Fatalf("OnThemeChange = %v, want [false true]", changes)
	}
}
