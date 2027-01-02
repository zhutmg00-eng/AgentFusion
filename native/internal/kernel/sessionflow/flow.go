package sessionflow

import (
	"agentfusion/native/internal/kernel/turn"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var validID = regexp.MustCompile("^[a-zA-Z0-9_-]{1,80}$")
var reqID = regexp.MustCompile("^[a-f0-9]{32}$")
var commands = regexp.MustCompile("(?i)^/(plan|goal|swarm)(?:\\s+|$)")
var reviewUser = regexp.MustCompile("(?i)(?:完成后|交付后?|生成后?|修改后?|更新后?|做完后?|给我|交给我|等我|提交|供我?)(?:请|来|再)?(?:审阅|验收|评审|复核|确认|把关)|待我?(?:审阅|验收)|请验收|验收确认|给我把好关|帮我把?关")
var reviewAgent = regexp.MustCompile("(?i)(?:请你?|帮我|帮忙)(?:审查|审阅|审读|复核|复查|评审|review)(?:一下|下|这|该|那|上面|当前|附件|资料|文档|代码|文件|报告)")
var reviewOther = regexp.MustCompile("(?i)审阅|审查|审读|复核|复查|验收|评审|给我把好关|帮我把?关|cross[- ]?check|\\breview\\b")

func review(q string) bool {
	return reviewUser.MatchString(q) || !reviewAgent.MatchString(q) && reviewOther.MatchString(q)
}

// modes strips the leading /plan, /goal and /swarm commands. The swarm runs
// only on the Node session host (docs/SWARM.md); callers here refuse it.
func modes(raw string) (text string, plan, goal, swarm bool) {
	text = strings.TrimSpace(raw)
	for {
		m := commands.FindStringSubmatch(text)
		if len(m) == 0 {
			break
		}
		switch strings.ToLower(m[1]) {
		case "plan":
			plan = true
		case "goal":
			goal = true
		default:
			swarm = true
		}
		text = strings.TrimSpace(text[len(m[0]):])
	}
	return
}
func ro(v any, allowTurn bool) (string, error) {
	if v == nil || v == false || v == "off" {
		return "", nil
	}
	if v == "session" || allowTurn && v == "turn" {
		return s(v), nil
	}
	return "", bad(400, "无效的只读设置")
}
func startRecord(body M) (record, string, error) {
	return startWithModel(body, "pilot-chat", localProject)
}
func startWithModel(body M, model, project string) (record, string, error) {
	if e := checkedKeys(body, "request_id", "session_id", "preset", "title", "project_id", "settings", "prompt", "allow_empty", "model", "thinking_level", "read_only", "task_file_write", "inputs", "markdown_input", "images", "image_policy"); e != nil {
		return record{}, "", e
	}
	if raw, ok := body["project_id"]; ok && raw != project {
		return record{}, "", bad(422, "仅支持当前独立工作区")
	}
	if v := body["model"]; v != nil && v != "" && v != model {
		return record{}, "", bad(422, "未启用此模型")
	}
	settings := o(body["settings"])
	if v := body["settings"]; v != nil && settings == nil {
		return record{}, "", bad(400, "settings 必须为对象")
	}
	if e := checkedKeys(settings, "plan_mode", "goal_mode", "read_only", "task_file_write", "thinking_level", "subagents_enabled", "allow_browser"); e != nil {
		return record{}, "", e
	}
	for _, k := range []string{"plan_mode", "goal_mode", "task_file_write", "subagents_enabled", "allow_browser"} {
		if v, ok := settings[k]; ok {
			if _, ok := v.(bool); !ok {
				return record{}, "", bad(400, "设置须为布尔值")
			}
		}
	}
	preset := s(body["preset"])
	if preset == "" {
		preset = "collaborate"
	}
	switch preset {
	case "collaborate", "plan", "goal", "review", "research", "operate", "document":
	default:
		return record{}, "", bad(400, "未知任务方式")
	}
	text, p, g, sw := modes(s(body["prompt"]))
	if sw {
		return record{}, "", bad(400, "/swarm 只在桌面端可用")
	}
	inputs, md, ierr := collectInputs(body)
	if ierr != nil {
		return record{}, "", ierr
	}
	ims, forceImg, ie := uploadRequest(body)
	if ie != nil {
		return record{}, "", ie
	}
	if len(ims) > 0 && text == "" && md == "" {
		text = "请查看附件图片。"
	}
	if jsLen(text) > 16000 || text == "" && md == "" && (p || g || len(inputs) == 0 && body["allow_empty"] != true) {
		return record{}, "", bad(400, "任务描述不能为空或过长")
	}
	scope, e := ro(settings["read_only"], true)
	if e != nil {
		return record{}, "", e
	}
	if val, ok := body["read_only"]; ok {
		t, e := ro(val, true)
		if e != nil {
			return record{}, "", e
		}
		if _, ok := settings["read_only"]; ok && t != scope {
			return record{}, "", bad(400, "只读设置冲突")
		}
		scope = t
	}
	write := true
	if v, ok := settings["task_file_write"].(bool); ok {
		write = v
	}
	if v, ok := body["task_file_write"]; ok {
		b, yes := v.(bool)
		if !yes {
			return record{}, "", bad(400, "无效任务写权限")
		}
		if _, yes := settings["task_file_write"]; yes && b != write {
			return record{}, "", bad(400, "任务写权限冲突")
		}
		write = b
	}
	sid := s(body["session_id"])
	if q, ok := body["request_id"]; ok {
		if !reqID.MatchString(s(q)) {
			return record{}, "", bad(400, "请求编号无效")
		}
		sid = "task-" + s(q)
	}
	if sid == "" {
		sid = id("task-")
	}
	if !validID.MatchString(sid) {
		return record{}, "", bad(400, "会话编号无效")
	}
	title := strings.TrimSpace(s(body["title"]))
	if title == "" {
		title = inputTitle(text, inputs, md)
	}
	tr := []rune(title)
	if len(tr) > 80 {
		title = string(tr[:80])
	}
	if title == "" {
		title = "新对话"
	}
	raw, _ := json.Marshal(body)
	hash := fmt.Sprintf("%x", sha256.Sum256(raw))
	display := ""
	if md != "" {
		text, display = markdownInstruction(text, md)
	}
	return record{pendingImages: ims, forceImages: forceImg, Inputs: inputs, FirstInputDisplay: display, ID: sid, Project: project, Title: title, Preset: preset, Model: model, State: "idle", Plan: p || settings["plan_mode"] == true || preset == "plan", Goal: g || settings["goal_mode"] == true || preset == "goal", SessionRO: scope == "session", TurnRO: scope == "turn", TaskWrite: write, TurnWrite: write, DisableChildren: settings["subagents_enabled"] == false, BrowserEnabled: settings["allow_browser"] == true, Created: now(), Updated: now(), Files: map[string]file{}, Actions: map[string]bool{}, Turns: map[string]string{}, RequestHash: hash}, text, nil
}
func planning(r record) bool { return r.Plan && r.Approved == nil }
func current(r record, b *binding, plan bool) bool {
	if b == nil {
		return false
	}
	f, ok := r.Files[b.Name]
	return ok && f.ID == b.File && f.Artifact == b.ID && f.Version == b.Version && f.Version > 0 && len(f.LatestDigest) == 64 && (!plan || f.Name == "计划.md" && f.LatestDigest == fmt.Sprintf("%x", sha256.Sum256([]byte(f.Content))))
}
func version(v any) (int, bool) {
	switch n := v.(type) {
	case float64:
		if n == float64(int(n)) && n >= 1 && n <= 2147483647 {
			return int(n), true
		}
	case int:
		if n >= 1 {
			return n, true
		}
	}
	return 0, false
}
func bindingMatches(b *binding, m M) bool {
	n, ok := version(m["version"])
	return b != nil && ok && s(m["artifact_id"]) == b.ID && n == b.Version
}
func contentText(v any) string {
	if t, ok := v.(string); ok {
		return t
	}
	var b strings.Builder
	if a, ok := v.([]any); ok {
		for _, x := range a {
			if m := o(x); m["type"] == "text" {
				b.WriteString(s(m["text"]))
			}
		}
	}
	return b.String()
}
func newMessage(r *record, who, text string) M {
	next := 1
	if n := len(r.Messages); n > 0 {
		next = seq(r.Messages[n-1]["seq"]) + 1
	}
	m := M{"session_id": r.ID, "seq": next, "speaker": who, "kind": who, "content": text, "ts": now(), "meta": M{"turn_id": r.Active}}
	r.Messages = append(r.Messages, m)
	return m
}

type journal struct {
	srv      *Server
	sid, tid string
	stopExt  func()
}

func (j journal) Begin(ctx context.Context, tid string) error {
	v := j.srv
	v.mu.Lock()
	defer v.mu.Unlock()
	v.quiesce(j.sid)
	r := v.records[j.sid]
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if tid != j.tid || r.Active != tid || r.Turns[tid] != "queued" {
		return errors.New("turn not reserved or already begun")
	}
	return v.writeOutside(j.sid, func(r *record) error {
		r.Turns[tid] = "running"
		r.State = "running"
		return nil
	})
}
func (j journal) History(ctx context.Context) ([]M, error) {
	v := j.srv
	v.mu.Lock()
	defer v.mu.Unlock()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	r := clone(v.records[j.sid])
	if len(r.Compactions) == 0 {
		return r.History, nil
	}
	ss, e := contextSnapshot(r)
	return ss.Messages, e
}
func (j journal) Append(ctx context.Context, tid string, messages []M) error {
	v := j.srv
	v.mu.Lock()
	defer v.mu.Unlock()
	v.quiesce(j.sid)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	r := v.records[j.sid]
	if tid != j.tid || r.Active != tid || r.Turns[tid] != "running" {
		return errors.New("stale turn")
	}
	var titleText string
	err := v.writeOutside(j.sid, func(r *record) error {
		for _, msg := range messages {
			m := msg
			refs, _ := m["af_local_images"].([]imageRef)
			if len(refs) > 0 {
				m = M{}
				for k, x := range msg {
					if k != "af_local_images" {
						m[k] = x
					}
				}
				for i := range refs {
					refs[i].Msg = len(r.History)
					r.ImageRefs = append(r.ImageRefs, refs[i])
				}
			}
			r.History = append(r.History, m)
			if m["role"] == "user" && m["synthetic"] != true {
				visible := contentText(m["content"])
				if r.FirstInputTurn == tid && r.FirstInputDisplay != "" {
					visible = r.FirstInputDisplay
					r.FirstInputDisplay = ""
					r.FirstInputTurn = ""
				}
				if r.Aux.AutoName && concrete(visible) {
					titleText = visible
				}
				u := newMessage(r, "user", visible)
				if len(refs) > 0 {
					ims := []M{}
					for _, ref := range refs {
						ims = append(ims, ref.public())
					}
					o(u["meta"])["images"] = ims
				}
			}
		}
		r.Updated = now()
		return nil
	})
	if err == nil && titleText != "" {
		v.queueTitle(j.sid, tid, titleText)
	}
	return err
}
func (j journal) End(ctx context.Context, tid string, result turn.Result) error {
	if j.stopExt != nil {
		// Reclaim external worker processes and temporary profiles before
		// committing r.Active="" so callers observing busy=false never race
		// with still-running helpers.
		j.stopExt()
	}
	v := j.srv
	v.mu.Lock()
	defer v.mu.Unlock()
	v.quiesce(j.sid)
	r := clone(v.records[j.sid])
	if tid != j.tid || r.Active != tid || r.Turns[tid] != "running" {
		return errors.New("turn already terminal")
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	r.Turns[tid] = result.Status
	text := result.Text
	if result.Status == "max_steps" {
		text = strings.TrimSpace(text + "\n\n" + stepLimitRecap(r.History, mainMaxSteps))
	}
	msg := newMessage(&r, "assistant", text)
	r.State = "idle"
	r.Error = ""
	if result.Status != "completed" && result.Status != "aborted" {
		r.State = "attention"
		r.Error = result.Error
		if r.Error == "max_steps" {
			r.Error = fmt.Sprintf("已达到单回合最大步数上限（%d 步），请直接发送「继续」接着执行。", mainMaxSteps)
		}
	} else if result.Status == "completed" && v.verified(r, r.Pending, planning(r)) && (planning(r) || r.DeliveryTurn == tid && (r.Plan || r.Goal || r.ReviewRequested)) {
		r.State = "ready"
	}
	if r.State != "ready" {
		r.Pending = nil
	}
	if r.Board != nil && r.Board.Status == "running" {
		if result.Status == "aborted" {
			r.Board.settle("stopped", "用户停止协作")
		} else {
			r.Board.settle("failed", "本回合没有经独立验证者确认收尾")
			r.State = "attention"
			if r.Error != "" {
				r.Error = "协作未完成验收（" + r.Error + "）"
			} else {
				r.Error = "协作未完成验收"
			}
		}
	}
	if meta := o(msg["meta"]); meta != nil {
		if result.MS > 0 {
			meta["ms"] = result.MS
		}
		if result.Model != "" {
			meta["model"] = result.Model
		}
		if result.Aborted {
			meta["aborted"] = true
		}
		if r.Error != "" {
			meta["error"] = r.Error
		}
	}
	v.closeFS(r.Board, false)
	r.Active = ""
	r.TurnRO = false
	r.TurnWrite = r.TaskWrite
	r.Updated = now()
	if v.terminalSink != nil {
		return v.commitTerminal(r, tid)
	}
	return v.save(r)
}
func sortedIDs(rs map[string]record) []string {
	ids := make([]string, 0, len(rs))
	for k := range rs {
		ids = append(ids, k)
	}
	sort.Slice(ids, func(i, j int) bool {
		a, b := rs[ids[i]], rs[ids[j]]
		if a.Updated == b.Updated {
			return a.ID < b.ID
		}
		return a.Updated > b.Updated
	})
	return ids
}

// stepLimitRecap tells the user what the turn got done before it hit the step
// limit. Most steps are silent tool calls, so without it the reply shows only
// the opening sentence and the turn looks like it failed at once.
func stepLimitRecap(history []M, steps int) string {
	start := 0
	for i := len(history) - 1; i >= 0; i-- {
		if history[i]["role"] == "user" {
			start = i + 1
			break
		}
	}
	counts := map[string]int{}
	var order, files []string
	seen := map[string]bool{}
	failed, calls := 0, 0
	lastNote := ""
	for _, m := range history[start:] {
		switch m["role"] {
		case "assistant":
			var blocks []any
			switch c := m["content"].(type) {
			case []any:
				blocks = c
			case []M:
				for _, x := range c {
					blocks = append(blocks, x)
				}
			}
			for _, b := range blocks {
				bl := o(b)
				switch bl["type"] {
				case "tool_call":
					name := s(bl["name"])
					calls++
					if counts[name] == 0 {
						order = append(order, name)
					}
					counts[name]++
					if name == "write" || name == "edit" {
						if p := s(o(bl["args"])["path"]); p != "" && !seen[p] {
							seen[p] = true
							files = append(files, filepath.Base(filepath.FromSlash(strings.ReplaceAll(p, "\\", "/"))))
						}
					}
				case "text":
					if t := strings.TrimSpace(s(bl["text"])); t != "" {
						lastNote = t
					}
				}
			}
		case "tool":
			if m["isError"] == true {
				failed++
			}
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "—— 本回合用满 %d 步后暂停 ——\n", steps)
	if calls > 0 {
		parts := make([]string, 0, len(order))
		for _, n := range order {
			parts = append(parts, fmt.Sprintf("%s ×%d", n, counts[n]))
		}
		fmt.Fprintf(&b, "已调用工具 %d 次：%s", calls, strings.Join(parts, "、"))
		if failed > 0 {
			fmt.Fprintf(&b, "（其中 %d 次出错）", failed)
		}
		b.WriteString("。\n")
	}
	if len(files) > 0 {
		if len(files) > 8 {
			files = append(files[:8], fmt.Sprintf("等 %d 个", len(files)))
		}
		fmt.Fprintf(&b, "已写入或修改：%s。\n", strings.Join(files, "、"))
	}
	if r := []rune(lastNote); len(r) > 0 {
		if len(r) > 160 {
			lastNote = string(r[:160]) + "…"
		}
		fmt.Fprintf(&b, "最近进展：%s\n", lastNote)
	}
	b.WriteString("发送「继续」会从这里接着做，已完成的工作不会重来。")
	return b.String()
}
