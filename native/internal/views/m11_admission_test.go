package views

import (
	"github.com/egoist/mygo/ui"
	"testing"
	"time"
)

func TestM11PendingAdmissionAccessibility(t *testing.T) {
	m := NewModel()
	m.SetConn(ConnOnline)
	m.SetModelReady(true)
	var clicked []string
	tt := openTester(t, m, Actions{OnCancelAdmission: func(key string) { clicked = append(clicked, key) }}, 1320, 860)
	defer tt.Close()
	for _, key := range []string{"first", "second"} {
		m.AdmissionTarget.Set("")
		m.AdmissionAttempt.Set(key)
		tt.Advance(70 * time.Millisecond)
		if _, ok := tt.AccessByRole(ui.RoleButton, "取消本次提交"); !ok {
			t.Fatal("missing actionable pending control")
		}
		if _, ok := tt.AccessByRole(ui.RoleButton, "停止本轮"); ok {
			t.Fatal("pending submission is not a running turn")
		}
		if e := tt.Click("取消本次提交"); e != nil || len(clicked) == 0 || clicked[len(clicked)-1] != key {
			t.Fatalf("wrong target: %v %v", e, clicked)
		}
	}
	m.AdmissionTarget.Set("other")
	tt.Advance(70 * time.Millisecond)
	if _, ok := tt.AccessByRole(ui.RoleButton, "取消本次提交"); ok {
		t.Fatal("cross-session cancel exposed")
	}
}
