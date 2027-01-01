package sessionflow

import (
	"agentfusion/native/internal/kernel/turn"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

var validID = regexp.MustCompile("^[a-zA-Z0-9_-]{1,80}$")
var reqID = regexp.MustCompile("^[a-f0-9]{32}$")
var commands = regexp.MustCompile("(?i)^/(plan|goal)(?:\\s+|$)")
var reviewUser = regexp.MustCompile("(?i)(?:完成后|交付后?|生成后?|修改后?|更新后?|做完后?|给我|交给我|等我|提交|供我?)(?:请|来|再)?(?:审阅|验收|评审|复核|确认|把关)|待我?(?:审阅|验收)|请验收|验收确认|给我把好关|帮我把?关")
var reviewAgent = regexp.MustCompile("(?i)(?:请你?|帮我|帮忙)(?:审查|审阅|审读|复核|复查|评审|review)(?:一下|下|这|该|那|上面|当前|附件|资料|文档|代码|文件|报告)")
var reviewOther = regexp.MustCompile("(?i)审阅|审查|审读|复核|复查|验收|评审|给我把好关|帮我把?关|cross[- ]?check|\\breview\\b")

func review(q string) bool {
	return reviewUser.MatchString(q) || !reviewAgent.MatchString(q) && reviewOther.MatchString(q)
}
func modes(raw string) (text string, plan, goal bool) {
	text = strings.TrimSpace(raw)
	for {
		m := commands.FindStringSubmatch(text)
		if len(m) == 0 {
			break
		}
		if strings.EqualFold(m[1], "plan") {
			plan = true
		} else {
			goal = true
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
	if e := checkedKeys(body, "request_id", "session_id", "preset", "title", "project_id", "settings", "prompt", "allow_empty", "model", "thinking_level", "read_only", "task_file_write", "inputs", "markdown_input"); e != nil {
		return record{}, "", e
	}
	if raw, ok := body["project_id"]; ok && raw != "pilot-project" {
		return record{}, "", bad(422, "仅支持独立试验项目")
	}
	if v := body["model"]; v != nil && v != "" && v != "pilot-chat" {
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
	text, p, g := modes(s(body["prompt"]))
	inputs, md, ierr := collectInputs(body)
	if ierr != nil {
		return record{}, "", ierr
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
	return record{Inputs: inputs, FirstInputDisplay: display, ID: sid, Project: "pilot-project", Title: title, Preset: preset, Model: "pilot-chat", State: "idle", Plan: p || settings["plan_mode"] == true || preset == "plan", Goal: g || settings["goal_mode"] == true || preset == "goal", SessionRO: scope == "session", TurnRO: scope == "turn", TaskWrite: write, TurnWrite: write, DisableChildren: settings["subagents_enabled"] == false, BrowserEnabled: settings["allow_browser"] == true, Created: now(), Updated: now(), Files: map[string]file{}, Actions: map[string]bool{}, Turns: map[string]string{}, RequestHash: hash}, text, nil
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
	m := M{"session_id": r.ID, "seq": len(r.Messages) + 1, "speaker": who, "kind": who, "content": text, "ts": now(), "meta": M{"turn_id": r.Active}}
	r.Messages = append(r.Messages, m)
	return m
}

type journal struct {
	srv      *Server
	sid, tid string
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
	return v.writeOutside(j.sid, func(r *record) error {
		r.History = append(r.History, messages...)
		for _, m := range messages {
			if m["role"] == "user" && m["synthetic"] != true {
				visible := contentText(m["content"])
				if r.FirstInputTurn == tid && r.FirstInputDisplay != "" {
					visible = r.FirstInputDisplay
					r.FirstInputDisplay = ""
					r.FirstInputTurn = ""
				}
				newMessage(r, "user", visible)
			}
		}
		r.Updated = now()
		return nil
	})
}
func (j journal) End(ctx context.Context, tid string, result turn.Result) error {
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
	newMessage(&r, "assistant", result.Text)
	r.State = "idle"
	r.Error = ""
	if result.Status != "completed" && result.Status != "aborted" {
		r.State = "attention"
		r.Error = result.Error
	} else if result.Status == "completed" && v.verified(r, r.Pending, planning(r)) && (planning(r) || r.DeliveryTurn == tid && (r.Plan || r.Goal || r.ReviewRequested)) {
		r.State = "ready"
	}
	if r.State != "ready" {
		r.Pending = nil
	}
	r.Active = ""
	r.TurnRO = false
	r.TurnWrite = r.TaskWrite
	r.Updated = now()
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
