package app

import (
	"testing"

	"agentfusion/native/internal/client"
	"agentfusion/native/internal/views"
)

// TestPerStepThinkingSealAndActivityFlow 验证：
//  1. 跨步调用工具时，上一步的思考封口成独立已完成块（不与下一步混成一大坨）；
//  2. tool_start 的安全 target 直接体现在工具块的 Target 字段上；
//  3. session.<id>.activity 实时更新 Model.LiveActivity，且 turn_completed 后清零。
func TestPerStepThinkingSealAndActivityFlow(t *testing.T) {
	c := streamController()
	var queue []func()
	c.SetPost(func(fn func()) { queue = append(queue, fn) })
	drain := func() {
		for _, f := range queue {
			f()
		}
		queue = nil
	}

	// Step 1 思考 + 活动帧
	c.handleEvent(client.Event{Data: `{"topic":"session.s1.activity","payload":{"turn_id":"t1","phase":"thinking","step":1,"max_steps":120,"chars":12}}`})
	c.handleEvent(thinkEvent("第一步思考内容"))
	drain()

	if act := c.model.LiveActivity.Peek(); act.Phase != "thinking" || act.Step != 1 || act.Chars != 12 {
		t.Fatalf("unexpected activity: %+v", act)
	}
	if lt := c.model.LiveThinking.Peek(); lt.Text != "第一步思考内容" {
		t.Fatalf("unexpected live thinking: %+v", lt)
	}

	// 生成大文件写入参数时的流式字节进度
	c.handleEvent(client.Event{Data: `{"topic":"session.s1.activity","payload":{"turn_id":"t1","phase":"tool_generating","step":1,"tool":"write","bytes":16384}}`})
	drain()
	if act := c.model.LiveActivity.Peek(); act.Phase != "tool_generating" || act.Tool != "write" || act.Bytes != 16384 {
		t.Fatalf("unexpected tool_generating activity: %+v", act)
	}

	// tool_start 携带安全 target，同时封口 Step 1 的思考块
	c.handleEvent(client.Event{Data: `{"topic":"session.s1.turn_event","payload":{"type":"tool_start","turn_id":"t1","tool":"write","toolCallId":"c1","target":"build/body_1.html"}}`})
	c.handleEvent(client.Event{Data: `{"topic":"session.s1.turn_event","payload":{"type":"tool_end","turn_id":"t1","tool":"write","toolCallId":"c1","ms":25,"error":false}}`})
	// Step 2 开始新思考
	c.handleEvent(thinkEvent("第二步全新思考"))
	drain()

	blocks := c.model.Current().Blocks
	var doneThinks, liveThinks, tools []views.Block
	for _, b := range blocks {
		switch b.Kind {
		case views.KindThinking:
			if b.Status == views.StatusDone {
				doneThinks = append(doneThinks, b)
			} else {
				liveThinks = append(liveThinks, b)
			}
		case views.KindTool:
			tools = append(tools, b)
		}
	}
	if len(doneThinks) != 1 || doneThinks[0].Body != "第一步思考内容" {
		t.Fatalf("第一步思考未正确封口: %+v", doneThinks)
	}
	if len(liveThinks) != 1 || liveThinks[0].Body != "第二步全新思考" {
		t.Fatalf("第二步思考被第一步污染或丢失: %+v", liveThinks)
	}
	if len(tools) != 1 || tools[0].Title != "write" || tools[0].Target != "build/body_1.html" {
		t.Fatalf("工具块缺少安全 target: %+v", tools)
	}

	// 回合结束应清空 LiveActivity
	c.handleEvent(client.Event{ID: "99", Persistent: true, Data: `{"topic":"session.s1.turn_completed","payload":{"turn_id":"t1","state":"idle"}}`})
	drain()
	if act := c.model.LiveActivity.Peek(); act.Phase != "" {
		t.Fatalf("回合结束后 LiveActivity 未清空: %+v", act)
	}
}
