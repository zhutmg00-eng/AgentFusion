package app

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"agentfusion/native/internal/client"
	"agentfusion/native/internal/state"
	"agentfusion/native/internal/views"
)

// 这一文件是 state / client 数据 → views 纯数据的映射层。
//
// 它不碰网络、不碰进程、不碰 MyGo：输入是 state.Snapshot 与最近一次
// GET /api/sessions/:id 的快照，输出是 views 的纯 Go 结构。

// viewProjects 把 GET /api/projects 的结果映射成左栏的项目筛选。
func viewProjects(list []client.Project) []views.Project {
	out := make([]views.Project, 0, len(list))
	for _, p := range list {
		out = append(out, views.Project{ID: p.ID, Name: p.Name, Path: p.RootPath})
	}
	return out
}

// viewPresets 把 GET /api/presets 的结果映射成新任务面板的预设列表。
func viewPresets(list []client.Preset, defaultKey string) []views.PresetOption {
	out := make([]views.PresetOption, 0, len(list))
	for _, p := range list {
		out = append(out, views.PresetOption{
			Key:            p.Key,
			Label:          p.Label,
			Tagline:        p.Tagline,
			Description:    p.Description,
			ReadOnly:       p.ReadOnly,
			AllowSubagents: p.AllowSubagents,
			IsDefault:      p.Key == defaultKey,
		})
	}
	return out
}

// projectNameIndex 是 project_id → 显示名。
func projectNameIndex(list []client.Project) map[string]string {
	out := make(map[string]string, len(list))
	for _, p := range list {
		out[p.ID] = p.Name
	}
	return out
}

// taskState 把服务端的会话状态机映射到视图状态。
//
// 服务端：idle → queued → running → ready / attention / interrupted → accepted。
// 「等待审批」不是状态，由 views.SessionDetail.StatusLabel 用待办数量显示。
// idle 是中性状态（01-natural-dialog.md §03）：成功的普通问答与多步执行完成后回到
// 「可继续输入」，不进待验收；用户主动停止也被服务端记成 idle，详情层用最后回合
// 是否中止（lastTurnAborted）把「已停止」区分出来。
func taskState(s string) views.TaskState {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "queued", "running":
		return views.StateRunning
	case "ready":
		return views.StateReady
	case "accepted":
		return views.StateAccepted
	case "attention", "interrupted":
		return views.StateNeedsAttention
	case "idle":
		return views.StateIdle
	default:
		// 未知状态：没有在跑、也没有交付物，保守按已停止处理。
		return views.StateStopped
	}
}

// lastTurnAborted 报告最后一个助手回合是否被用户中止（持久消息 meta.aborted）。
// 服务端把主动停止也记成 idle，据此在详情层显示「已停止」而不是中性文案。
func lastTurnAborted(ms []state.Message) bool {
	for i := len(ms) - 1; i >= 0; i-- {
		if !strings.EqualFold(ms[i].Speaker, "assistant") {
			continue
		}
		return parseMessageMeta(ms[i].Meta).Aborted
	}
	return false
}

// asksView 把 client 层的挂起提问映射成视图模型（06-interactive-paradigms.md §1）。
func asksView(list []client.Ask) []views.Ask {
	if len(list) == 0 {
		return nil
	}
	out := make([]views.Ask, 0, len(list))
	for _, a := range list {
		out = append(out, views.Ask{ID: a.ID, Question: a.Question, Options: append([]string(nil), a.Options...), CreatedAt: a.CreatedAt})
	}
	return out
}

// readOnlyWireValue 把 summary 的 read_only 字段归一成范围字符串：
// wire 形态是 false / null 或 "turn" / "session" / "preset"，布尔与字符串混用，
// 只有字符串形态是实际生效的范围。
func readOnlyWireValue(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return ""
}

// sessionIDOf 取会话 id（服务端同时给 session_id 与 id）。
func sessionIDOf(s *client.Session) string {
	if s == nil {
		return ""
	}
	if s.SessionID != "" {
		return s.SessionID
	}
	return s.ID
}

// thinkingLevel 把视图档位映射到服务端的 thinking_level 取值
// （src/engine/task_effort.js 的 TASK_THINKING_LEVELS）。
// EffortDefault 返回空串，请求省略该字段以兼容不支持思考强度的模型。
func thinkingLevel(e views.Effort) string {
	switch e {
	case views.EffortDefault:
		return ""
	case views.EffortLow:
		return "low"
	case views.EffortHigh:
		return "high"
	default:
		return "medium"
	}
}

// approvalWire 把视图裁决映射到 POST /api/approvals/:id 的 decision 与 scope
// （src/approval.js：decision 只能 allow / deny，scope 只能 once / session / always）。
func approvalWire(d views.ApprovalDecision) (decision, scope string) {
	switch d {
	case views.DecideApproveSession:
		return client.DecisionAllow, client.ScopeSession
	case views.DecideApproveAlways:
		return client.DecisionAllow, client.ScopeAlways
	case views.DecideDeny:
		return client.DecisionDeny, client.ScopeOnce
	default:
		return client.DecisionAllow, client.ScopeOnce
	}
}

// stateToMessages 把 GET /api/sessions/:id 的 messages 转成 state 的形态。
func stateToMessages(ms []client.Message) []state.Message {
	out := make([]state.Message, 0, len(ms))
	for _, m := range ms {
		meta := parseMessageMeta(m.Meta)
		out = append(out, state.Message{
			Seq:     m.Seq,
			Speaker: m.Speaker,
			Kind:    m.Kind,
			Content: m.Content,
			TS:      m.TS,
			TurnID:  meta.TurnID,
			Meta:    append(json.RawMessage(nil), m.Meta...),
		})
	}
	return out
}

// sessionToStateSnapshot 把一次会话快照投影成 state.SessionSnapshot，
// 交给 state.Snapshot.ApplyCurrentSnapshot 安装（带代次与 mark 校验）。
func sessionToStateSnapshot(s *client.Session) state.SessionSnapshot {
	sid := sessionIDOf(s)
	summary := state.SessionSummary{
		SessionID:    sid,
		ID:           sid,
		Title:        s.Title,
		State:        s.State,
		Busy:         s.Busy,
		ProjectID:    s.ProjectID,
		UpdatedAt:    s.UpdatedAt,
		LastPreview:  s.LastPreview,
		MessageCount: s.MessageCount,
	}
	if s.ActiveTurnID != nil {
		summary.ActiveTurnID = *s.ActiveTurnID
	}
	return state.SessionSnapshot{SessionID: sid, Summary: summary, Messages: stateToMessages(s.Messages)}
}

// messageMeta 是 assistant 消息 meta 里本视图关心的字段。
type messageMeta struct {
	TurnID      string                     `json:"turn_id"`
	Model       string                     `json:"model"`
	MS          int                        `json:"ms"`
	Error       string                     `json:"error"`
	Aborted     bool                       `json:"aborted"`
	ChildStates []string                   `json:"child_states"`
	Timeline    []timelineEntry            `json:"timeline"`
	Images      []client.MessageImage      `json:"images"`
	References  []client.ResolvedReference `json:"references"`
}

// timelineEntry 是服务端持久时间线的一条（src/harness/session.js _handleTurnEvent）。
type timelineEntry struct {
	Type        string   `json:"type"`
	Text        string   `json:"text"`
	ToolCallID  string   `json:"tool_call_id"`
	Name        string   `json:"name"`
	ArgsPreview string   `json:"args_preview"`
	Mode        string   `json:"mode"`
	OK          *bool    `json:"ok"`
	MS          int      `json:"ms"`
	Delivered   bool     `json:"delivered"`
	SubrunIDs   []string `json:"subrun_ids"`
}

func parseMessageMeta(raw json.RawMessage) messageMeta {
	var m messageMeta
	if len(raw) == 0 || string(raw) == "null" {
		return m
	}
	_ = json.Unmarshal(raw, &m)
	return m
}

func messageBlocksWithRuns(m state.Message, runs map[string]subrunView) []views.Block {
	base := "m" + strconv.Itoa(m.Seq) + ":"
	meta := parseMessageMeta(m.Meta)
	if strings.EqualFold(m.Speaker, "user") {
		var imgs []views.MessageImage
		for _, img := range meta.Images {
			imgs = append(imgs, views.MessageImage{
				FileID:      img.FileID,
				Name:        img.Name,
				MimeType:    img.MimeType,
				Bytes:       img.Bytes,
				Width:       img.Width,
				Height:      img.Height,
				SentToModel: img.SentToModel,
			})
		}
		var refs []views.MessageReference
		for _, rf := range meta.References {
			refs = append(refs, views.MessageReference{
				ID:          rf.ID,
				Kind:        rf.Kind,
				Label:       rf.Label,
				Path:        rf.Path,
				DisplayPath: rf.DisplayPath,
				ArtifactID:  rf.ArtifactID,
				Version:     rf.Version,
				FileID:      rf.FileID,
				StartLine:   rf.StartLine,
				EndLine:     rf.EndLine,
				LineCount:   rf.LineCount,
				ContentHash: rf.ContentHash,
			})
		}
		return []views.Block{{
			ID: base + "user", Kind: views.KindText, User: true,
			Status: views.StatusDone, Body: m.Content,
			Images: imgs, References: refs,
		}}
	}
	var out []views.Block
	for i, e := range meta.Timeline {
		switch e.Type {
		case "steering":
			out = append(out, steeringBlock(fmt.Sprintf("%ssteer%d", base, i), e.Text, e.Delivered, true))
		case "text":
			if strings.TrimSpace(e.Text) == "" {
				continue
			}
			out = append(out, views.Block{
				ID: fmt.Sprintf("%stext%d", base, i), Kind: views.KindText,
				Status: views.StatusDone, Body: e.Text,
			})
		case "tool", "subagent_call":
			kind := views.KindTool
			if e.Type == "subagent_call" {
				kind = views.KindSubagent
			}
			b := views.Block{
				ID: fmt.Sprintf("%stl%d", base, i), Kind: kind,
				Title: e.Name, Target: e.ArgsPreview,
				Model: meta.Model, Elapsed: time.Duration(e.MS) * time.Millisecond,
				Status: views.StatusDone,
			}
			if kind == views.KindSubagent {
				if members := parallelHistory(base, i, e, runs); len(members) > 0 {
					out = append(out, members...)
					continue
				}
				b.Title = e.Name
				if b.Title == "" {
					b.Title = "子代理"
				}
				b.Target = subagentTarget(e)
			}
			if e.OK != nil && !*e.OK {
				b.Status = views.StatusFailed
			}
			if e.ToolCallID != "" {
				b.ID = base + e.ToolCallID
			}
			out = append(out, b)
		}
	}
	if len(out) == 0 && strings.TrimSpace(m.Content) != "" {
		out = append(out, views.Block{
			ID: base + "body", Kind: views.KindText, Status: views.StatusDone, Body: m.Content,
		})
	}
	if meta.Aborted || meta.Error != "" {
		reason := meta.Error
		if reason == "" {
			reason = "已手动停止"
		}
		status, body := views.StatusFailed, "（本回合未完成："+reason+"）"
		if meta.Aborted {
			status = views.StatusStopped
			body = stopSummary(reason, meta, runs)
		}
		out = append(out, views.Block{
			ID: base + "err", Kind: views.KindText, Status: status,
			Body: body,
		})
	}
	// 回合耗时（meta.ms）挂在本回合最后一块上，时间轴据此画「耗时」分隔线或末尾灰字。
	if meta.MS > 0 && len(out) > 0 {
		out[len(out)-1].TurnMeta = views.TurnMeta{Elapsed: time.Duration(meta.MS) * time.Millisecond}
	}
	return out
}

func subagentTarget(e timelineEntry) string {
	if e.Mode != "" {
		return "方式：" + e.Mode
	}
	if len(e.SubrunIDs) > 0 {
		return "运行 " + strconv.Itoa(len(e.SubrunIDs)) + " 个子代理"
	}
	return e.ArgsPreview
}

func liveKey(turn state.LiveTurn) string {
	return "live:" + turn.Key.SessionID + ":" + turn.Key.TurnID + ":" + turn.Key.RunID + ":"
}

func openBlockID(turn state.LiveTurn) string {
	return liveKey(turn) + "open" + strconv.Itoa(len(turn.Sealed))
}

// thinkingBlockID 是 live 回合当前思考块的确定性 ID（同一步内稳定，跨步后独立键）。
func thinkingBlockID(turn state.LiveTurn) string {
	if turn.ThinkingSeq <= 0 {
		return liveKey(turn) + "thinking"
	}
	return liveKey(turn) + "thinking:" + strconv.Itoa(turn.ThinkingSeq)
}

// liveBlocks 按时间线顺序输出已封口的正文和工具，再附上当前思考和流式正文。
func liveBlocks(turn state.LiveTurn, streaming bool) (blocks []views.Block, streamID string) {
	key := liveKey(turn)
	sealed := 0
	for i, item := range turn.Timeline {
		if item.Type == "steering" {
			blocks = append(blocks, steeringBlock(fmt.Sprintf("%ssteer%d", key, i), item.Text, item.Done, false))
			continue
		}
		if item.Type == "text" {
			blocks = append(blocks, views.Block{
				ID: fmt.Sprintf("%sseal%d", key, sealed), Kind: views.KindText,
				Status: views.StatusDone, Body: item.Text,
			})
			sealed++
			continue
		}
		if item.Type == "thinking" {
			blocks = append(blocks, views.Block{
				ID: fmt.Sprintf("%sthink%d", key, i), Kind: views.KindThinking,
				Status: views.StatusDone, Body: item.Text,
				Elapsed: time.Duration(item.MS) * time.Millisecond,
			})
			continue
		}
		b := views.Block{
			ID:     fmt.Sprintf("%sitem%d", key, i),
			Title:  item.Name,
			Target: item.ArgsPreview,
			Body:   item.Text,
			Status: views.StatusStreaming,
		}
		switch item.Type {
		case "subagent":
			b.Kind = views.KindSubagent
			if b.Title == "" {
				b.Title = "子代理"
			}
			b.Target, b.Body, b.Model, b.RunID = item.Text, item.Activity, item.Model, item.RunID
			if item.Result != "" {
				b.Body = item.Result
			}
			if item.Mode == "parallel" && item.ToolCallID != "" && item.RunID != "" {
				b.ParallelID = liveCallID(turn, item.ToolCallID)
			}
		default:
			b.Kind = views.KindTool
		}
		if item.ToolCallID != "" {
			b.ID = key + item.ToolCallID
		}
		if item.Done {
			b.Status = views.StatusDone
			if item.OK != nil && !*item.OK {
				b.Status = views.StatusFailed
			}
		}
		if item.Type == "subagent" {
			if item.RunID != "" {
				b.ID = key + "sub:" + item.RunID
			}
			if item.Done {
				b.Status = subrunStatus(item.Status, b.Status)
			}
		}
		b.Elapsed = time.Duration(item.MS) * time.Millisecond
		blocks = append(blocks, b)
	}
	if strings.TrimSpace(turn.Thinking) != "" {
		blocks = append(blocks, views.Block{
			ID: thinkingBlockID(turn), Kind: views.KindThinking,
			Status: views.StatusStreaming, Body: turn.Thinking,
			Elapsed: 0,
		})
	}
	streamID = openBlockID(turn)
	if streaming {
		blocks = append(blocks, views.Block{
			ID: streamID, Kind: views.KindText, Status: views.StatusStreaming,
		})
	}
	return blocks, streamID
}

// viewApproval 把一条待裁决请求映射成审批条。
func viewApproval(a state.Approval, raw *client.Approval) views.Approval {
	out := views.Approval{ID: a.ID, Tool: a.Tool, Reason: a.Reason, Source: "主代理"}
	if a.Tool == "" && raw != nil {
		out.Tool = raw.Tool
	}
	if a.Reason == "" && raw != nil {
		out.Reason = raw.Reason
	}
	if raw == nil {
		return out
	}
	out.OnceOnly = raw.OnceOnly
	if raw.BotID != "" && raw.BotID != "main" {
		out.Source = "子代理 " + raw.BotID
	}
	if raw.ExpiresAt != "" {
		out.Expires = "期限 " + raw.ExpiresAt
	}
	if raw.OnceOnly {
		out.Expires = strings.TrimSpace(out.Expires + " 只允许批准一次")
	}
	target, detail := summarizeApprovalInput(raw.Input)
	out.Target = target
	out.Detail = detail
	if reviewNote := approvalReviewNote(raw.Input); reviewNote != "" && (out.Reason == "" || out.Reason == "仅允许本次已登记的操作") {
		out.Reason = "AI 审批员转人工：" + reviewNote
	}
	return out
}

func approvalReviewNote(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var body struct {
		ReviewNote string `json:"review_note"`
	}
	if json.Unmarshal(raw, &body) != nil {
		return ""
	}
	return strings.TrimSpace(body.ReviewNote)
}

// summarizeApprovalInput 从审批参数里取出目标与一段可展开的全文摘要。
func summarizeApprovalInput(raw json.RawMessage) (target, detail string) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", ""
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		return "", ""
	}
	for _, key := range []string{"path", "file_path", "target", "url", "command", "cmd", "member", "brief", "ref", "expression"} {
		if v, ok := body[key].(string); ok && strings.TrimSpace(v) != "" {
			target = strings.TrimSpace(v)
			break
		}
	}
	if urls, ok := body["urls"].([]any); ok {
		var hosts []string
		seen := make(map[string]bool)
		for _, value := range urls {
			if rawURL, ok := value.(string); ok {
				if parsed, err := url.Parse(rawURL); err == nil && !seen[parsed.Hostname()] {
					hosts = append(hosts, parsed.Hostname())
					seen[parsed.Hostname()] = true
				}
			}
		}
		target = fmt.Sprintf("%d 个网页 · %s", len(urls), strings.Join(hosts, "、"))
		detail, err := json.MarshalIndent(body, "", "  ")
		if err == nil {
			return target, string(detail)
		}
	}
	compact, err := json.Marshal(body)
	if err != nil {
		return target, ""
	}
	detail = string(compact)
	if len(detail) > 2000 {
		detail = strings.ToValidUTF8(detail[:2000], "") + "…"
	}
	return target, detail
}

// fileItems 把会话快照里的文件分成输入资料与交付物。
func fileItems(files []client.File) (inputs, deliverables []views.FileItem) {
	for _, f := range files {
		item := views.FileItem{ID: f.FileID, Name: f.Name, UpdatedAt: f.UpdatedAt, Status: views.FileReady}
		if item.Name == "" {
			item.Name = f.Path
		}
		if hasTag(f.Tags, "input") {
			item.Role = views.FileInput
			inputs = append(inputs, item)
			continue
		}
		item.Role = views.FileDeliverable
		deliverables = append(deliverables, item)
	}
	return inputs, deliverables
}

func hasTag(tags []string, want string) bool {
	for _, t := range tags {
		if strings.EqualFold(t, want) {
			return true
		}
	}
	return false
}

// contextUsage 把 GET /api/sessions/:id/context 的报告映射成上下文水位。
// 没有任何实测数据（source=unavailable）时 HasData 为假：视图不显示成 0。
func contextUsage(report *client.SessionContextReport) views.ContextUsage {
	if report == nil || report.Source != "live" {
		return views.ContextUsage{}
	}
	var usage views.ContextUsage
	for _, m := range report.Members {
		if m.Compactions > 0 {
			usage.Compacted = true
		}
		if m.BotID == "main" {
			usage.HasData = true
			usage.Used = m.InputTokens
			usage.Limit = m.ContextWindowTokens
			usage.Main = m.InputTokens + m.OutputTokens
			continue
		}
		usage.Sub += m.InputTokens + m.OutputTokens
		if m.InputTokens > 0 {
			usage.HasData = true
		}
	}
	return usage
}

// timeLabel 把服务端的 ISO 时间写成短标签：今天 HH:MM，更早 MM-DD。
func timeLabel(iso string, now time.Time) string {
	if strings.TrimSpace(iso) == "" {
		return ""
	}
	t, err := time.Parse(time.RFC3339Nano, iso)
	if err != nil {
		return ""
	}
	local := t.Local()
	y1, m1, d1 := local.Date()
	y2, m2, d2 := now.Local().Date()
	if y1 == y2 && m1 == m2 && d1 == d2 {
		return fmt.Sprintf("%02d:%02d", local.Hour(), local.Minute())
	}
	return fmt.Sprintf("%02d-%02d", int(m1), d1)
}

// detailSignature 是快照的廉价指纹：只有它变了才整体替换 views.Model 的快照，
// 这样流式增量的每一帧不会重建消息时间线。
//
// 正文只按长度进入指纹：流式正文走 AppendChunk/Live 渲染、思考块由
// patchThinking 增量替换，都不经过这里；结构变化（块增删、Kind、状态、
// 标题、目标、裁决）仍然会改变签名。
func detailSignature(d *views.SessionDetail) string {
	if d == nil {
		return ""
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "stopping:%t|", d.Stopping)
	fmt.Fprintf(&sb, "review:%s:%d|", d.PendingArtifactID, d.PendingArtifactVersion)
	fmt.Fprintf(&sb, "%s|%s|%s|%s|%s|%s|%d|%s|%t|%s|%s|%t|%t|%t|%+v|", d.ID, d.Title, d.Mode, d.ProjectID, d.ProjectName, d.Model, d.State, d.UpdatedAt, d.Truncated, d.ReadOnly, d.ProjectUnavailable, d.PlanMode, d.GoalMode, d.PlanPending, d.Usage)
	for _, tc := range d.TurnChanges {
		fmt.Fprintf(&sb, "tc:%s|%s|%s|%d|%d|%d;", tc.TurnID, tc.CaptureStatus, tc.SummaryState, tc.ControlledCount, tc.UnattributedCount, len(tc.Entries))
	}
	if gc := d.GoalChecklist; gc != nil {
		fmt.Fprintf(&sb, "gc:%s|%t|%s|%d|%d|", gc.ContractStatus, gc.PlanDraftOnly, gc.Label, gc.Stale, len(gc.Items))
		for _, it := range gc.Items {
			fmt.Fprintf(&sb, "gi:%s|%s|%t|%s|%d;", it.ID, it.Status, it.Stale, it.Reason, len(it.Evidence))
		}
	}
	if sw := d.Swarm; sw != nil {
		fmt.Fprintf(&sb, "sw:%s|%s|%s|%t|%t|%d|%d|", sw.ID, sw.Title, sw.Status, sw.Isolated, sw.Drafts, sw.PostCount, len(sw.Posts))
		if l := sw.Landing; l != nil {
			fmt.Fprintf(&sb, "sl:%t|%t|%d|%d|%d|%t|%t|%t|%s|", l.OK, l.Stopped, l.Files, l.Added, l.Removed, l.Drafts, l.Restorable, l.Restored, l.PatchPath)
		}
		for _, m := range sw.Members {
			fmt.Fprintf(&sb, "sm:%s|%s|%s|%d|%d|%d|%s|%s;", m.Name, m.State, m.Activity, m.Turns, m.LastSeq, m.Merges, m.Workdir, m.DraftsDir)
		}
	}
	for _, q := range d.Asks {
		fmt.Fprintf(&sb, "ask:%s|", q.ID)
	}
	for _, f := range d.Inputs {
		fmt.Fprintf(&sb, "i:%s|%s|%d|%s|%s;", f.ID, f.Name, f.Size, f.Status.Label(), f.UpdatedAt)
	}
	for _, f := range d.Deliverables {
		fmt.Fprintf(&sb, "d:%s|%s|%d|%s|%s;", f.ID, f.Name, f.Size, f.Status.Label(), f.UpdatedAt)
	}
	for _, a := range d.Approvals {
		fmt.Fprintf(&sb, "a:%s|%s|%s|%s|%s|%s|%s;", a.ID, a.Source, a.Tool, a.Reason, a.Target, a.Detail, a.Expires)
	}
	for _, b := range d.Blocks {
		if b.Kind == views.KindSubagent {
			fmt.Fprintf(&sb, "run:%s|%s|%s|%v;", b.RunID, b.ParallelID, b.Body, b.Trace)
		}
		fmt.Fprintf(&sb, "b:%s|%d|%d|%d|%s|%s|%d|%t|%s|%s|%d|%d;",
			b.ID, b.Kind, b.Status, b.Elapsed, b.Title, b.Target, len(b.Body), b.User, b.Model, b.Decision, len(b.Images), len(b.References))
	}
	return sb.String()
}
