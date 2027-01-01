// Package turn drives a single transactional model/tool turn on one selected
// execution path. It has no network credentials, disk root or model of its own.
package turn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"agentfusion/native/internal/kernel/usage"
)

type Object = map[string]any
type Scope struct {
	SessionID, TurnID, Cwd string
	Step                   int
}
type StreamFunc func(context.Context, Object, func(Object) error) error
type BatchFunc func(context.Context, []Object, Scope) ([]Object, error)
type PrepareFunc func(context.Context, Object) (Object, error)

// Journal is scoped to one session. Begin must reject a reused/in-flight ID;
// End is an idempotent terminal update. Append must persist a whole message
// batch or none. A failed writer is not automatically retried by this package.
type Journal interface {
	Begin(context.Context, string) error
	History(context.Context) ([]Object, error)
	Append(context.Context, string, []Object) error
	End(context.Context, string, Result) error
}
type Result struct {
	TurnID      string      `json:"turnId"`
	Status      string      `json:"status"`
	Steps       int         `json:"steps"`
	Text        string      `json:"text"`
	PartialText string      `json:"partialText,omitempty"`
	Segments    []string    `json:"segments"`
	ToolsUsed   []string    `json:"toolsUsed"`
	ToolCalls   []Object    `json:"toolCalls"`
	Aborted     bool        `json:"aborted"`
	Error       string      `json:"error,omitempty"`
	Usage       usage.Usage `json:"usage"`
	UsageRaw    any         `json:"usageRaw,omitempty"`
	Model       string      `json:"model"`
	MS          int64       `json:"ms"`
	// UnconsumedSteer holds steering text accepted while the turn ran but never
	// delivered to the model because the turn ended first (error, stop, limit).
	UnconsumedSteer []string `json:"unconsumedSteer,omitempty"`
}
type Runner struct {
	Store   Journal
	Stream  StreamFunc
	Execute BatchFunc
	Prepare PrepareFunc
	// Optional early validation of the new user message, before persisting it.
	ValidateInput                                                     func(Object) error
	ModelID, SessionID, Cwd, System, ThinkingLevel, FinalReportPrompt string
	Specs                                                             []any
	// Zero chooses the Node-compatible default; negative disables a retry/continue limit.
	MaxSteps, MaxRetries, MaxAutoContinue, MaxAnnouncedContinues int
	RetryDelay, InactivityTimeout                                time.Duration
	Now                                                          func() time.Time
	once                                                         sync.Once
	gate                                                         chan struct{}
	mu                                                           sync.Mutex
	abort                                                        context.CancelCauseFunc
	steer                                                        []string
	steerClosed                                                  bool
}

func (r *Runner) clock() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}
func (r *Runner) Abort(reason string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.abort == nil {
		return false
	}
	if reason == "" {
		reason = "turn aborted"
	}
	r.abort(errors.New(reason))
	return true
}
func (r *Runner) Steer(s string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.abort == nil || r.steerClosed || strings.TrimSpace(s) == "" {
		return false
	}
	r.steer = append(r.steer, s)
	return true
}

// closeSteerIfIdle closes the steering window unless text is waiting, in one
// critical section with Steer: a steer either lands before the close (and the
// turn continues to deliver it) or is refused. It never silently disappears.
func (r *Runner) closeSteerIfIdle() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.steer) > 0 {
		return false
	}
	r.steerClosed = true
	return true
}

// closeSteer closes the window and returns what was accepted but not delivered.
func (r *Runner) closeSteer() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.steerClosed = true
	q := r.steer
	r.steer = nil
	return q
}
func (r *Runner) drain() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	q := r.steer
	r.steer = nil
	return q
}
func (r *Runner) hasSteering() bool { r.mu.Lock(); defer r.mu.Unlock(); return len(r.steer) > 0 }
func limit(v, def int) int {
	if v == 0 {
		return def
	}
	return max(0, v)
}
func str(v any) string { s, _ := v.(string); return s }
func obj(v any) Object { o, _ := v.(map[string]any); return o }
func arr(v any) []any {
	switch a := v.(type) {
	case []any:
		return a
	case []Object:
		b := make([]any, len(a))
		for i, v := range a {
			b[i] = v
		}
		return b
	}
	return nil
}
func copyObj(m Object) Object {
	a := Object{}
	for k, v := range m {
		a[k] = v
	}
	return a
}
func blocks(v any) []any {
	if s, ok := v.(string); ok {
		if s == "" {
			return []any{}
		}
		return []any{Object{"type": "text", "text": s}}
	}
	if o := obj(v); o != nil {
		return []any{o}
	}
	out := []any{}
	for _, b := range arr(v) {
		if obj(b) != nil {
			out = append(out, b)
		}
	}
	return out
}
func plain(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	var b strings.Builder
	for _, x := range arr(v) {
		m := obj(x)
		if m["type"] == "text" {
			b.WriteString(str(m["text"]))
		}
	}
	return b.String()
}
func us(v any) usage.Usage {
	if a, ok := v.(usage.Usage); ok {
		return a
	}
	var u usage.Usage
	raw, _ := json.Marshal(v)
	_ = json.Unmarshal(raw, &u)
	return u
}
func capText(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

const continuePrompt = "请从上次中断处继续。"
const announcePrompt = "你的消息宣布了下一步，但没有调用工具，所以那一步没有发生。现在用工具把它执行；如果确实没有剩余工作，用一句话说明。"
const truncatePrompt = "上一个工具调用的参数在输出中途被截断，未执行。请重新发出完整的调用；若参数过大，请拆成多次较小的调用（例如分段写入）。"
const stopTruncatePrompt = "工具调用参数连续两次被截断，已停止重试。请不要再发送该大参数调用：改用分段 / 引用文件的方式，或直接说明未能完成的步骤。"

var announce = regexp.MustCompile("(?i)^(我|让我)(这就|马上|立刻|立即|现在|先|来|去|开始|接着|继续)|^让我|^正在|^稍等|^(let me|let's|i'll|i will|i'm going to|i am going to|going to)")
var exclude = regexp.MustCompile("(?i)如果|要是|的话|是否|要不要|\\bif\\s|whether|would you|should i|want me|先到这|先这样|先停|盯着|关注|留意|等你|让我知道")

func announced(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return false
	}
	trim := strings.TrimRight(s, " *\x60\t\n")
	if strings.HasSuffix(trim, "?") || strings.HasSuffix(trim, "？") {
		return false
	}
	sentences := strings.FieldsFunc(strings.TrimRight(s, "。.!！"), func(c rune) bool { return strings.ContainsRune("。！？!?\n", c) })
	last := s
	if len(sentences) > 0 {
		last = sentences[len(sentences)-1]
	}
	if exclude.MatchString(last) {
		return false
	}
	if strings.HasSuffix(trim, ":") || strings.HasSuffix(trim, "：") {
		return true
	}
	clauses := strings.FieldsFunc(last, func(c rune) bool { return strings.ContainsRune("，,；;：:", c) })
	if len(clauses) > 0 {
		last = clauses[len(clauses)-1]
	}
	return announce.MatchString(strings.TrimSpace(last))
}
func prepareBatch(msg Object, turnID string, step int) ([]any, []Object, error) {
	content, calls := []any{}, []Object{}
	ids := map[string]bool{}
	for _, x := range blocks(msg["content"]) {
		b := obj(x)
		if b["type"] != "tool_call" {
			content = append(content, x)
			continue
		}
		if msg["stopReason"] == "length" {
			return nil, nil, errors.New("工具调用被截断")
		}
		if len(calls) >= 32 {
			return nil, nil, errors.New("单步工具调用超过 32 个")
		}
		id := strings.TrimSpace(str(b["id"]))
		if id == "" {
			id = fmt.Sprintf("call_%s_%d_%d", turnID, step, len(calls))
		}
		if ids[id] {
			return nil, nil, errors.New("工具调用 ID 重复")
		}
		ids[id] = true
		name := strings.TrimSpace(str(b["name"]))
		if name == "" {
			return nil, nil, errors.New("缺少工具名")
		}
		a := obj(b["args"])
		if _, exists := b["args"]; !exists {
			a = Object{}
		}
		if a == nil || str(b["argumentsError"]) != "" {
			return nil, nil, fmt.Errorf("第 %d 个工具 %s 的参数必须是完整的 JSON 对象", len(calls)+1, capText(name, 80))
		}
		call := copyObj(b)
		call["id"], call["name"], call["args"] = id, name, a
		calls = append(calls, Object{"id": id, "name": name, "args": a})
		content = append(content, call)
	}
	if len(calls) == 0 && msg["stopReason"] == "tool_calls" {
		return nil, nil, errors.New("模型没有返回完整的工具调用")
	}
	return content, calls, nil
}
