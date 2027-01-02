package views

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"testing"
	"time"

	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
)

func makeTestBlueCirclePNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{255, 255, 255, 255})
		}
	}
	for x := w / 4; x < 3*w/4; x++ {
		img.Set(x, h/2, color.RGBA{0, 102, 255, 255})
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// TestAF01PasteSwitchSessionAndVisionChoice verifies:
// - Ctrl+V PNG attaches a preview tile in composer
// - switching to another session and returning preserves the draft image
// - text-only model opens an explicit pre-send choice dialog (cancel preserves draft, switch sends)
func TestAF01PasteSwitchSessionAndVisionChoice(t *testing.T) {
	pngBytes := makeTestBlueCirclePNG(t, 48, 36)
	var submitted []MessageSubmit

	m := demoModel(StateIdle)
	m.Settings.Set(SettingsState{
		Model: "mock/text-only",
		Models: []ModelOption{
			{ID: "mock/text-only", Name: "Text Only", Vision: false},
			{ID: "mock/vision-pro", Name: "Vision Pro", Vision: true},
		},
	})
	d1 := demoDetail("s1", "任务一", StateIdle)
	d1.Model = "mock/text-only"
	d2 := demoDetail("s2", "任务二", StateIdle)
	d2.Model = "mock/vision-pro"
	m.SetDetails(d1, d2)
	m.SetSessions([]SessionSummary{
		{ID: "s1", Title: "任务一", State: StateIdle},
		{ID: "s2", Title: "任务二", State: StateIdle},
	})
	m.SelectSession("s1")

	tt := openTester(t, m, Actions{
		OnSubmitFull: func(req MessageSubmit) { submitted = append(submitted, req) },
	}, 1320, 860)
	defer tt.Close()

	// Paste PNG via clipboard + Ctrl+V
	tt.SetClipboardData(transfer.New(transfer.NewItem(transfer.Bytes(transfer.PNG, pngBytes))))
	if err := tt.Focus("补充要求"); err != nil {
		t.Fatalf("focus composer: %v", err)
	}
	tt.Key(ui.Cmd, ui.KeyV)
	tt.Advance(50 * time.Millisecond)

	if len(m.DraftImages.Peek()) != 1 {
		t.Fatalf("expected 1 pasted draft image, got %d", len(m.DraftImages.Peek()))
	}
	if !tt.HasText("clipboard.png") {
		t.Fatalf("expected pasted image tile in UI: %v", tt.Texts())
	}

	// Switch to s2 and back to s1: image draft must remain bound to s1 only
	m.SelectSession("s2")
	tt.Advance(50 * time.Millisecond)
	if len(m.DraftImages.Peek()) != 0 {
		t.Fatalf("s2 should not inherit s1's draft image")
	}
	m.SelectSession("s1")
	tt.Advance(50 * time.Millisecond)
	if len(m.DraftImages.Peek()) != 1 {
		t.Fatalf("returning to s1 must restore its draft image")
	}

	// Write text and press send on text-only model -> explicit choice dialog appears
	m.SetDraft("请修改蓝圈位置")
	tt.Advance(50 * time.Millisecond)
	if err := tt.Click("发送"); err != nil {
		t.Fatalf("click send: %v", err)
	}
	tt.Advance(100 * time.Millisecond)
	if len(submitted) != 0 {
		t.Fatalf("text-only model must not send silently before user chooses")
	}
	if !tt.HasText("当前模型不支持图片输入") {
		t.Fatalf("expected vision choice dialog: %v", tt.Texts())
	}

	// Cancel preserves full text + image draft
	if err := tt.Click("取消（保留草稿）"); err != nil {
		t.Fatalf("click cancel: %v", err)
	}
	tt.Advance(100 * time.Millisecond)
	if m.Draft.Peek() != "请修改蓝圈位置" || len(m.DraftImages.Peek()) != 1 {
		t.Fatalf("cancel must preserve draft text and image")
	}

	// Click send again and test force-send with images ("仍附带图片发送")
	if err := tt.Click("发送"); err != nil {
		t.Fatalf("click send for force_images: %v", err)
	}
	tt.Advance(100 * time.Millisecond)
	if err := tt.Click("仍附带图片发送"); err != nil {
		t.Fatalf("click force send with images: %v", err)
	}
	tt.Advance(100 * time.Millisecond)
	if len(submitted) != 1 || submitted[0].ImagePolicy != "force_images" || len(submitted[0].Images) != 1 {
		t.Fatalf("expected force_images submission with 1 image, got %+v", submitted)
	}

	// Click send again (mock OnSubmitFull leaves draft intact) and switch to Vision Pro -> submits with Model="mock/vision-pro"
	if err := tt.Click("发送"); err != nil {
		t.Fatalf("click send again: %v", err)
	}
	tt.Advance(100 * time.Millisecond)
	if err := tt.Click("改用 Vision Pro 发送"); err != nil {
		t.Fatalf("click switch vision model: %v", err)
	}
	tt.Advance(100 * time.Millisecond)
	if len(submitted) != 2 || submitted[1].Model != "mock/vision-pro" || len(submitted[1].Images) != 1 {
		t.Fatalf("expected submission with Vision Pro + 1 image, got %+v", submitted)
	}
}

// TestAF02AtMentionDisambiguateAndCancel verifies `@newtask.go` search menu,
// directory disambiguation, Esc cancel without attaching, and selecting `#20-45`.
func TestAF02AtMentionDisambiguateAndCancel(t *testing.T) {
	m := demoModel(StateIdle)
	d := demoDetail("s1", "代码修改", StateIdle)
	d.ProjectID = "proj-1"
	m.SetDetail(d)
	m.SelectSession("s1")

	tt := openTester(t, m, Actions{
		SearchReferences: func(_ context.Context, projectID, sessionID, query string) ([]ReferenceCandidate, error) {
			return []ReferenceCandidate{
				{ID: "project:alpha/newtask.go", Kind: "project_file", Name: "newtask.go", Dir: "alpha", Path: "alpha/newtask.go", DisplayPath: "alpha/newtask.go", DuplicateName: true},
				{ID: "project:beta/newtask.go", Kind: "project_file", Name: "newtask.go", Dir: "beta", Path: "beta/newtask.go", DisplayPath: "beta/newtask.go", DuplicateName: true},
			}, nil
		},
		ResolveReference: func(_ context.Context, projectID, sessionID string, ref DraftReference) (DraftReference, error) {
			ref.LineCount = 26
			ref.TotalLines = 60
			ref.ContentHash = "hash26"
			ref.Label = ref.Path + "#20-45"
			return ref, nil
		},
	}, 1320, 860)
	defer tt.Close()

	if err := tt.Focus("补充要求"); err != nil {
		t.Fatalf("focus composer: %v", err)
	}
	// Advance 只推进 UI 虚拟时钟，搜索和解析在后台 goroutine 执行。
	// 等待结果回到主线程，再发送按键或检查草稿。
	waitFor := func(ready func() bool) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for !ready() && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
			tt.Advance(16 * time.Millisecond)
		}
	}
	menuReady := func() bool { return tt.HasText("alpha") && tt.HasText("beta") }
	// Type `@newtask.go` -> menu lists both disambiguated directories
	m.SetDraft("@newtask.go")
	waitFor(menuReady)
	if !menuReady() {
		t.Fatalf("expected both directory names in @ menu: %v", tt.Texts())
	}

	// Esc dismisses menu without attaching anything
	tt.Key(0, ui.KeyEscape)
	tt.Advance(50 * time.Millisecond)
	if len(m.DraftRefs.Peek()) != 0 {
		t.Fatalf("Esc must not attach any reference")
	}

	// Type `@newtask.go#20-45` and select second candidate (`beta/newtask.go`)
	m.SetDraft("@newtask.go#20-45")
	waitFor(menuReady)
	if !menuReady() {
		t.Fatal("missing @ menu for line range")
	}
	tt.Key(0, ui.KeyDown)
	tt.Key(0, ui.KeyEnter)
	waitFor(func() bool { return len(m.DraftRefs.Peek()) > 0 })

	refs := m.DraftRefs.Peek()
	if len(refs) != 1 || refs[0].Path != "beta/newtask.go" || refs[0].StartLine != 20 || refs[0].EndLine != 45 {
		t.Fatalf("expected resolved beta/newtask.go#20-45 ref, got %+v", refs)
	}
}

// TestAF03InspectorChangesAndIncompleteWarning verifies Inspector "改动" tab
// separates controlled edits from "归属待确认", opens diff, and never says "没有改动"
// when capture is incomplete.
func TestAF03InspectorChangesAndIncompleteWarning(t *testing.T) {
	var openedTurn, openedEntry string
	m := demoModel(StateIdle)
	d := demoDetail("s1", "改动检查", StateIdle)
	d.TurnChanges = []TurnChangeGroup{{
		TurnID:            "t1",
		CaptureStatus:     "complete",
		SummaryState:      "has_changes",
		ControlledCount:   1,
		UnattributedCount: 1,
		Entries: []TurnChangeItem{
			{ID: "chg_1", Path: "widget.go", ChangeType: "modified", Attribution: "controlled", AttributionLabel: "受控工具写入", DiffStatus: "ok", Additions: 1, Deletions: 1},
			{ID: "chg_2", Path: "shell.bin", ChangeType: "added", Attribution: "unattributed", AttributionLabel: "归属待确认", Binary: true, DiffStatus: "binary"},
		},
	}}
	m.SetDetail(d)
	m.SelectSession("s1")

	tt := openTester(t, m, Actions{
		OnOpenDiff: func(turnID, entryID string) {
			openedTurn, openedEntry = turnID, entryID
		},
	}, 1320, 860)
	defer tt.Close()

	if err := tt.Click("改动"); err != nil {
		t.Fatalf("switch to 改动 tab: %v", err)
	}
	tt.Advance(80 * time.Millisecond)
	for _, want := range []string{"本轮受控改动", "widget.go", "+1 -1", "归属待确认", "shell.bin", "二进制"} {
		if !tt.HasText(want) {
			t.Fatalf("changes tab missing %q in %v", want, tt.Texts())
		}
	}
	if err := tt.Click("查看改动 widget.go"); err != nil {
		t.Fatalf("click diff row: %v", err)
	}
	if openedTurn != "t1" || openedEntry != "chg_1" {
		t.Fatalf("expected OnOpenDiff(t1, chg_1), got (%q, %q)", openedTurn, openedEntry)
	}

	// Incomplete capture with 0 changes must NOT display "没有检测到项目文件改动"
	d2 := d.clone()
	d2.TurnChanges = []TurnChangeGroup{{
		TurnID:        "t2",
		CaptureStatus: "partial",
		SummaryState:  "incomplete",
		Warnings:      []string{"目录扫描达到上限"},
	}}
	m.SetDetail(d2)
	tt.Advance(80 * time.Millisecond)
	if !tt.HasText("改动记录不完整，请核查") || !tt.HasText("无法确认是否没有改动") {
		t.Fatalf("incomplete capture must warn explicitly: %v", tt.Texts())
	}
	if tt.HasText("本轮没有检测到项目文件改动") {
		t.Fatalf("must NEVER falsely report no changes when incomplete")
	}
}

// TestAF04GoalChecklistProgressAndRevalidate verifies header shows "Goal 2/3",
// inspector & review show criteria/reasons, and revalidate action triggers cleanly.
func TestAF04GoalChecklistProgressAndRevalidate(t *testing.T) {
	var revalidated string
	m := demoModel(StateReady)
	d := demoDetail("s1", "目标验收", StateReady)
	d.GoalMode = true
	d.GoalChecklist = &GoalChecklistView{
		ContractStatus: "agreed",
		Total:          3,
		Passed:         2,
		Blocked:        1,
		Label:          "2/3",
		Items: []GoalCriterionView{
			{ID: "c1", Description: "单元测试通过", Status: "passed", ValidEvidenceCount: 1, Evidence: []GoalEvidenceView{{ID: "e1", Kind: "test_result", Summary: "npm test 全绿"}}},
			{ID: "c2", Description: "交付说明文档", Status: "passed", ValidEvidenceCount: 1, Evidence: []GoalEvidenceView{{ID: "e2", Kind: "artifact_version", ArtifactID: "art_1", Version: 1, Title: "结果.md"}}},
			{ID: "c3", Description: "接口负责人确认", Status: "blocked", Reason: "尚未收到接口人回复"},
		},
	}
	m.SetDetail(d)
	m.SelectSession("s1")

	tt := openTester(t, m, Actions{
		OnRevalidateGoal: func(id string) { revalidated = id },
	}, 1320, 860)
	defer tt.Close()

	for _, want := range []string{"Goal 2/3", "目标验收清单", "进度 2/3", "单元测试通过", "原因：尚未收到接口人回复"} {
		if !tt.HasText(want) {
			t.Fatalf("missing expected Goal checklist text %q in %v", want, tt.Texts())
		}
	}
	if err := tt.Click("重验"); err != nil {
		t.Fatalf("click revalidate: %v", err)
	}
	if revalidated != "c1" {
		t.Fatalf("expected revalidate c1, got %q", revalidated)
	}
}
