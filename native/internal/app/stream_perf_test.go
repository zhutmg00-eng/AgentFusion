package app

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"agentfusion/native/internal/client"
	"agentfusion/native/internal/state"
	"agentfusion/native/internal/views"
)

func streamController() *Controller {
	c := New(Options{})
	c.selected = "s1"
	c.model.SelectSession("s1")
	c.conn = views.ConnOnline
	c.snap.CurrentSessionID = "s1"
	c.snap.Sessions = []state.SessionSummary{{SessionID: "s1", State: "running"}}
	return c
}

var textFrame = client.Event{Data: `{"topic":"session.s1.turn_event","payload":{"type":"stream","kind":"text","turn_id":"t1","delta":"测试"}}`}

func TestStreamBatchAndSealOrdering(t *testing.T) {
	c := streamController()
	var queue []func()
	c.SetPost(func(fn func()) { queue = append(queue, fn) })
	drain := func() {
		for _, f := range queue {
			f()
		}
		queue = nil
	}
	c.handleEvent(textFrame)
	drain()
	first := c.model.Current()
	for range 50 {
		c.handleEvent(textFrame)
	}
	if len(queue) != 1 {
		t.Fatalf("pending callbacks = %d", len(queue))
	}
	drain()
	if c.model.Current() != first || c.model.Live.Peek().Text != strings.Repeat("测试", 51) {
		t.Fatal("increment lost or rebuilt detail")
	}
	c.handleEvent(textFrame)
	c.handleEvent(client.Event{Data: `{"topic":"session.s1.turn_event","payload":{"type":"text_segment","turn_id":"t1","text":"首段"}}`})
	c.handleEvent(client.Event{Data: `{"topic":"session.s1.turn_event","payload":{"type":"tool_start","turn_id":"t1","tool":"read","toolCallId":"t"}}`})
	c.handleEvent(textFrame)
	c.handleEvent(textFrame)
	drain()
	blocks := c.model.Current().Blocks
	if len(blocks) != 3 || blocks[0].Body != "首段" || blocks[1].Kind != views.KindTool || c.model.Live.Peek().Text != "测试测试" {
		t.Fatalf("wrong segment order or live text: %+v, %+v", blocks, c.model.Live.Peek())
	}
	c.handleEvent(client.Event{Data: `{"topic":"session.s2.turn_event","payload":{"type":"stream","turn_id":"t2","delta":"后台"}}`})
	if len(queue) != 0 || len(c.snap.LiveFor("s2")) != 1 {
		t.Fatal("background event leaked or dropped")
	}
	c.handleEvent(textFrame)
	c.model.SelectSession("s2")
	drain()
	if c.model.Live.Peek().Text != "测试测试" {
		t.Fatal("queued delta crossed session change")
	}
}

type delayedSessionAPI struct {
	API
	duringRequest func()
}

func (a delayedSessionAPI) Session(ctx context.Context, id string) (*client.Session, error) {
	return &client.Session{SessionID: id, Title: "旧值"}, nil
}

func (a delayedSessionAPI) SessionContext(ctx context.Context, id string) (*client.SessionContextReport, error) {
	a.duringRequest()
	return &client.SessionContextReport{}, nil
}

func TestDelayedLoadCannotOverwriteSessionCaches(t *testing.T) {
	for _, id := range []string{"s1", "s2"} {
		t.Run(id, func(t *testing.T) {
			c := streamController()
			current := slimSession(&client.Session{SessionID: "s1", Title: "新值"})
			report := &client.SessionContextReport{}
			c.sessions["s1"], c.contexts["s1"] = current, report
			api := delayedSessionAPI{duringRequest: func() {
				c.actionSelectSession(id)
				c.snap.CurrentSessionID = id
			}}
			c.loadSession(t.Context(), api, "s1")
			if c.snap.CurrentSessionID != id || c.sessions["s1"].Title != current.Title || c.contexts["s1"] != report {
				t.Fatal("stale request replaced the current session or its caches")
			}
		})
	}
}

func TestStreamStaleProjectionDoesNotReplayText(t *testing.T) {
	c := streamController()
	c.handleEvent(textFrame)
	old := c.viewStateLocked()
	c.handleEvent(textFrame)
	c.applyView(old)
	c.handleEvent(textFrame)
	if got := c.model.Live.Peek().Text; got != "测试测试测试" {
		t.Fatalf("replayed text: %q", got)
	}
}

func BenchmarkStreamHistory(b *testing.B) {
	c := streamController()
	for i := 1; i <= 1000; i++ {
		c.snap.Messages = append(c.snap.Messages, state.Message{Seq: i, Speaker: "assistant", Meta: json.RawMessage(`{"timeline":[{"type":"text","text":"已保存的历史消息"}]}`)})
	}
	c.handleEvent(textFrame)
	b.ReportAllocs()
	for b.Loop() {
		c.handleEvent(textFrame)
		// Keep the open segment bounded; measure incremental work, not growing strings.
		if len(c.snap.Live[0].Text) > 1024 {
			c.snap.Live[0].Text = "测试"
			c.pushed = "测试"
			v := c.model.Live.Peek()
			v.Text = "测试"
			c.model.Live.Set(v)
		}
	}
	if !strings.HasSuffix(c.model.Live.Peek().Text, "测试") {
		b.Fatal("missing delta")
	}
}
