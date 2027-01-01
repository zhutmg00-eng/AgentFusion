package views

import (
	"slices"
	"strings"

	"agentfusion/native/internal/components"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
)

// Logs are immutable once projected. Partial text updates only the last row.
type WorkerLog struct{ Parts []WorkerPart }
type WorkerPart struct {
	Kind, Text string
	Count      int
	Partial    bool
}
type workerRow struct {
	Key string
	WorkerPart
}

func workerRows(b Block) []workerRow {
	var rows []workerRow
	appendPart := func(p WorkerPart) {
		rows = append(rows, workerRow{Key: b.RunID + "/" + itoa(len(rows)), WorkerPart: p})
	}
	var output []string
	if b.Trace != nil {
		for _, p := range b.Trace.Parts {
			if p.Kind == "text_segment" {
				output = append(output, strings.TrimSpace(p.Text))
			}
			appendPart(p)
		}
	}
	if len(rows) == 0 {
		note := "这次运行没有保存过程记录。"
		if b.Status == StatusStreaming {
			note = "等待子代理输出…"
		}
		appendPart(WorkerPart{Kind: "note", Text: note})
	}
	if b.Status != StatusStreaming && b.Body != "" && strings.TrimSpace(b.Body) != strings.Join(output, "\n\n") && (len(output) == 0 || output[len(output)-1] != strings.TrimSpace(b.Body)) {
		kind := "text_segment"
		if b.Status != StatusDone {
			kind = "note"
		}
		appendPart(WorkerPart{Kind: kind, Text: b.Body})
	}
	return rows
}

// Keep the expansion outside the virtual row's lifetime, keyed by run ID.
func workerPanel(m *Model, id string, open *ui.Signal[bool], folds *foldSet, hold func()) {
	run := ui.NewMemoFunc(func() Block {
		if d := m.Detail.Get(); d != nil {
			for _, b := range d.Blocks {
				if b.Kind == KindSubagent && b.RunID == id {
					return b
				}
			}
		}
		return Block{}
	}, func(a, b Block) bool { return a.Equal(b) })
	ui.Column().Style(s.BorderWidth(1), s.BorderColor(components.StrokeColor), s.Radius(components.RadiusControl), s.Width(s.Fill), s.MinWidth(0), s.MarginTop(components.SpaceS)).Children(func() {
		parts := ui.CollapsibleBase(open)
		parts.Trigger.Label("子代理详情 "+id).Tooltip(func() string { return run.Get().Target }).Style(
			components.HRow, s.Gap(components.SpaceS), s.Padding(components.SpaceS, components.SpaceM), s.Width(s.Fill), s.MinWidth(0),
			s.Background(s.Transparent), s.BorderWidth(0), s.Hover(s.Background(components.WashColor)),
		).Children(func() {
			components.Chevron(open)
			components.BodyStrong(func() string { b := run.Get(); return b.Title + " · " + firstLine(b.Target, 48) }).Style(s.MinWidth(0), s.SingleLine(true), s.Grow(1))
			components.DynamicQuietStatus(func() string { return laneSub(run.Get(), false).Status }, func() components.Tone { return run.Get().Status.Tone() })
			components.Caption(func() string {
				b := run.Get()
				return strings.TrimSpace(b.Model + "  " + clockLabel(b.Elapsed))
			}).Style(s.SingleLine(true), s.MinWidth(0))
		})
		parts.Panel(func(panel ui.Element) {
			panel.Style(s.MinWidth(0), s.Width(s.Fill))
			components.Rule()
			rows := ui.NewMemoFunc(func() []workerRow { return workerRows(run.Get()) }, slices.Equal[[]workerRow])
			scroller := ui.ScrollView().Label("子代理执行记录 "+id).Style(s.MaxHeight(previewDialogHeight), s.MinHeight(0), s.Width(s.Fill))
			if run.Peek().Status == StatusStreaming {
				scroller.FollowEnd()
			}
			scroller.Children(func() {
				ui.Column().Style(s.Gap(components.SpaceM), s.Padding(components.SpaceM), s.Width(s.Fill), s.MinWidth(0)).Children(func() {
					ui.Show(func() bool { task := run.Get().Target; return firstLine(task, 48) != task }, func() {
						ui.Text(func() string { return "任务 · " + run.Get().Target }).Selectable().Style(components.MetaText, s.MinWidth(0))
					})
					ui.ForStore(rows, func(r workerRow) string { return r.Key + "/" + r.Kind }, func(st *ui.Store[workerRow]) {
						row := st.Peek()
						switch row.Kind {
						case "tools":
							show := folds.get("tools/" + row.Key)
							components.FoldRow(show, "工具调用 "+row.Key, func() string { return "用了 " + itoa(st.Get().Count) + " 个工具" }, hold)
							ui.Show(show, func() {
								ui.Text(func() string { return st.Get().Text }).Selectable().Style(components.MonoText, s.MinWidth(0))
							})
						case "thinking":
							ui.Column().Style(s.Gap(components.SpaceXS), s.MinWidth(0)).Children(func() {
								components.CaptionStrong(func() string {
									if st.Get().Partial {
										return "思考中…"
									}
									return "思考"
								})
								ui.Text(func() string { return st.Get().Text }).Selectable().Style(components.SmallText, s.TextColor(components.Text2Color), s.MinWidth(0))
							})
						case "text_segment":
							ui.Show(func() bool { return st.Get().Partial }, func() {
								markdown.Stream(func() string { return st.Get().Text }, func() bool { return !st.Get().Partial }, &mdOptions)
							}, func() { ui.Dynamic(func() { markdown.View(AlignNumericTables(st.Get().Text), &mdChunkOptions) }) })
						default:
							ui.Text(func() string { return st.Get().Text }).Selectable().Style(components.MetaText, s.MinWidth(0))
						}
					})
				})
			})
		})
	})
}
