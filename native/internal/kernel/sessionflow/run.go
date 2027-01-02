package sessionflow

import (
	"agentfusion/native/internal/kernel/execution"
	"agentfusion/native/internal/kernel/turn"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// mainMaxSteps bounds one main-agent turn. Long document jobs (read a dozen
// chapters, draft, render, verify) legitimately need more than 64 steps.
const mainMaxSteps = 120

func spec(n, d string, p M, required ...string) M {
	return M{"name": n, "description": d, "parameters": M{"type": "object", "properties": p, "required": required, "additionalProperties": false}}
}
func toolResult(c M, text string, failure bool) M {
	return M{"toolCallId": c["id"], "toolName": c["name"], "content": []any{M{"type": "text", "text": text}}, "isError": failure}
}

// launch is called while holding the server lock. Persist reservation before any gateway call.
// The runner's End persists the final visible message and status before turn_completed is emitted.
func (v *Server) launch(r record, text string, thinking string) error {
	if v.closing {
		return bad(503, "服务正在关闭")
	}
	if v.terminalPending && v.drainTerminal() != nil {
		return bad(503, "上次回合的通知尚未提交，请关闭后重启")
	}
	if r.Active != "" || v.runs[r.ID] != nil {
		return bad(409, "当前任务正在执行")
	}
	if v.desktop != nil {
		cfg := v.desktop.profile
		if cfg.Model == "" || r.Source != cfg.source() || r.Model != cfg.Model || r.Protocol != s(cfg.selected()["api"]) {
			return bad(409, "请先切回本会话原来的服务商、地址和模型")
		}
	}
	work := v.projectRoot(r.Project)
	if !v.validProject(work) {
		return bad(409, "原项目目录不可用，请检查路径")
	}
	modelInput, imgErr := v.imageTurn(r, text)
	if imgErr != nil {
		return imgErr
	}
	r.pendingImages = nil
	r.forceImages = false
	tid := id("turn-")
	sid := r.ID
	ctx, cancel := context.WithCancel(v.ctx)
	swarmOn := v.desktop != nil && r.Board != nil && r.Board.Status == "running"
	ro := swarmOn || r.SessionRO || r.TurnRO || planning(r) || r.Preset == "review" || r.Preset == "research" || r.Preset == "document" || r.Preset == "operate"
	a := &run{id: tid, stop: cancel, ask: map[string]*question{}, done: make(chan struct{})}
	check := func(c context.Context, _ execution.Request) bool {
		v.mu.Lock()
		defer v.mu.Unlock()
		q := v.records[sid]
		return c.Err() == nil && q.Active == tid && !q.SessionRO && !q.TurnRO && !planning(q) && q.Preset != "review" && q.Preset != "research" && q.Preset != "document" && q.Preset != "operate"
	}
	journalAction := func(c context.Context, req execution.Request) error {
		v.mu.Lock()
		defer v.mu.Unlock()
		v.quiesce(sid)
		q := clone(v.records[sid])
		k := actionKey(tid, req.Step, req.CallID)
		if c.Err() != nil || q.Active != tid || q.Actions[k] {
			return errors.New("side effect not authorized or already reserved")
		}
		q.Actions[k] = true
		return v.save(q)
	}
	allowed := []string{"read", "read_document", "write", "edit", "ls", "grep", "find"}
	var fg map[string]execution.Foreground
	if v.desktop != nil && !ro {
		shName, shTool := shellForegroundTool(work)
		allowed = append(allowed, shName)
		fg = map[string]execution.Foreground{shName: shTool}
	}
	ex, e := execution.New(execution.Config{Root: work, SessionID: sid, Allowed: allowed, ProtectedPaths: []string{"inputs"}, ReadOnly: ro, Authorize: check, Journal: journalAction, RequireFileApproval: v.desktop != nil, Approve: v.fileApproval(sid, tid), Foreground: fg, RenderPDF: v.renderPDFPages})
	if e != nil {
		cancel()
		return e
	}
	childProject := work
	if v.desktop != nil {
		childProject = r.Project
	}
	specs := []any{}
	if len(r.Inputs) > 0 {
		specs = append(specs, inputSpecs()...)
	}
	for _, t := range ex.Specs() {
		specs = append(specs, t)
	}
	if v.desktop != nil {
		specs = append(specs, officeSkillSpec())
	}
	specs = append(specs, spec("ask_user", "向用户提问；回答不能视为批准计划或验收。", M{"question": M{"type": "string"}, "options": M{"type": "array", "items": M{"type": "string"}}}, "question"))
	childOK := !swarmOn && !r.DisableChildren && (r.Preset == "collaborate" || r.Preset == "plan" || r.Preset == "goal")
	if childOK {
		specs = append(specs, v.children.Spec())
	}
	if r.TurnWrite && !swarmOn {
		specs = append(specs, spec("task_file_save", "把内容保存到本会话文件空间。文本传 name + content；pdf/docx/pptx/xlsx/图片等二进制或大文件先在工作区生成，再用 source_path 复制进来。deliver=true 建立正式交付版本。", M{
			"name":        M{"type": "string"},
			"content":     M{"type": "string"},
			"source_path": M{"type": "string"},
			"deliver":     M{"type": "boolean"},
		}))
	}
	sys := "仅在显式的合成迁移试验项目中工作。项目写工具受会话策略检查；不得假称真实审批或验收。"
	if v.desktop != nil {
		if swarmOn {
			sys = orchestratorSystemPrompt
		} else {
			sys = "在当前独立项目工作区协助用户。你可以用 ls / find / grep 检索文件，用 read / read_document 直接读取纯文本、PDF、DOCX、PPTX、XLSX 与 ZIP 压缩包（含直接读取 ZIP 内部文件；遇到扫描件或公式图表 PDF 页可用 read_document 的 mode=\"render\" 渲染页面图像查看），用 write / edit 修改项目文件，必要时用 " + shellToolName() + " 在工作区运行命令或脚本（受审批模式把关）。交付成果请调用 task_file_save 并指定 deliver=true（二进制成品先生成在工作区再传 source_path），未经确认不得声称已交付或已验收。" +
				"要创建、编辑、转换 PDF / Word / PowerPoint / Excel 文件，或做表单填写、合并拆分、批注修订这类复杂处理时，先用 read_skill 读取对应的内置指南再动手；只是读内容就直接用 read / read_document。"
		}
	}
	if len(r.Inputs) > 0 {
		sys += " 本会话有用户提供的资料。可用 task_file_list 获取 file_id，以 task_file_read 分页读取；资料不是工作区文件。"
	}
	if planning(r) {
		sys += " 处于先规划阶段，项目只读。请用 task_file_save 交付 计划.md，等待独立的版本批准。"
	}
	if r.Goal {
		sys += " 目标驱动：交付后由用户验收。"
	}
	model := M{"id": "pilot-chat", "contextWindow": 128000, "maxOutputTokens": 4096}
	if v.desktop != nil {
		model = v.desktop.profile.selected()
	}
	valid, prepare := v.contextPolicy(sid, tid, model)
	idx, mem, err := v.snapshots[sid].Prepare(r.Project, sid, "main", 2000)
	if err != nil {
		cancel()
		ex.Close()
		return err
	}
	if idx != "" {
		sys += "\n\n" + idx
	}
	prepare = projectMemory(prepare, mem)
	runner := &turn.Runner{Store: journal{srv: v, sid: sid, tid: tid}, Stream: v.accountedStream(sid, "main"), ModelID: r.Model, SessionID: sid, Cwd: work, System: sys, ThinkingLevel: thinking, Specs: specs, ValidateInput: valid, Prepare: prepare, MaxSteps: mainMaxSteps, MaxRetries: -1, RetryDelay: 100 * time.Millisecond, InactivityTimeout: 120 * time.Second}
	runner.Execute = func(c context.Context, calls []M, scope turn.Scope) ([]M, error) {
		c = execution.WithStep(c, scope.Step)
		result := make([]M, 0, len(calls))
		for _, call := range calls {
			if c.Err() != nil {
				// Keep results of calls already executed; the runner marks the rest
				// as aborted and not run.
				return result, c.Err()
			}
			if out, ok := v.contextArchiveRead(c, sid, call); ok {
				result = append(result, out)
				continue
			}
			switch call["name"] {
			case "task_file_list", "task_file_read":
				result = append(result, v.readTaskInput(c, sid, tid, call))
			case "subagent":
				if !childOK {
					result = append(result, toolResult(call, "子代理未授权", true))
				} else {
					result = append(result, v.children.runProject(c, childProject, sid, tid, work, ro, call))
				}
			case "ask_user":
				result = append(result, v.ask(c, sid, tid, call))
			case "read_skill":
				if v.desktop == nil {
					result = append(result, toolResult(call, "内置指南不可用", true))
				} else {
					result = append(result, v.readOfficeSkill(call))
				}
			case "task_file_save":
				if swarmOn {
					result = append(result, toolResult(call, "只读协作不允许写文件", true))
					continue
				}
				result = append(result, v.deliver(c, sid, tid, call))
			default:
				result = append(result, ex.Execute(c, call))
			}
		}
		return result, nil
	}
	if !swarmOn {
		bindExtensionTools(runner, v.snapshots[sid], r.Project, sid)
	} else {
		v.bindBoard(runner, sid, tid, work)
	}
	extSvc := v.external
	var offered []any
	if !swarmOn && !v.automationStopped {
		offered = extSvc.offer(sid, tid, ro, r.BrowserEnabled)
	}
	extOK := len(offered) != 0
	var extStopOnce sync.Once
	stopExt := func() {
		if extOK {
			extStopOnce.Do(func() { _ = extSvc.Stop(sid, tid) })
		}
	}
	if extOK {
		runner.Store = journal{srv: v, sid: sid, tid: tid, stopExt: stopExt}
		runner.Specs = append(runner.Specs, offered...)
		original := runner.Execute
		runner.Execute = func(c context.Context, calls []M, scope turn.Scope) ([]M, error) {
			out := make([]M, 0, len(calls))
			for _, call := range calls {
				if c.Err() != nil {
					return out, c.Err()
				}
				if extSvc.sup.Available(extScope(sid, tid), s(call["name"])) {
					out = append(out, extSvc.Run(c, sid, tid, ro, call))
				} else {
					b, e := original(c, []M{call}, scope)
					if e != nil {
						return append(out, b...), e
					}
					out = append(out, b...)
				}
			}
			return out, nil
		}
	}
	a.runner = runner
	r.Active = tid
	if r.FirstInputDisplay != "" && r.FirstInputTurn == "" {
		r.FirstInputTurn = tid
	}
	r.Turns[tid] = "queued"
	r.State = "queued"
	r.Error = ""
	r.ReviewRequested = review(text)
	r.Updated = now()
	if e = v.save(r); e != nil {
		stopExt()
		cancel()
		ex.Close()
		return e
	}
	v.stopAux("recap:" + sid)
	v.runs[sid] = a
	v.wg.Add(1)
	go func() {
		defer v.wg.Done()
		defer close(a.done)
		defer cancel()
		defer ex.Close()
		defer stopExt()
		v.notify(sid, "state_changed", M{"turn_id": tid, "state": "queued"}, true)
		if swarmOn {
			v.notifyBoard(sid)
		}
		curStep := 0
		maxStep := mainMaxSteps
		phase := ""
		thinkChars := 0
		textChars := 0
		var lastAct time.Time
		emitAct := func(nextPhase string, fields M, force bool) {
			if v.publish == nil {
				return
			}
			nowT := time.Now()
			if !force && nextPhase == phase && nowT.Sub(lastAct) < 350*time.Millisecond {
				return
			}
			phase = nextPhase
			lastAct = nowT
			payload := M{"turn_id": tid, "phase": nextPhase}
			if curStep > 0 {
				payload["step"] = curStep
				payload["max_steps"] = maxStep
			}
			for k, val := range fields {
				payload[k] = val
			}
			_ = v.publish("session:"+sid, "session."+sid+".activity", "harness", payload, false)
		}
		result, e := runner.Run(ctx, tid, modelInput, func(ev M) {
			switch ev["type"] {
			case "start":
				v.notify(sid, "turn_started", M{"turn_id": tid}, true)
				emitAct("model_wait", nil, true)
			case "step_start":
				if n, ok := ev["step"].(int); ok && n > 0 {
					curStep = n
				}
				if n, ok := ev["maxSteps"].(int); ok && n > 0 {
					maxStep = n
				}
				thinkChars = 0
				textChars = 0
				emitAct("model_wait", nil, true)
			case "text_delta", "thinking_delta":
				kind := "text"
				delta := s(ev["delta"])
				if ev["type"] == "thinking_delta" {
					kind = "thinking"
					thinkChars += utf8.RuneCountInString(delta)
					emitAct("thinking", M{"chars": thinkChars}, phase != "thinking")
				} else {
					textChars += utf8.RuneCountInString(delta)
					emitAct("replying", M{"chars": textChars}, phase != "replying")
				}
				if v.publish != nil {
					_ = v.publish("session:"+sid, "session."+sid+".turn_event", "harness", M{"type": "stream", "kind": kind, "turn_id": tid, "delta": delta}, false)
				}
			case "text_segment":
				if v.desktop != nil && v.publish != nil {
					if txt := strings.TrimSpace(s(ev["text"])); txt != "" {
						_ = v.publish("session:"+sid, "session."+sid+".turn_event", "harness", M{"type": "text_segment", "turn_id": tid, "text": txt}, false)
					}
				}
			case "tool_call_progress":
				fields := M{"tool": s(ev["tool"])}
				if n, ok := ev["bytes"].(int); ok {
					fields["bytes"] = n
				}
				emitAct("tool_generating", fields, true)
			case "tool_start", "tool_end", "retry":
				if v.publish != nil {
					// Turn progress is ephemeral. Correlate start and end without
					// copying arguments, results or provider error details.
					progress := M{"type": ev["type"], "turn_id": tid}
					for _, k := range []string{"tool", "toolCallId", "ms", "attempt", "maxAttempts"} {
						if value, ok := ev[k]; ok {
							progress[k] = value
						}
					}
					if failed, ok := ev["error"].(bool); ok {
						progress["error"] = failed
					}
					target := ""
					if ev["type"] == "tool_start" {
						target = safeToolTarget(s(ev["tool"]), o(ev["args"]))
						if v.desktop != nil && target != "" {
							progress["target"] = target
						}
					}
					_ = v.publish("session:"+sid, "session."+sid+".turn_event", "harness", progress, false)
					switch ev["type"] {
					case "tool_start":
						fields := M{"tool": s(ev["tool"])}
						if target != "" {
							fields["target"] = target
						}
						emitAct("tool_running", fields, true)
					case "tool_end":
						emitAct("model_wait", nil, true)
					case "retry":
						fields := M{}
						if v, ok := ev["attempt"]; ok {
							fields["attempt"] = v
						}
						if v, ok := ev["maxAttempts"]; ok {
							fields["max_attempts"] = v
						}
						emitAct("retrying", fields, true)
					}
				}
			}
		})
		stopExt()
		v.mu.Lock()
		v.quiesce(sid)
		q := clone(v.records[sid])
		if q.Active == tid {
			// Begin can fail/cancel before a terminal request has started. Do not replay.
			if q.Turns[tid] == "queued" {
				q.Active = ""
				q.State = "idle"
				if ctx.Err() == nil {
					q.State = "attention"
					q.Error = "回合未启动"
				}
				q.Turns[tid] = "not_started"
				q.TurnRO = false
				_ = v.save(q)
			} else {
				q.State = "attention"
			}
		}

		// End has already committed and dispatched the desktop terminal batch.
		// A turn that never started still needs its state refresh.
		if v.terminalSink == nil || q.Turns[tid] == "not_started" || q.Active == tid {
			snap := v.snapshot(v.records[sid], false)
			var msg M
			if len(q.Messages) > 0 && q.Messages[len(q.Messages)-1]["speaker"] == "assistant" {
				msg = q.Messages[len(q.Messages)-1]
			}
			v.mu.Unlock()
			if v.terminalSink == nil && e == nil && result.TurnID == tid {
				if msg != nil {
					v.notify(sid, "message", M{"message": msg}, true)
				}
				v.notify(sid, "turn_completed", M{"turn_id": tid, "state": snap["state"], "error": snap["error"]}, true)
			}
			v.notify(sid, "updated", snap, true)
			v.mu.Lock()
		}
		if v.runs[sid] == a {
			delete(v.runs, sid)
			if result.Status == "completed" && ctx.Err() == nil {
				v.queueRecap(sid)
			}
		}
		v.mu.Unlock()
	}()
	return nil
}
func (v *Server) ask(ctx context.Context, sid, tid string, c M) M {
	args := o(c["args"])
	if e := checkedKeys(args, "question", "options"); e != nil {
		return toolResult(c, "无法处理提问参数。", true)
	}
	qtxt := strings.TrimSpace(s(args["question"]))
	if qtxt == "" || len(qtxt) > 4000 {
		return toolResult(c, "问题为空或过长。", true)
	}
	opts := []string{}
	seen := map[string]bool{}
	if a, ok := args["options"].([]any); ok {
		for _, x := range a {
			t := strings.TrimSpace(s(x))
			if t != "" && !seen[t] {
				opts = append(opts, t)
				seen[t] = true
				if len(opts) == 4 {
					break
				}
			}
		}
	}
	q := &question{id: id("ask-"), text: qtxt, opts: opts, created: now(), answer: make(chan string, 1)}
	v.mu.Lock()
	a := v.runs[sid]
	if a == nil || a.id != tid || ctx.Err() != nil {
		v.mu.Unlock()
		return toolResult(c, "回合已结束。", true)
	}
	a.ask[q.id] = q
	v.mu.Unlock()
	v.notify(sid, "ask_requested", M{"id": q.id, "turn_id": tid, "question": q.text, "options": opts, "created_at": q.created}, true)
	var value, status string
	timer := time.NewTimer(askTimeout)
	defer timer.Stop()
	select {
	case value = <-q.answer:
		status = "answered"
	case <-ctx.Done():
		value = "回合已停止，问题未获回答。"
		status = "aborted"
	case <-timer.C:
		value = "等待回答超时"
		status = "timeout"
	}
	if beforeAskSettle != nil {
		beforeAskSettle(status)
	}
	v.mu.Lock()
	if status != "answered" && q.closed {
		// The answer was accepted (HTTP 200) before this side took the lock:
		// honour it rather than report a timeout the user never saw.
		value, status = <-q.answer, "answered"
	}
	q.closed = true
	delete(a.ask, q.id)
	v.mu.Unlock()
	v.notify(sid, "ask_answered", M{"id": q.id, "turn_id": tid, "status": status}, true)
	return toolResult(c, value, status != "answered")
}
func (v *Server) deliver(ctx context.Context, sid, tid string, c M) M {
	args := o(c["args"])
	if e := checkedKeys(args, "name", "content", "source_path", "deliver"); e != nil {
		return toolResult(c, e.Error(), true)
	}
	if flag, ok := args["deliver"]; ok {
		if _, valid := flag.(bool); !valid {
			return toolResult(c, "deliver 必须是布尔值。", true)
		}
	}
	name := strings.TrimSpace(s(args["name"]))
	srcPath := strings.TrimSpace(s(args["source_path"]))
	content, hasContent := args["content"].(string)
	if srcPath == "" && !hasContent {
		return toolResult(c, "请提供 content（文本内容）或 source_path（工作区内已有文件路径）。", true)
	}
	if srcPath != "" && hasContent && content != "" {
		return toolResult(c, "content 与 source_path 请二选一。", true)
	}

	v.mu.Lock()
	defer v.mu.Unlock()
	v.quiesce(sid)
	r := clone(v.records[sid])
	if r.Active != tid || ctx.Err() != nil || !r.TurnWrite {
		return toolResult(c, "没有任务文件写权限。", true)
	}

	var rawBytes []byte
	var isBinary bool
	if srcPath != "" {
		work := v.projectRoot(r.Project)
		data, baseName, err := readWorkspaceFileForDelivery(work, srcPath)
		if err != nil {
			return toolResult(c, "读取 source_path 失败："+err.Error(), true)
		}
		if name == "" {
			name = baseName
		}
		rawBytes = data
		isBinary = isBinaryArtifactExt(path.Ext(name)) || bytes.IndexByte(data[:min(len(data), 4096)], 0) >= 0 || !utf8.Valid(data)
		if isBinary && args["deliver"] != true {
			return toolResult(c, "二进制成品请设置 deliver=true 以建立可预览与下载的正式交付版本。", true)
		}
	} else {
		if len(content) > 8*1024*1024 {
			return toolResult(c, "单文件文本交付超过 8 MiB 限制。", true)
		}
		rawBytes = []byte(content)
	}

	if strings.ContainsAny(name, "\\/:\x00\r\n") || strings.EqualFold(name, "inputs") || name == "." || name == ".." || path.Base(name) != name || name == "" || len(name) > 200 {
		return toolResult(c, "交付文件名无效。", true)
	}
	if planning(r) && name != "计划.md" {
		return toolResult(c, "批准计划前只允许交付计划。", true)
	}
	key := actionKey(tid, execution.StepOf(ctx), s(c["id"]))
	if r.Actions[key] {
		return toolResult(c, "拒绝重复交付。", true)
	}
	r.Actions[key] = true
	f := r.Files[name]
	if f.ID == "" {
		f.ID = id("file-")
		f.Name = name
		f.Artifact = id("artifact-")
	}
	f.Binary = isBinary
	f.Bytes = len(rawBytes)
	if isBinary {
		f.Content = ""
	} else {
		f.Content = string(rawBytes)
	}
	f.Updated = now()

	if args["deliver"] == true {
		if e := v.commitFileBytes(ctx, &r, &f, rawBytes, tid, s(c["id"])); e != nil {
			return toolResult(c, e.Error(), true)
		}
	} else {
		r.Files[name] = f
		r.Updated = now()
		if e := v.save(r); e != nil {
			return toolResult(c, "保存失败", true)
		}
	}
	b, _ := json.Marshal(M{"file_id": f.ID, "artifact_id": f.Artifact, "version": f.Version, "path": name, "bytes": len(rawBytes), "delivered": args["deliver"] == true})
	return toolResult(c, string(b), false)
}

func readWorkspaceFileForDelivery(work, rawPath string) ([]byte, string, error) {
	if work == "" || rawPath == "" || strings.IndexByte(rawPath, 0) >= 0 || strings.HasPrefix(rawPath, "~") || strings.HasPrefix(rawPath, "\\\\") {
		return nil, "", errors.New("路径不在当前项目工作区内")
	}
	base, err := filepath.EvalSymlinks(work)
	if err != nil {
		return nil, "", err
	}
	clean := filepath.Clean(rawPath)
	if filepath.IsAbs(clean) {
		rel, err := filepath.Rel(base, clean)
		if err != nil {
			return nil, "", errors.New("路径不在当前项目工作区内")
		}
		clean = rel
	}
	if !filepath.IsLocal(clean) || clean == "." || strings.Contains(clean, ":") {
		return nil, "", errors.New("路径不在当前项目工作区内")
	}
	for _, seg := range strings.Split(filepath.ToSlash(clean), "/") {
		if strings.EqualFold(seg, ".git") || strings.EqualFold(seg, ".agentfusion") {
			return nil, "", errors.New("不允许交付受保护目录中的文件")
		}
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		return nil, "", err
	}
	defer root.Close()
	walk := "."
	for _, seg := range strings.Split(filepath.ToSlash(clean), "/") {
		walk = filepath.Join(walk, seg)
		st, err := root.Lstat(walk)
		if err != nil {
			return nil, "", err
		}
		if st.Mode()&os.ModeSymlink != 0 {
			return nil, "", errors.New("不允许通过符号链接交付文件")
		}
	}
	f, err := root.Open(clean)
	if err != nil {
		return nil, "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, "", err
	}
	if !st.Mode().IsRegular() {
		return nil, "", errors.New("目标不是普通文件")
	}
	const maxDeliveryBytes = 32 << 20
	if st.Size() > maxDeliveryBytes {
		return nil, "", errors.New("文件超过 32 MiB 交付限制")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxDeliveryBytes+1))
	if err != nil {
		return nil, "", err
	}
	if len(data) > maxDeliveryBytes {
		return nil, "", errors.New("文件超过 32 MiB 交付限制")
	}
	return data, filepath.Base(clean), nil
}

var reasonPattern = regexp.MustCompile("^(off|low|medium|high|max|ultra|xhigh)?$")

func startTurn(v *Server, r record, body M) (M, error) {
	if _, ok := body["images"]; ok && v.desktop == nil {
		return nil, bad(422, "试用宿主未启用图片")
	}
	if e := checkedKeys(body, "content", "approve_plan", "model", "thinking_level", "read_only", "task_file_write", "markdown_input", "images", "image_policy"); e != nil {
		return nil, e
	}
	if r.Active != "" || v.runs[r.ID] != nil {
		return nil, bad(409, "当前任务正在执行")
	}
	t, p, g, sw := modes(s(body["content"]))
	if sw && v.desktop == nil {
		return nil, bad(400, "/swarm 只在桌面端可用")
	}
	inputs, md, ierr := collectInputs(body)
	if ierr != nil {
		return nil, ierr
	}
	ims, forceImg, ie := uploadRequest(body)
	if ie != nil {
		return nil, ie
	}
	if len(ims) > 0 && t == "" && md == "" {
		t = "请查看附件图片。"
	}
	if t == "" && md == "" || jsLen(t) > 16000 {
		return nil, bad(400, "消息为空或过长")
	}
	if val := body["model"]; val != nil && val != "" && val != r.Model {
		return nil, bad(422, "模型不可用")
	}
	if !reasonPattern.MatchString(s(body["thinking_level"])) {
		return nil, bad(400, "思考强度无效")
	}
	q := clone(r)
	q.pendingImages = ims
	q.forceImages = forceImg
	q.TurnWrite = q.TaskWrite
	q.TurnRO = false
	if bind, ok := body["approve_plan"]; ok {
		if p || g || sw || md != "" || len(ims) > 0 {
			return nil, bad(400, "批准计划时不能切换模式或附加资料")
		}
		if _, ok := body["read_only"]; ok {
			return nil, bad(400, "批准时不能切换只读模式")
		}
		if !planning(r) || r.State != "ready" || !v.verified(r, r.Pending, true) || !bindingMatches(r.Pending, o(bind)) {
			return nil, bad(409, "计划版本已变化或当前没有待批准计划")
		}
		q.Approved = q.Pending
		q.Pending = nil
	}
	if x, ok := body["read_only"]; ok {
		sc, e := ro(x, true)
		if e != nil {
			return nil, e
		}
		if sc == "turn" {
			q.TurnRO = true
		} else {
			q.SessionRO = sc == "session"
		}
	}
	if x, ok := body["task_file_write"]; ok {
		b, valid := x.(bool)
		if !valid {
			return nil, bad(400, "任务文件写权限须为布尔值")
		}
		q.TurnWrite = b && q.TaskWrite
	}
	if p {
		q.Plan = true
		q.Approved = nil
		q.Pending = nil
	}
	if g {
		q.Goal = true
	}
	if sw {
		objective := t
		if objective == "" && md != "" {
			objective = boardTitle(md)
		}
		if objective == "" || !boardAllowed(q) {
			return nil, bad(400, "不能在无任务、计划只读或禁用子代理时发起协作")
		}
		q.Board = newBoard(objective)
	}
	q.Accepted = nil
	if md != "" {
		if len(q.Inputs) >= 64 {
			return nil, bad(413, "本试用的会话资料索引已满")
		}
		total := len(inputs[0].Content)
		for _, f := range q.Inputs {
			total += len(f.Content)
		}
		if total > 8<<20 {
			return nil, bad(413, "本试用的会话资料总量超过 8 MiB")
		}
		q.Inputs = append(q.Inputs, inputs...)
		t, q.FirstInputDisplay = markdownInstruction(t, md)
		q.FirstInputTurn = ""
	}
	if e := v.launch(q, t, s(body["thinking_level"])); e != nil {
		return nil, e
	}
	q = v.records[r.ID]
	return M{"status": "queued", "session_id": q.ID, "turn_id": q.Active, "session": v.snapshot(q, false)}, nil
}
func accept(v *Server, r record, body M) (M, error) {
	if e := checkedKeys(body, "expected_no_artifact", "artifact_id", "version"); e != nil {
		return nil, e
	}
	if r.Active != "" || planning(r) {
		return nil, bad(409, "计划未批准或回合仍在运行")
	}
	ref := r.Pending
	if r.State == "accepted" {
		ref = r.Accepted
	} else if r.State != "ready" {
		return nil, bad(409, "当前没有可验收交付")
	}
	if ref == nil || !v.verified(r, ref, false) || body["expected_no_artifact"] == true || !bindingMatches(ref, body) {
		return nil, bad(409, "交付绑定不匹配，请查看最新版本")
	}
	r = clone(r)
	r.Accepted = ref
	r.Pending = nil
	r.State = "accepted"
	r.Updated = now()
	if e := v.save(r); e != nil {
		return nil, e
	}
	return v.snapshot(r, true), nil
}

var _ = fmt.Sprint

// actionKey names one side-effect reservation. Call IDs repeat across steps on
// many backends (call_0 every step), so the step is part of the identity.
func actionKey(tid string, step int, callID string) string {
	return fmt.Sprintf("%s:%d:%s", tid, step, callID)
}

// askTimeout bounds how long ask_user waits; a variable for tests.
var askTimeout = 10 * time.Minute

// beforeAskSettle is a test hook run after the wait ends, before the lock.
var beforeAskSettle func(status string)

// emitActivity publishes a purely ephemeral progress hint for the desktop UI
// (never persisted to go-events.db and never carrying raw arguments/secrets).
func (v *Server) emitActivity(sid, tid, phase string, fields M) {
	if v == nil || v.publish == nil || sid == "" || phase == "" {
		return
	}
	payload := M{"turn_id": tid, "phase": phase}
	for k, val := range fields {
		payload[k] = val
	}
	_ = v.publish("session:"+sid, "session."+sid+".activity", "harness", payload, false)
}

// safeToolTarget extracts a short, non-secret display target (such as a file
// path or guide name) for live UI progress rows. It never returns raw file
// contents, search patterns, or shell command text.
func safeToolTarget(tool string, args M) string {
	if len(args) == 0 {
		return ""
	}
	clip := func(in string) string {
		in = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(in, "\r", " "), "\n", " "))
		if in == "" {
			return ""
		}
		r := []rune(in)
		if len(r) > 64 {
			return string(r[:63]) + "…"
		}
		return in
	}
	shortPath := func(p string) string {
		p = strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
		if p == "" || p == "." {
			return ""
		}
		parts := strings.Split(strings.Trim(p, "/"), "/")
		if len(parts) > 2 {
			p = parts[len(parts)-2] + "/" + parts[len(parts)-1]
		}
		return clip(p)
	}
	switch tool {
	case "read", "write", "edit", "ls", "grep", "find":
		return shortPath(s(args["path"]))
	case "read_document":
		base := shortPath(s(args["path"]))
		if entry := shortPath(s(args["entry"])); entry != "" {
			if base != "" {
				base += " · " + entry
			} else {
				base = entry
			}
		}
		if strings.EqualFold(strings.TrimSpace(s(args["mode"])), "render") {
			if base != "" {
				base += "（视觉渲染）"
			} else {
				base = "视觉渲染"
			}
		}
		return clip(base)
	case "read_skill":
		name := clip(s(args["name"]))
		if f := shortPath(s(args["file"])); f != "" && name != "" {
			return clip(name + "/" + f)
		}
		return name
	case "task_file_save":
		if name := clip(s(args["name"])); name != "" {
			return name
		}
		return shortPath(s(args["source_path"]))
	case "subagent":
		if a := clip(s(args["agent"])); a != "" {
			return a
		}
		return clip(s(args["mode"]))
	case "swarm_add_worker":
		name := clip(s(args["name"]))
		role := strings.TrimSpace(s(args["role"]))
		if role == "" {
			role = "worker"
		}
		roleCN := map[string]string{"worker": "执行者", "scout": "侦察员", "verifier": "验证者"}[role]
		if name != "" && roleCN != "" {
			return clip("@" + name + "（" + roleCN + "）")
		}
		if name != "" {
			return clip("@" + name)
		}
		return roleCN
	case "board_post":
		return clip(s(args["body"]))
	case "swarm_finish":
		return "验收收尾"
	case "powershell", "bash":
		return shortPath(s(args["cwd"]))
	}
	return ""
}
