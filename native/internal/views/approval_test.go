package views

import (
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

func approvalModel(aps ...Approval) *Model {
	m := demoModel(StateRunning)
	d := demoDetail("s1", titleFirst, StateRunning)
	d.Approvals = aps
	m.SetDetail(d)
	return m
}

// TestApprovalBarOrderAndInlineConfirm：按钮顺序、行内永久确认（取消不放行、确认不默认聚焦）、
// 前台接管只给单次。
func TestApprovalBarOrderAndInlineConfirm(t *testing.T) {
	rec := &recorder{}
	m := approvalModel(Approval{ID: "a1", Source: "worker", Tool: "写入项目文件", Target: "settings.go", Reason: "新增视图"})
	tt := openTester(t, m, rec.actions(), 1320, 860)
	defer tt.Close()
	tt.Advance(300 * time.Millisecond)

	if !tt.HasText("需要审批 · 写入项目文件") {
		t.Fatalf("审批标题缺失: %q", tt.Texts())
	}
	// 顺序：拒绝 / 本会话允许 / 永久允许… / 允许一次。
	want := []string{"拒绝", "本会话允许", "永久允许…", "允许一次"}
	var xs []float32
	for _, name := range want {
		n, ok := tt.AccessByRole(ui.RoleButton, name)
		if !ok {
			t.Fatalf("缺少按钮 %q", name)
		}
		xs = append(xs, n.Bounds.X)
	}
	if !slices.IsSorted(xs) {
		t.Errorf("按钮顺序不对: %v", xs)
	}

	// 永久：先出行内确认，不上抛；取消不放行。
	if err := tt.Click("永久允许…"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(300 * time.Millisecond)
	if len(rec.approvals) != 0 || !tt.HasText("确认永久允许") {
		t.Fatalf("永久应先行内确认: %v %q", rec.approvals, tt.Texts())
	}
	if n, ok := tt.AccessByRole(ui.RoleButton, "确认永久允许"); !ok || n.Focused {
		t.Errorf("确认按钮应存在且不默认聚焦: ok=%v focused=%v", ok, n.Focused)
	}
	if _, ok := tt.AccessByRole(ui.RoleButton, "允许一次"); ok {
		t.Error("确认期间普通操作行应收起")
	}
	if err := tt.Click("取消"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(300 * time.Millisecond)
	if len(rec.approvals) != 0 || m.ApprovalAlwaysConfirm.Peek() != nil {
		t.Fatalf("取消不应放行: %v", rec.approvals)
	}
	if !tt.HasText("允许一次") {
		t.Error("取消后应回到普通操作行")
	}
	if err := tt.Click("永久允许…"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(300 * time.Millisecond)
	if err := tt.Click("确认永久允许"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(rec.approvals, []string{"a1:always"}) {
		t.Fatalf("确认后应上抛 always: %v", rec.approvals)
	}
	// 只上抛：请求仍在（等服务端确认后由控制器换快照）。
	tt.Advance(300 * time.Millisecond)
	if !tt.HasText("需要审批") {
		t.Error("视图不应自己移除审批")
	}

	// 前台接管：只有拒绝与单次。
	d := m.Current()
	d2 := *d
	d2.Approvals = []Approval{{ID: "a2", Tool: "前台接管", OnceOnly: true}}
	m.SetDetail(&d2)
	tt.Advance(400 * time.Millisecond)
	for _, name := range []string{"本会话允许", "永久允许…"} {
		if _, ok := tt.AccessByRole(ui.RoleButton, name); ok {
			t.Errorf("OnceOnly 不应有 %q", name)
		}
	}
	if err := tt.Click("拒绝"); err != nil {
		t.Fatal(err)
	}
	if rec.approvals[len(rec.approvals)-1] != "a2:deny" {
		t.Errorf("拒绝没有上抛: %v", rec.approvals)
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("未跟踪的读取: %v", u)
	}
}

// TestApprovalBarPaging：多条请求 1/N 翻页，请求被移除时下标自动夹紧。
func TestApprovalBarPaging(t *testing.T) {
	rec := &recorder{}
	m := approvalModel(
		Approval{ID: "a1", Tool: "写入项目文件"},
		Approval{ID: "a2", Tool: "运行命令"},
		Approval{ID: "a3", Tool: "联网"},
	)
	tt := openTester(t, m, rec.actions(), 1320, 860)
	defer tt.Close()
	tt.Advance(300 * time.Millisecond)
	if !tt.HasText("1 / 3") || !tt.HasText("需要审批 · 写入项目文件") {
		t.Fatalf("应显示第 1 / 3 条: %q", tt.Texts())
	}
	if n, ok := tt.AccessByRole(ui.RoleButton, "上一条审批"); !ok || !n.Disabled {
		t.Error("第一页时「上一条」应禁用")
	}
	if err := tt.Click("下一条审批"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(400 * time.Millisecond)
	if !tt.HasText("2 / 3") || !tt.HasText("需要审批 · 运行命令") {
		t.Fatalf("翻到第 2 条: %q", tt.Texts())
	}
	if err := tt.Click("允许一次"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(rec.approvals, []string{"a2:once"}) {
		t.Fatalf("应裁决当前页: %v", rec.approvals)
	}
	// 服务端移除 a2、a3 后只剩一条：下标夹紧，翻页器消失。
	d := *m.Current()
	d.Approvals = []Approval{{ID: "a1", Tool: "写入项目文件"}}
	m.SetDetail(&d)
	tt.Advance(400 * time.Millisecond)
	if tt.HasText("/ 3") || tt.HasText("1 / 1") {
		t.Errorf("只剩一条时不显示翻页: %q", tt.Texts())
	}
	if !tt.HasText("需要审批 · 写入项目文件") {
		t.Errorf("应落到仍存在的请求: %q", tt.Texts())
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("未跟踪的读取: %v", u)
	}
}
