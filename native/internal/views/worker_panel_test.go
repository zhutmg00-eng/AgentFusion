package views

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

func TestWorkerPanelTracksRunAndComposerSteers(t *testing.T) {
	m := missionModel(3)
	d := missionDetail(3)
	d.Approvals = nil
	for i, b := range d.Blocks {
		if b.RunID == "sa1" {
			d.Blocks[i].Trace = &WorkerLog{Parts: []WorkerPart{
				{Kind: "thinking", Text: "先确认连接配置从哪里读取，再检查密钥是否会出现在日志里。"},
				{Kind: "tools", Count: 2, Text: "1. read\n{\"path\":\"provider_catalog.go\"}\n成功 · 12 ms\n读取 124 行\n\n2. search\n{\"pattern\":\"connectionSection\"}"},
				{Kind: "text_segment", Text: "正在核对 \x60connectionSection()\x60 的输入和保存逻辑。", Partial: true},
			}}
		}
	}
	m.SetDetail(d)
	var submits []string
	tt := openTester(t, m, Actions{OnSubmit: func(text, md string) { submits = append(submits, text) }}, 1320, 860)
	defer tt.Close()
	tt.Advance(time.Second)
	if err := tt.Focus("补充要求"); err != nil {
		t.Fatal(err)
	}
	tt.Type("只检查连接设置")
	tt.Advance(time.Second)
	tt.Key(0, ui.KeyEnter)
	if err := tt.Click("插话"); err != nil {
		t.Fatal(err)
	}
	if len(submits) != 2 || submits[0] != "只检查连接设置" || submits[1] != submits[0] {
		t.Fatalf("steer %v", submits)
	}
	writeShot(t, tt, "worker-live.png")
	if err := tt.Click("子代理 worker"); err != nil {
		t.Fatal(err)
	}
	writeShot(t, tt, "worker-detail.png")
	if !tt.HasText("先确认连接配置") || !tt.HasText("用了 2 个工具") || !tt.HasText("正在核对") {
		t.Fatalf("missing detail %v", tt.Texts())
	}
	if err := tt.Click("工具调用 sa1/1"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	if !tt.HasText("读取 124 行") {
		t.Fatal("missing tool detail")
	}
	updated := *d
	updated.Blocks = append([]Block(nil), d.Blocks...)
	for i, b := range updated.Blocks {
		if b.RunID == "sa1" {
			trace := &WorkerLog{Parts: append([]WorkerPart(nil), b.Trace.Parts...)}
			trace.Parts[2].Text += "已检查新内容。"
			updated.Blocks[i].Trace = trace
		}
	}
	m.SetDetail(&updated)
	tt.Advance(2 * time.Second)
	if !tt.HasText("已检查新内容") || !tt.HasText("读取 124 行") {
		t.Fatalf("stream or expansion lost %v", tt.Texts())
	}
	next := missionDetail(3)
	next.Approvals = nil
	next.State = StateStopped
	for i, b := range next.Blocks {
		if b.Kind == KindSubagent {
			next.Blocks[i].ID = "history-" + b.ID
			next.Blocks[i].Status = StatusStopped
			next.Blocks[i].Body = "已手动停止"
			next.Blocks[i].Trace = &WorkerLog{Parts: []WorkerPart{{Kind: "thinking", Text: "记录 " + b.RunID}}}
		}
	}
	m.SetDetail(next)
	tt.Advance(time.Second)
	if !tt.HasText("记录 sa1") || tt.HasText("记录 sa2") {
		t.Fatal("lost selected run")
	}
	if err := tt.Click("子代理详情 sa1"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	if !tt.HasText("3 个已停止") || tt.HasText("0/3 已返回") {
		t.Fatal("missing stop confirmation")
	}
}
