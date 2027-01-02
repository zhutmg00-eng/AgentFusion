package turn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"agentfusion/native/internal/kernel/toolimages"
)

// Run queues behind other turns on this Runner. A session owner must supply
// one Runner per session, keep a durable turn-ID uniqueness constraint, and
// pin the gateway/backend before calling it. It never re-chooses a backend.
func (r *Runner) Run(ctx context.Context, turnID string, input any, emit func(Object)) (res Result, retErr error) {
	if ctx == nil || r.Store == nil || r.Stream == nil || strings.TrimSpace(turnID) == "" {
		return res, errors.New("turn: context, journal, gateway and turn ID required")
	}
	r.once.Do(func() { r.gate = make(chan struct{}, 1) })
	select {
	case r.gate <- struct{}{}:
	case <-ctx.Done():
		return res, ctx.Err()
	}
	defer func() { <-r.gate }()
	if err := ctx.Err(); err != nil {
		return res, err
	}
	c, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	if e := r.Store.Begin(c, turnID); e != nil {
		return res, e
	}
	r.mu.Lock()
	r.abort = cancel
	r.steer = nil
	r.steerClosed = false
	r.mu.Unlock()
	defer func() { r.mu.Lock(); r.abort = nil; r.steer = nil; r.mu.Unlock() }()
	if emit == nil {
		emit = func(Object) {}
	}
	observer := emit
	emit = func(e Object) { defer func() { _ = recover() }(); observer(e) }
	start := r.clock()
	res = Result{TurnID: turnID, Status: "error", Model: r.ModelID, Segments: []string{}, ToolsUsed: []string{}, ToolCalls: []Object{}}
	defer func() {
		res.UnconsumedSteer = r.closeSteer()
		if err := context.Cause(c); err != nil {
			res.Status = "aborted"
			res.Aborted = true
			res.Error = err.Error()
		}
		if retErr != nil && res.Error == "" {
			res.Error = retErr.Error()
		}
		parts := append([]string{}, res.Segments...)
		if res.PartialText != "" && res.Status != "completed" {
			parts = append(parts, res.PartialText)
		}
		res.Text = strings.TrimSpace(strings.Join(parts, "\n\n"))
		res.MS = max(int64(0), r.clock().Sub(start).Milliseconds())
		// Terminal attempt, once, on a short independent context even after Stop.
		// Never send a second write because the first write's outcome may be unknown.
		endCtx, endCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer endCancel()
		if e := r.Store.End(endCtx, turnID, res); e != nil {
			retErr = errors.Join(retErr, e)
			return
		}
		emit(Object{"type": "turn_end", "turnId": turnID, "status": res.Status})
	}()
	appendBatch := func(ms []Object) error {
		if e := c.Err(); e != nil {
			return e
		}
		return r.Store.Append(c, turnID, ms)
	}
	user := func(s string, synthetic bool) Object {
		m := Object{"role": "user", "content": s, "timestamp": r.clock().UnixMilli()}
		if synthetic {
			m["synthetic"] = true
		}
		return m
	}
	emit(Object{"type": "start", "model": r.ModelID})
	var newInput Object
	switch s := input.(type) {
	case string:
		if strings.TrimSpace(s) != "" {
			newInput = user(s, false)
		}
	case Object:
		if role := str(s["role"]); role != "" && role != "user" {
			return res, errors.New("turn input must be a user message")
		}
		if cont := s["content"]; cont != nil && (plain(cont) != "" || len(arr(cont)) != 0) {
			newInput = copyObj(s)
			newInput["role"] = "user"
			if newInput["timestamp"] == nil {
				newInput["timestamp"] = r.clock().UnixMilli()
			}
		}
	}
	if newInput != nil {
		if r.ValidateInput != nil {
			if e := r.ValidateInput(newInput); e != nil {
				res.Error = e.Error()
				return res, nil
			}
		}
		if e := appendBatch([]Object{newInput}); e != nil {
			return res, e
		}
	}
	maxSteps := limit(r.MaxSteps, 100)
	repairs, truncations, auto, nudges := 0, 0, 0, 0
	prevFailure := ""
	failedBatches := 0
	pending := map[string]Object{}
	for res.Steps < maxSteps {
		if c.Err() != nil {
			return res, nil
		}
		if res.Steps > 0 {
			for _, s := range r.drain() {
				if e := appendBatch([]Object{user(s, true)}); e != nil {
					return res, e
				}
				truncations = 0
				prevFailure = ""
				failedBatches = 0
				emit(Object{"type": "steered", "text": s})
			}
		}
		repeated := failedBatches > 2
		report := repeated || (r.FinalReportPrompt != "" && res.Steps == maxSteps-1)
		scope := Scope{SessionID: r.SessionID, TurnID: turnID, Step: res.Steps + 1, Cwd: r.Cwd}
		system := r.System
		specs := r.Specs
		if r.Surface != nil {
			surface, err := r.Surface(c, scope)
			if err != nil {
				return res, err
			}
			system, specs = surface.System, surface.Specs
		}
		if specs == nil {
			specs = []any{}
		}
		if report {
			p := r.FinalReportPrompt
			if repeated {
				p = "相同工具调用已连续失败。停止调用，简述已完成操作、未解决的原因和下一步所需信息。"
			}
			if e := appendBatch([]Object{user(p, true)}); e != nil {
				return res, e
			}
			specs = []any{}
		}
		hist, e := r.Store.History(c)
		if e != nil {
			return res, e
		}
		if r.BeforeModel != nil {
			observe(func() error {
				return r.BeforeModel(c, BeforeModelStep{Scope: scope, ModelID: r.ModelID, System: system, Specs: specs, Messages: hist})
			})
			if c.Err() != nil {
				return res, nil
			}
			hist, e = r.Store.History(c)
			if e != nil {
				return res, e
			}
		}
		hist = PairToolResults(hist)
		if len(pending) > 0 {
			hist = append([]Object{}, hist...)
			for i := len(hist) - 1; i >= 0; i-- {
				m := hist[i]
				if m["role"] == "assistant" {
					break
				}
				if m["role"] == "tool" {
					if next := pending[str(m["toolCallId"])]; next != nil && next["toolName"] == m["toolName"] && next["timestamp"] == m["timestamp"] {
						t := copyObj(m)
						t["content"] = next["content"]
						hist[i] = t
					}
				}
			}
		}
		req := Object{"messages": hist, "sessionKey": r.SessionID, "system": system, "tools": specs, "modelId": r.ModelID}
		if r.ThinkingLevel != "" {
			req["thinkingLevel"] = r.ThinkingLevel
		}
		if r.Prepare != nil {
			req, e = r.Prepare(c, req)
			if e != nil {
				res.Error = e.Error()
				return res, nil
			}
			if req == nil {
				return res, errors.New("context preparation returned no request")
			}
			// A preparer may rebuild the view from its own snapshot; re-pair it.
			if view, ok := req["messages"].([]Object); ok {
				if paired := PairToolResults(view); len(paired) != len(view) {
					req = copyObj(req)
					req["messages"] = paired
				}
			}
		}
		// Only the intersection of the trusted surface and the actual wire
		// request is executable. Preparation can prune tools, not grant them.
		wireAllowed := map[string]bool{}
		for _, v := range arr(req["tools"]) {
			wireAllowed[str(obj(v)["name"])] = true
		}
		allowed := map[string]bool{}
		for _, v := range specs {
			n := str(obj(v)["name"])
			if n != "" && wireAllowed[n] {
				allowed[n] = true
			}
		}
		emit(Object{"type": "step_start", "step": scope.Step, "maxSteps": maxSteps})
		out := r.step(c, req, emit)
		clear(pending)
		if out.err != nil {
			res.PartialText = strings.TrimSpace(out.partial)
			res.Error = out.err.Error()
			if errors.Is(out.err, context.Canceled) || res.Error == "model stream inactive" {
				res.Status = "aborted"
				res.Aborted = true
			}
			return res, nil
		}
		if c.Err() != nil {
			return res, nil
		}
		m := out.message
		reason := str(m["stopReason"])
		if reason == "error" || reason == "aborted" {
			res.Status = reason
			res.Aborted = reason == "aborted"
			res.Error = str(m["errorMessage"])
			if res.Error == "" {
				res.Error = reason
			}
			return res, nil
		}
		content, calls, invalid, truncated := inspectMessage(m, turnID, res.Steps+1)
		if invalid == nil && len(calls) == 0 && strings.TrimSpace(plain(content)) == "" {
			res.Error = "模型返回了空响应"
			if reason == "length" {
				res.Error = "模型输出被截断，未返回有效内容"
			}
			return res, nil
		}
		res.Steps++
		res.UsageRaw = out.raw
		one := us(m["usage"])
		res.Usage = res.Usage.Add(one)
		used := func() { emit(Object{"type": "usage_sample", "usage": res.Usage, "stepUsage": one, "model": r.ModelID}) }
		if invalid != nil || (report && len(calls) > 0) {
			used()
			if invalid == nil {
				invalid = errors.New("max_steps")
			}
			msg := invalid.Error()
			if truncated {
				truncations++
			} else {
				truncations = 0
			}
			if truncated && truncations >= 2 {
				if e := appendBatch([]Object{user(msg+"。"+stopTruncatePrompt, true)}); e != nil {
					return res, e
				}
				emit(Object{"type": "truncated_tool_call_stop", "consecutive": truncations, "error": msg})
				res.Error = msg
				return res, nil
			}
			if report || res.Steps >= maxSteps || repairs >= 2 {
				if repeated {
					msg = "相同工具调用连续失败"
				}
				res.Error = msg
				return res, nil
			}
			repairs++
			emit(Object{"type": "retry", "attempt": repairs, "maxAttempts": 2, "error": msg})
			hint := "。本批工具均未执行，请缩小批次并重新发出完整调用。"
			if truncated {
				hint = "。本批工具均未执行。" + truncatePrompt
			}
			if e := appendBatch([]Object{user(msg+hint, true)}); e != nil {
				return res, e
			}
			continue
		}
		repairs, truncations = 0, 0
		m["content"] = content
		if e := appendBatch([]Object{m}); e != nil {
			return res, e
		}
		txt := plain(content)
		if strings.TrimSpace(txt) != "" {
			res.Segments = append(res.Segments, txt)
			emit(Object{"type": "text_segment", "text": txt})
		}
		used()
		finishStep := func() {
			if r.AfterStep != nil {
				observe(func() error { return r.AfterStep(c, AfterModelStep{Scope: scope, Message: m, Text: txt, Calls: calls}) })
			}
		}
		if len(calls) == 0 {
			finishStep()
			if c.Err() != nil {
				return res, nil
			}
			if r.hasSteering() {
				continue
			}
			if reason == "length" {
				if auto >= limit(r.MaxAutoContinue, 10) || res.Steps >= maxSteps {
					res.Error = "模型输出被截断，已达自动续写或步数上限，任务未完成"
					return res, nil
				}
				auto++
				if e := appendBatch([]Object{user(continuePrompt, true)}); e != nil {
					return res, e
				}
				continue
			}
			if !report && reason == "stop" && nudges < limit(r.MaxAnnouncedContinues, 4) && announced(txt) {
				nudges++
				if e := appendBatch([]Object{user(announcePrompt, true)}); e != nil {
					return res, e
				}
				continue
			}
			if !r.closeSteerIfIdle() {
				continue // a steer arrived after the check above: deliver it
			}
			res.Status = "completed"
			return res, nil
		}
		// A schema description from a model cannot grant a tool. Only the frozen
		// request allowlist and the executor's per-action policy authorize its use.
		if r.Execute == nil {
			res.Error = "工具执行器未启用"
			return res, nil
		}
		for _, v := range calls {
			if !allowed[str(v["name"])] {
				res.Error = "工具未获授权：" + str(v["name"])
				return res, nil
			}
		}
		begun := r.clock()
		for _, call := range calls {
			emit(Object{"type": "tool_start", "tool": call["name"], "args": call["args"], "toolCallId": call["id"]})
		}
		// The assistant tool_call message is already durable. From here on every
		// call gets a persisted result and a tool_end, even after Stop: executed
		// calls keep their real result, undispatched ones an aborted placeholder.
		var results []Object
		var execErr error
		if c.Err() == nil {
			results, execErr = r.Execute(c, calls, Scope{SessionID: r.SessionID, TurnID: turnID, Step: res.Steps, Cwd: r.Cwd})
		}
		stopped := c.Err() != nil
		ms := make([]Object, len(calls))
		bad := 0
		errPos := -1
		records := make([]Object, len(calls))
		unknown := len(results) != len(calls)
		for i, call := range calls {
			name, id := str(call["name"]), str(call["id"])
			var v Object
			if i < len(results) {
				v = results[i]
			}
			if v == nil && stopped {
				v = abortedResult(call)
			} else if v == nil || v["toolCallId"] != id || v["toolName"] != name {
				unknown = true
				v = Object{"isError": true, "content": "工具未返回匹配的结果。执行状态未知，先核实结果，勿重复写入。"}
			}
			b := blocks(v["content"])
			failed := v["isError"] == true
			if failed {
				bad++
				if errPos < 0 {
					errPos = i
				}
				if rec := obj(v["recovery"]); rec != nil {
					how := "未执行"
					if rec["executed"] == true {
						how = "已调用工具"
					}
					hint := fmt.Sprintf("[%s · %s] %s", str(rec["kind"]), how, str(rec["hint"]))
					if len(b) > 0 && obj(b[0])["type"] == "text" {
						first := copyObj(obj(b[0]))
						first["text"] = hint + "\n" + str(first["text"])
						b[0] = first
					} else {
						b = append([]any{Object{"type": "text", "text": hint}}, b...)
					}
				}
			}
			toolMessage := Object{"role": "tool", "toolCallId": id, "toolName": name, "content": b, "isError": failed, "timestamp": r.clock().UnixMilli()}
			if d, exists := v["details"]; exists {
				toolMessage["details"] = d
			}
			ms[i] = toolMessage
			duration := max(int64(0), r.clock().Sub(begun).Milliseconds())
			if v["durationMs"] != nil {
				duration = max(int64(0), int64(num(v["durationMs"])))
			}
			raw, _ := json.Marshal(call["args"])
			records[i] = Object{"tool_call_id": id, "name": name, "args": call["args"], "args_preview": capText(string(raw), 800), "started_at": begun.UnixMilli(), "ms": duration, "ok": !failed, "result_summary": capText(plain(b), 240)}
		}
		if bad > 0 && bad < len(ms) {
			m := ms[errPos]
			m["content"] = append(arr(m["content"]), Object{"type": "text", "text": "本批部分成功，仅修正失败项，勿重放成功操作。"})
		}
		if bad == len(calls) {
			keyParts := []any{}
			for _, v := range calls {
				keyParts = append(keyParts, []any{v["name"], v["args"]})
			}
			k, _ := json.Marshal(keyParts)
			if string(k) == prevFailure {
				failedBatches++
			} else {
				failedBatches = 1
			}
			prevFailure = string(k)
		} else {
			failedBatches = 0
			prevFailure = ""
		}
		// Only current-step tool images can be reinjected. Disk history never
		// accumulates tool image bytes, even with an executor returning screenshots.
		filtered := toolimages.InputMessages(Object{"messages": ms}, Object{"input": []any{"image"}})
		for i, v := range filtered {
			if toolimages.HasImage(v["content"]) {
				pending[str(v["toolCallId"])] = v
				persisted := copyObj(v)
				bs := append([]any{}, arr(v["content"])...)
				for j, raw := range bs {
					if obj(raw)["type"] == "image" {
						bs[j] = Object{"type": "text", "text": "\n[历史工具图片未保留，仅供当步观察。]"}
					}
				}
				persisted["content"] = bs
				filtered[i] = persisted
			}
		}
		// Independent short write: a Stop must not discard results of side effects
		// that already happened. One attempt only; its outcome may be unknown.
		writeCtx, writeCancel := context.WithTimeout(context.WithoutCancel(c), 5*time.Second)
		appendErr := r.Store.Append(writeCtx, turnID, filtered)
		writeCancel()
		for _, record := range records {
			res.ToolCalls = append(res.ToolCalls, record)
			name := str(record["name"])
			res.ToolsUsed = append(res.ToolsUsed, name)
			emit(Object{"type": "tool_end", "tool": name, "toolCallId": record["tool_call_id"], "error": record["ok"] == false, "ms": record["ms"], "result": record["result_summary"]})
		}
		if appendErr != nil {
			return res, appendErr
		}
		finishStep()
		if stopped || c.Err() != nil {
			return res, nil
		}
		if execErr != nil || unknown {
			res.Error = "工具执行状态未知，已停止，避免重复操作"
			if execErr != nil {
				res.Error += "：" + execErr.Error()
			}
			return res, nil
		}
	}
	res.Status = "max_steps"
	res.Error = "max_steps"
	return res, nil
}
