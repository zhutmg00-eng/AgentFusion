package views

import (
	"context"
	"image"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/components"
)

// openArtifactsPage 挂起一个独立产物页视图（不接工作台导航，Wave 2 才接线）。
func openArtifactsPage(t *testing.T, m *ArtifactsModel, a ArtifactsActions, w, h float32) *ui.Tester {
	t.Helper()
	return ui.NewTester(func() {
		components.ApplyFluent(ui.Current(), false)
		ArtifactsPage(m, a)()
	}, w, h)
}

func openArtifactsProjectPage(t *testing.T, m *ArtifactsModel, a ArtifactsActions, w, h float32) *ui.Tester {
	t.Helper()
	return ui.NewTester(func() {
		components.ApplyFluent(ui.Current(), false)
		ArtifactsProjectPage(m, a)()
	}, w, h)
}

func tinyBitmap() *ui.Bitmap {
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	for y := 0; y < 4; y++ {
		for x := 0; x < 4; x++ {
			img.Set(x, y, image.Rect(0, 0, 1, 1).At(0, 0))
		}
	}
	return ui.NewBitmap(img)
}

// TestArtifactsHomeEmpty：全局为空时只有一句说明与「返回对话」，
// 不出现空项目卡、样例成果或虚构封面（02/01）。
func TestArtifactsHomeEmpty(t *testing.T) {
	m := NewArtifactsModel()
	backs := 0
	tt := openArtifactsPage(t, m, ArtifactsActions{OnBack: func() { backs++ }}, 1000, 640)
	defer tt.Close()
	tt.Advance(50 * time.Millisecond)

	for _, want := range []string{"交付的文件会按项目出现在这里", "返回对话"} {
		if !tt.HasText(want) {
			t.Errorf("空态缺 %q: %q", want, tt.Texts())
		}
	}
	if tt.HasText("份成果") {
		t.Error("空态不应出现项目分组")
	}
	if err := tt.Click("返回对话"); err != nil {
		t.Fatal(err)
	}
	if backs != 1 {
		t.Errorf("返回对话点击后应回调一次，得到 %d", backs)
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("未跟踪的读取: %v", u)
	}
}

// TestArtifactsHomeGroups：按项目分组，每组项目名 + 灰字总数 + 图库卡片；卡片点击打开预览，
// 「查看全部」进入项目页；回落成果显示「（上一版）」。
// ui-polish-2 改写：首页从紧凑横行改为图库卡片，元信息按「类别 · 时间 · 版本」排列（项目已在
// 分组标题里，省掉），来源会话移到卡片提示里，计数改为「N 份」，所以断言的文案随之更新。
func TestArtifactsHomeGroups(t *testing.T) {
	m := NewArtifactsModel()
	m.SetGroups([]ArtifactGroup{
		{
			ProjectID: "p1", ProjectName: "产品研发", Total: 5,
			Latest: []ArtifactItem{
				{ID: "a1", Title: "通知设计说明.md", Type: "text", Version: 3, DeliveredAt: "昨天", SessionTitle: "整理通知"},
				{ID: "a2", Title: "指标.xlsx", Type: "table", Version: 1, DeliveredAt: "3 天前", SessionTitle: "指标核对"},
				{ID: "a3", Title: "发布截图.png", Type: "image", Version: 2, DeliveredAt: "上周", SessionTitle: "发布准备"},
			},
		},
		{
			ProjectID: "p2", ProjectName: "文档站点", Total: 1,
			Latest: []ArtifactItem{
				{ID: "a4", Title: "站点报告.md", Type: "text", Version: 2, Fallback: true, DeliveredAt: "上周", SessionTitle: "站点整理"},
			},
		},
	})

	var openedProject, openedArtifact string
	tt := openArtifactsPage(t, m, ArtifactsActions{
		OnOpenProject:  func(id string) { openedProject = id },
		OnOpenArtifact: func(id string) { openedArtifact = id },
	}, 1000, 640)
	defer tt.Close()
	tt.Advance(50 * time.Millisecond)

	for _, want := range []string{
		"产品研发", "文档站点", "5 份", "1 份", "共 6 份 · 2 个项目",
		"通知设计说明.md", "指标.xlsx", "发布截图.png", "站点报告.md",
		"文档 · 昨天 · v3", "表格 · 3 天前 · v1", "文档 · 上周 · v2（上一版）",
	} {
		if !tt.HasText(want) {
			t.Errorf("首页缺 %q: %q", want, tt.Texts())
		}
	}

	// 紧凑横行点击 → 打开预览。
	if err := tt.Click("通知设计说明.md"); err != nil {
		t.Fatal(err)
	}
	if openedArtifact != "a1" {
		t.Errorf("点击行应打开 a1，得到 %q", openedArtifact)
	}
	// 查看全部 → 项目页。
	if err := tt.Click("查看全部"); err != nil {
		t.Fatal(err)
	}
	if openedProject != "p1" && openedProject != "p2" {
		t.Errorf("查看全部应带项目 ID，得到 %q", openedProject)
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("未跟踪的读取: %v", u)
	}
}

// TestArtifactsHomeNoFakeCover：只有真实位图才画缩略图；没有位图的行就是
// 一枚文件图标（结构上 nil Thumb 不渲染 Image，这里验证两种行都能正常出列）。
func TestArtifactsHomeNoFakeCover(t *testing.T) {
	m := NewArtifactsModel()
	m.SetGroups([]ArtifactGroup{{
		ProjectID: "p1", ProjectName: "产品研发", Total: 2,
		Latest: []ArtifactItem{
			{ID: "a1", Title: "发布截图.png", Type: "image", Version: 1, Thumb: tinyBitmap()},
			{ID: "a2", Title: "无图报告.md", Type: "text", Version: 1},
		},
	}})
	clicked := 0
	tt := openArtifactsPage(t, m, ArtifactsActions{OnOpenArtifact: func(string) { clicked++ }}, 1000, 640)
	defer tt.Close()
	tt.Advance(50 * time.Millisecond)

	for _, want := range []string{"发布截图.png", "无图报告.md"} {
		if !tt.HasText(want) {
			t.Errorf("缩略行缺 %q: %q", want, tt.Texts())
		}
	}
	if err := tt.Click("发布截图.png"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("无图报告.md"); err != nil {
		t.Fatal(err)
	}
	if clicked != 2 {
		t.Errorf("两行都应可点开预览，得到 %d", clicked)
	}
}

// TestArtifactsProjectPageFilter：项目页列出全部成果；名称筛选本地过滤
// （零模型调用），无结果时提供「清除筛选」；行尾「移除」回调。
func TestArtifactsProjectPageFilter(t *testing.T) {
	m := NewArtifactsModel()
	items := make([]ArtifactItem, 0, 6)
	for i := 1; i <= 5; i++ {
		items = append(items, ArtifactItem{
			ID: "r" + itoa(i), Title: "报告" + itoa(i) + ".md", Type: "text",
			Version: 1, DeliveredAt: "昨天", SessionTitle: "整理",
		})
	}
	items = append(items, ArtifactItem{ID: "r6", Title: "指标.xlsx", Type: "table", Version: 1})
	m.SetProject(&ArtifactProject{ProjectID: "p1", ProjectName: "产品研发", Total: 6, Items: items})

	var removed string
	tt := openArtifactsProjectPage(t, m, ArtifactsActions{OnRemove: func(id string) { removed = id }}, 1000, 640)
	defer tt.Close()
	tt.Advance(50 * time.Millisecond)

	for _, want := range []string{"产品研发", "报告1.md", "报告5.md", "指标.xlsx", "移除"} {
		if !tt.HasText(want) {
			t.Errorf("项目页缺 %q: %q", want, tt.Texts())
		}
	}

	// 本地名称筛选：只留匹配行。
	m.Filter.Set("报告3")
	tt.Advance(50 * time.Millisecond)
	if tt.HasText("报告1.md") || tt.HasText("指标.xlsx") {
		t.Errorf("筛选后不应显示不匹配行: %q", tt.Texts())
	}
	if !tt.HasText("报告3.md") {
		t.Errorf("筛选后应保留匹配行: %q", tt.Texts())
	}

	// 无结果 → 「清除筛选」恢复全部。
	m.Filter.Set("不存在的关键词")
	tt.Advance(50 * time.Millisecond)
	for _, want := range []string{"没有匹配的成果", "清除筛选"} {
		if !tt.HasText(want) {
			t.Errorf("无结果态缺 %q: %q", want, tt.Texts())
		}
	}
	if err := tt.Click("清除筛选"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(50 * time.Millisecond)
	if !tt.HasText("报告1.md") || !tt.HasText("指标.xlsx") {
		t.Errorf("清除筛选后应恢复全部: %q", tt.Texts())
	}

	// 移除回调。
	if err := tt.Click("移除"); err != nil {
		t.Fatal(err)
	}
	if removed != "" || !tt.HasText("会话文件和历史版本会保留") {
		t.Fatal("缺少移除确认")
	}
	tt.Key(0, ui.KeyEscape)
	tt.Advance(time.Second)
	if removed != "" {
		t.Fatal("取消后仍移除")
	}
	if err := tt.Click("移除"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	if err := tt.Click("确认移除"); err != nil {
		t.Fatal(err)
	}
	if removed == "" {
		t.Error("移除应带回成果 ID")
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("未跟踪的读取: %v", u)
	}
}

// TestPreviewDialogVersionAndSourceSession：预览对话框标题旁显示版本，
// 提供「来源会话」入口（02/03 步骤 1–2）；点击回到来源会话。
func TestPreviewDialogVersionAndSourceSession(t *testing.T) {
	m := demoModel(StateReady)
	selected := ""
	a := Actions{
		LoadPreview: func(ctx context.Context, sessionID, fileID string) Preview {
			return Preview{Text: "## 发布清单\n1. 核对版本号", Version: "v2", SessionTitle: "整理发布清单"}
		},
		OnSelectSession: func(id string) { selected = id },
	}
	tt := openTester(t, m, a, 1320, 860)
	defer tt.Close()
	tt.Advance(100 * time.Millisecond)

	if err := tt.Click("发布清单.md"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(200 * time.Millisecond)
	// LoadPreview 在 MyGo 的异步任务里跑（真实 goroutine），虚拟时钟推进不等它；整套测试负载高时
	// 200 ms 虚拟时间内可能还没回来（ui-polish-2 观察到的偶发失败）。让出调度再推进，直到结果到达。
	for i := 0; i < 500 && !tt.HasText("版本 v2"); i++ {
		runtime.Gosched()
		tt.Advance(10 * time.Millisecond)
	}
	for _, want := range []string{"文件预览", "发布清单.md", "版本 v2", "来源会话", "发布清单"} {
		if !tt.HasText(want) {
			t.Errorf("预览缺 %q: %q", want, tt.Texts())
		}
	}
	if err := tt.Click("来源会话"); err != nil {
		t.Fatal(err)
	}
	if selected != "s1" {
		t.Errorf("来源会话应回到 s1，得到 %q", selected)
	}
	tt.Advance(100 * time.Millisecond)
	if tt.HasText("文件预览") {
		t.Error("跳转来源会话后预览应关闭")
	}
}

// TestArtifactsNavRegistration：左栏有「产物」入口；点击切到产物首页（标题栏显示「产物」），
// 空态「返回对话」回到对话；再点任务行也回到对话（入口与 Lane C 的结构共存，不覆盖）。
func TestArtifactsNavRegistration(t *testing.T) {
	m := demoModel(StateReady)
	a := Actions{OnSelectSession: func(string) {}}
	m.Artifacts.SetGroups(nil)
	tt := openTester(t, m, a, 1320, 860)
	defer tt.Close()
	tt.Advance(100 * time.Millisecond)

	if !tt.HasText("产物") || !tt.HasText("新对话") || !tt.HasText("审阅队列") {
		t.Fatalf("左栏入口缺 产物/新对话/审阅队列: %q", tt.Texts())
	}
	if err := tt.Click("产物"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(100 * time.Millisecond)
	if !m.ArtifactsOpen() {
		t.Fatal("点击「产物」应切到产物页")
	}
	for _, want := range []string{"产物", "交付的文件会按项目出现在这里", "返回对话"} {
		if !tt.HasText(want) {
			t.Errorf("产物首页缺 %q: %q", want, tt.Texts())
		}
	}
	if err := tt.Click("返回对话"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(100 * time.Millisecond)
	if m.ArtifactsOpen() {
		t.Fatal("返回对话应关闭产物页")
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("未跟踪的读取: %v", u)
	}
}

// TestRecapCardRenders：mock 回顾数据直接渲染：三区块、stale 标记、「填入下一步」只预填输入框；
// 已有草稿时提供追加或取消；收起后切回同一会话不再展开。
func TestRecapCardRenders(t *testing.T) {
	m := demoModel(StateIdle)
	jumped := 0
	a := Actions{OnRecapJump: func(seq int) { jumped = seq }}
	r := &Recap{ID: "r1", Stale: true, NextStepDraft: "补充重连场景", Sections: [3][]RecapItem{
		RecapDone:    {{Text: "完成发布清单", Ref: 3, ArtifactID: "a1", ArtifactName: "发布清单.md"}},
		RecapPending: {{Text: "两项需要复测"}},
		RecapNext:    {{Text: "补充重连场景", User: true}},
	}}
	m.SetRecap(r)
	tt := openTester(t, m, a, 1320, 860)
	defer tt.Close()
	tt.Advance(100 * time.Millisecond)
	for _, want := range []string{"上次整理", "截至上次整理", "已完成", "完成发布清单", "待确认", "两项需要复测", "上次做到哪了", "下一步", "查看依据", "补充重连场景", "发布清单.md"} {
		if !tt.HasText(want) {
			t.Errorf("回顾卡缺 %q: %q", want, tt.Texts())
		}
	}
	if err := tt.Click("完成发布清单"); err != nil {
		t.Fatal(err)
	}
	if jumped != 3 {
		t.Errorf("点击依据应定位到 seq 3，得到 %d", jumped)
	}
	if err := tt.Click("填入下一步"); err != nil {
		t.Fatal(err)
	}
	if m.TrimmedDraft() != "补充重连场景" {
		t.Fatalf("填入下一步应只预填输入框，得到 %q", m.TrimmedDraft())
	}
	// 已有草稿：再次填入提供追加 / 取消，不覆盖。
	m.Draft.Set("我已写了一半")
	// 回顾可见需要至少一个区块（Visible 的规则）；只带 NextStepDraft 的回顾不展示。
	m.SetRecap(&Recap{ID: "r2", NextStepDraft: "再跑一次", Sections: [3][]RecapItem{RecapNext: {{Text: "再跑一次", User: true}}}})
	tt.Advance(100 * time.Millisecond)
	for _, want := range []string{"输入框已有内容", "追加", "取消"} {
		if !tt.HasText(want) {
			t.Errorf("已有草稿时缺 %q: %q", want, tt.Texts())
		}
	}
	if err := tt.Click("追加"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(m.Draft.Peek(), "我已写了一半") || !strings.Contains(m.Draft.Peek(), "再跑一次") {
		t.Fatalf("追加应保留原草稿: %q", m.Draft.Peek())
	}
	// fallback="last_reply"：只提供「查看上次回复」。
	m.SetRecap(&Recap{ID: "r3", Fallback: "last_reply"})
	tt.Advance(100 * time.Millisecond)
	if !tt.HasText("查看上次回复") || tt.HasText("上次整理") {
		t.Errorf("fallback 回顾应只有「查看上次回复」: %q", tt.Texts())
	}
	// 收起后切回同一会话不重复展开。
	m.SetRecap(r)
	tt.Advance(100 * time.Millisecond)
	if err := tt.Click("收起"); err != nil {
		t.Fatal(err)
	}
	m.SetRecap(r)
	tt.Advance(50 * time.Millisecond)
	if tt.HasText("上次整理") {
		t.Error("已收起的回顾不应再次展开")
	}
}

// TestReadOnlyEchoAndProjectUnavailable：既有只读会话回显只读标记；项目目录不可用是非阻塞横幅，可收起。
func TestReadOnlyEchoAndProjectUnavailable(t *testing.T) {
	m := demoModel(StateIdle)
	d := demoDetail("s1", titleFirst, StateIdle)
	d.ReadOnly = "session"
	d.ProjectUnavailable = `D:\missing\project`
	m.SetDetail(d)
	tt := openTester(t, m, Actions{}, 1320, 860)
	defer tt.Close()
	tt.Advance(100 * time.Millisecond)
	for _, want := range []string{"会话只读", "项目目录不可用", "知道了"} {
		if !tt.HasText(want) {
			t.Errorf("缺 %q: %q", want, tt.Texts())
		}
	}
	if err := tt.Click("知道了"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(100 * time.Millisecond)
	if tt.HasText("项目目录不可用") {
		t.Error("收起后横幅不应再显示")
	}
}
