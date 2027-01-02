// Package execution owns scoped, capability-based tool dispatch. No default
// shell, desktop controller, plugin, or implicit fallback is registered.
package execution

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

type M = map[string]any

// Request is created by the host-facing executor, not taken from provider metadata.
type Request struct {
	SessionID, CallID, Name, Nonce string
	Args                           M
	// Step is the model step the call belongs to (see WithStep). Call IDs are
	// only unique within one step: many backends restart at call_0 each step.
	Step int
}

// Refusal is a Guard error whose Reason is shown to the model.
type Refusal struct{ Reason string }

func (r *Refusal) Error() string { return r.Reason }

type stepKey struct{}

// WithStep tags ctx with the model step whose tool calls run under it.
func WithStep(ctx context.Context, step int) context.Context {
	return context.WithValue(ctx, stepKey{}, step)
}

// StepOf returns the step WithStep recorded, or 0.
func StepOf(ctx context.Context) int { n, _ := ctx.Value(stepKey{}).(int); return n }

// replayKey identifies one side effect: the same call ID in another step is a
// different call; the same ID twice in one step is a replay.
func replayKey(r Request) string { return fmt.Sprintf("%d\x1f%s", r.Step, r.CallID) }

type Decision struct {
	SessionID, CallID, Nonce string
	Allow                    bool
}
type Foreground struct {
	Description string
	Parameters  M
	Validate    func(M) error
	Run         func(context.Context, Request) (string, error)
}
type Config struct {
	Root, SessionID         string
	Allowed, ProtectedPaths []string
	ReadOnly                bool
	// Authorize is called on every mutation before execution, including again
	// after a human decision. No authorizer means no write/foreground capability.
	Authorize               func(context.Context, Request) bool
	RequireFileApproval     bool
	Approve                 func(context.Context, Request) (Decision, error)
	Foreground              map[string]Foreground
	BeforeWrite, AfterWrite func(context.Context, Request) error
	// Guard runs on every mutation before approval (scope rules such as a
	// swarm member's owned files). Return a *Refusal to explain the refusal.
	Guard func(context.Context, Request) error
	// Journal must reserve an ID durably before a side effect in a recoverable
	// host. Return an error for pending, completed or unknown duplicate outcomes.
	Journal func(context.Context, Request) error
	// RenderPDF optionally renders 1-indexed PDF pages into PNG images for
	// read_document(mode="render") when a multimodal model needs to inspect
	// formulas, charts, or scanned pages.
	RenderPDF func(ctx context.Context, pdfBytes []byte, startPage, endPage, width int) (totalPages int, pngs [][]byte, err error)
}
type Executor struct {
	cfg         Config
	root        *os.Root
	base        string
	allowed     map[string]bool
	protected   []string
	gate        sync.RWMutex
	seen        map[string]bool
	last        [32]byte
	lastSet     bool
	compiled    map[string]*Validator
	deniedSig   [32]byte
	deniedCount int
}

func New(cfg Config) (*Executor, error) {
	if cfg.SessionID == "" || cfg.Root == "" || !filepath.IsAbs(cfg.Root) {
		return nil, errors.New("an explicit session and absolute workspace are required")
	}
	base, e := filepath.EvalSymlinks(cfg.Root)
	if e != nil {
		return nil, e
	}
	root, e := os.OpenRoot(base)
	if e != nil {
		return nil, e
	}
	x := &Executor{cfg: cfg, base: base, root: root, allowed: map[string]bool{}, seen: map[string]bool{}}
	x.compiled = map[string]*Validator{}
	for _, n := range []string{"read", "read_document", "write", "edit", "ls", "grep", "find"} {
		v, e := CompileSchema(schema(n))
		if e != nil {
			root.Close()
			return nil, e
		}
		x.compiled[n] = v
	}
	x.cfg.ProtectedPaths = append([]string(nil), cfg.ProtectedPaths...)
	x.cfg.Foreground = map[string]Foreground{}
	for name, t := range cfg.Foreground {
		if t.Validate == nil || t.Run == nil || t.Parameters == nil || builtin(name) {
			root.Close()
			return nil, errors.New("invalid foreground tool registration")
		}
		v, e := CompileSchema(t.Parameters)
		if e != nil {
			root.Close()
			return nil, e
		}
		x.compiled[name] = v
		t.Parameters, _ = copyObject(t.Parameters)
		x.cfg.Foreground[name] = t
	}
	for _, name := range cfg.Allowed {
		x.allowed[name] = true
	}
	for _, p := range cfg.ProtectedPaths {
		rel, e := x.relative(p)
		if e != nil {
			root.Close()
			return nil, errors.New("invalid protected path")
		}
		x.protected = append(x.protected, strings.ToLower(filepath.ToSlash(rel)))
	}
	return x, nil
}

// BeginTurn resets transient repetition detection only, never the session's effect IDs.
func (x *Executor) BeginTurn() {
	x.gate.Lock()
	defer x.gate.Unlock()
	x.lastSet = false
	x.deniedCount = 0
}
func (x *Executor) Close() error { return x.root.Close() }
func builtin(n string) bool      { return n == "write" || n == "edit" || safe(n) }
func safe(n string) bool {
	return n == "read" || n == "read_document" || n == "ls" || n == "grep" || n == "find"
}

var builtinDescriptions = map[string]string{
	"read":          "读取工作区文件（支持纯文本按行分页，也自动提取 PDF、DOCX、PPTX、XLSX、ZIP 文字内容）。",
	"read_document": "专门读取 PDF、DOCX、PPTX、XLSX、ZIP 压缩包：支持按页分页（start_page/end_page）、用 entry 读取 ZIP 内指定文件或 XLSX 指定工作表；对扫描件或含大量公式图表的 PDF 可传 mode=\"render\" 渲染页面图像（每次最多 4 页）供视觉模型直接查看。",
	"ls":            "列出工作区目录中的文件与子目录。",
	"grep":          "在工作区文本文件中按正则或字面量检索内容。",
	"find":          "按文件名模式（glob）在工作区递归查找文件。",
	"write":         "创建或覆盖工作区内的 UTF-8 文本文件。",
	"edit":          "在工作区文本文件中按精确匹配局部替换内容。",
}

func (x *Executor) Specs() []M {
	var names []string
	for n := range x.allowed {
		if (builtin(n) || x.cfg.Foreground[n].Run != nil) && (!x.cfg.ReadOnly || safe(n)) && (safe(n) || x.cfg.Authorize != nil) {
			if !builtin(n) && x.cfg.Approve == nil {
				continue
			}
			names = append(names, n)
		}
	}
	sort.Strings(names)
	out := make([]M, 0, len(names))
	for _, n := range names {
		p := schema(n)
		d := builtinDescriptions[n]
		if d == "" {
			d = n
		}
		if !builtin(n) {
			t := x.cfg.Foreground[n]
			p = t.Parameters
			d = t.Description
		}
		clone, _ := copyObject(p)
		out = append(out, M{"name": n, "description": d, "parameters": clone})
	}
	return out
}
func copyObject(o M) (M, error) {
	clone, e := freeze(o)
	if e != nil || !lossless(clone) {
		return nil, errors.New("object cannot be represented losslessly")
	}
	m, ok := clone.(M)
	if !ok {
		return nil, errors.New("expected object")
	}
	return m, nil
}
func cloned(r Request) Request { r.Args, _ = copyObject(r.Args); return r }

var hints = map[string]string{"arguments": "按字段约束更正参数后再调用。", "permission": "请遵守权限限制，等待授权或汇报阻碍，勿绕过审批。", "not_found": "先用只读查询确认资源标识、路径或工作目录。", "environment": "检查运行环境、工作目录和依赖，或改用可用工具。", "unavailable": "核对本轮可用工具名称与用途。", "aborted": "操作已取消，停止重试。", "execution": "检查上次输出并调整方案。", "loop": "参考之前的调用结果，勿原样重试。"}

func result(id, n, text string) M {
	return M{"toolCallId": id, "toolName": n, "isError": false, "content": []any{M{"type": "text", "text": text}}}
}
func fail(id, n, kind, text string, blocked, executed bool) M {
	out := result(id, n, text)
	out["isError"] = true
	if blocked {
		out["blocked"] = true
	}
	hint := hints[kind]
	if executed && !safe(n) {
		hint = "可能已部分生效，先核实当前状态，勿盲目重放。" + hint
	}
	out["recovery"] = M{"kind": kind, "executed": executed, "hint": hint}
	return out
}
func failure(r Request, kind, text string, executed bool) M {
	return fail(r.CallID, r.Name, kind, text, false, executed)
}
func denied(r Request, kind, text string) M { return fail(r.CallID, r.Name, kind, text, true, false) }
func cancelled(r Request) M                 { return denied(r, "aborted", "已中止") }
func (x *Executor) authorized(ctx context.Context, r Request) bool {
	return ctx.Err() == nil && x.cfg.Authorize != nil && x.cfg.Authorize(ctx, cloned(r))
}
func idof(v any) string { s, _ := v.(string); return strings.TrimSpace(s) }

// Execute uses the explicit session's scope; model-provided cwd, readonly,
// policy and approver fields are never treated as authority.
func (x *Executor) Execute(ctx context.Context, call M) (ret M) {
	started := time.Now()
	r := Request{Name: idof(call["name"]), CallID: idof(call["id"]), SessionID: x.cfg.SessionID, Step: StepOf(ctx)}
	if r.CallID == "" {
		r.CallID = idof(call["callId"])
	}
	defer func() {
		if recover() != nil {
			ret = failure(r, "execution", "工具执行失败，请核对状态，勿盲目重放。", true)
		}
		ret["durationMs"] = time.Since(started).Milliseconds()
	}()
	if !x.allowed[r.Name] || (!builtin(r.Name) && x.cfg.Foreground[r.Name].Run == nil) {
		return denied(r, "unavailable", "工具不可用："+r.Name)
	}
	if ctx.Err() != nil {
		return cancelled(r)
	}
	readonly := safe(r.Name)
	if !readonly && x.cfg.ReadOnly {
		return denied(r, "permission", "当前会话为只读约束，禁止执行变更类工具 "+r.Name+"。")
	}
	raw, exists := call["args"]
	args, ok := raw.(map[string]any)
	if !exists {
		args = M{}
		ok = true
	}
	if !ok || args == nil || call["argumentsError"] != nil {
		return failure(r, "arguments", "参数必须是完整的 JSON 对象", false)
	}
	var e error
	r.Args, e = copyObject(args)
	if e != nil {
		return failure(r, "arguments", "参数无法进行无损 JSON 校验", false)
	}
	if builtin(r.Name) {
		// Exactly the registered edit builtin accepts the legacy pair.
		if r.Name == "edit" {
			if err := validate(r.Name, r.Args); err != nil {
				return failure(r, "arguments", err.Error(), false)
			}
		}
		r.Args, e = x.compiled[r.Name].Check(r.Args, true)
		if e != nil {
			return failure(r, "arguments", e.Error(), false)
		}
		if e = validate(r.Name, r.Args); e != nil {
			return failure(r, "arguments", e.Error(), false)
		}
		if e = x.validatePath(r); e != nil {
			return denied(r, "permission", "路径不在允许范围内或为受保护输入")
		}
	} else {
		r.Args, e = x.compiled[r.Name].Check(r.Args, true)
		if e != nil {
			return failure(r, "arguments", e.Error(), false)
		}
		if e = x.cfg.Foreground[r.Name].Validate(cloned(r).Args); e != nil {
			// Validators are host code and phrase their errors about fields,
			// never echoing argument values, so the reason is safe to return.
			// Without it the model guesses (e.g. "the policy blocks browsers")
			// and abandons a correct plan.
			return failure(r, "arguments", "参数校验失败："+boundedReason(e.Error()), false)
		}
	}
	if readonly {
		x.gate.RLock()
		defer x.gate.RUnlock()
		if ctx.Err() != nil {
			return cancelled(r)
		}
		return x.file(ctx, r)
	}
	if r.CallID == "" || len(r.CallID) > 512 {
		return failure(r, "arguments", "产生副作用的调用需要有效的调用 ID", false)
	}
	if !x.authorized(ctx, r) {
		return denied(r, "permission", "工具调用被拒绝：未获授权")
	}
	// Guard refuses out-of-scope mutations before a human is asked; its
	// Refusal reason is shown to the model so it can correct course.
	if x.cfg.Guard != nil {
		if e := x.cfg.Guard(ctx, cloned(r)); e != nil {
			reason := "工具调用被拒绝：超出允许范围。"
			var rf *Refusal
			if errors.As(e, &rf) && rf.Reason != "" {
				reason = "工具调用被拒绝：" + rf.Reason
			}
			return denied(r, "permission", reason)
		}
	}
	b, _ := json.Marshal([]any{r.Name, r.Args})
	sig := sha256.Sum256(b)
	fg := x.cfg.Foreground[r.Name]
	// refuse reports why this mutation may not run, given the gate state. It is
	// evaluated before a human is asked and again once the gate is held.
	refuse := func() M {
		if x.seen[replayKey(r)] {
			return denied(r, "loop", "此调用 ID 已开始执行，拒绝重放，请核对执行结果。")
		}
		if len(x.seen) >= 4096 {
			return denied(r, "loop", "会话副作用记录已达上限，需先结算当前会话。")
		}
		if builtin(r.Name) && x.lastSet && sig == x.last {
			return denied(r, "loop", "同一变更已成功应用，请先核对结果。")
		}
		return nil
	}
	if !builtin(r.Name) || x.cfg.RequireFileApproval {
		// A human decision can take minutes: never hold the gate while waiting,
		// or every other call of the session (reads included) stalls behind it.
		x.gate.Lock()
		out := refuse()
		if out == nil && x.deniedCount >= 2 && sig == x.deniedSig {
			out = denied(r, "loop", "相同请求连续被拒，请遵循之前的决定。")
		}
		x.gate.Unlock()
		if out != nil {
			return out
		}
		if x.cfg.Approve == nil {
			return denied(r, "permission", "前台操作需要逐次审批。")
		}
		var buf [16]byte
		if _, e = rand.Read(buf[:]); e != nil {
			return denied(r, "permission", "无法绑定审批请求。")
		}
		r.Nonce = hex.EncodeToString(buf[:])
		d, e := x.cfg.Approve(ctx, cloned(r))
		if ctx.Err() != nil {
			return cancelled(r)
		}
		if e != nil || !d.Allow || d.SessionID != r.SessionID || d.CallID != r.CallID || d.Nonce != r.Nonce {
			x.gate.Lock()
			if x.deniedSig == sig {
				x.deniedCount++
			} else {
				x.deniedSig = sig
				x.deniedCount = 1
			}
			x.gate.Unlock()
			return denied(r, "permission", "前台操作未获本次授权。")
		}
	}
	x.gate.Lock()
	defer x.gate.Unlock()
	if ctx.Err() != nil {
		return cancelled(r)
	}
	// Re-check under the gate: another call may have run meanwhile.
	if out := refuse(); out != nil {
		return out
	}
	if !x.authorized(ctx, r) {
		if ctx.Err() != nil {
			return cancelled(r)
		}
		return denied(r, "permission", "执行时权限已改变。")
	}
	if x.cfg.Journal != nil {
		if e = x.cfg.Journal(ctx, cloned(r)); e != nil {
			return denied(r, "loop", "执行记录未确认，禁止重放。")
		}
	}
	if ctx.Err() != nil {
		return cancelled(r)
	}
	x.seen[replayKey(r)] = true
	x.deniedCount = 0
	if !builtin(r.Name) {
		text, e := fg.Run(ctx, cloned(r))
		if e != nil {
			return failure(r, "execution", "前台操作状态需核对，勿重放。", true)
		}
		return result(r.CallID, r.Name, text)
	}
	out := x.file(ctx, r)
	if out["isError"] == false {
		x.last = sig
		x.lastSet = true
	}
	return out
}

// ExecuteBatch preserves caller order; only consecutive certified read-only
// calls can overlap, and a mutation forms a barrier. Bound parallel work.
func (x *Executor) ExecuteBatch(ctx context.Context, calls []M) []M {
	out := make([]M, len(calls))
	for i := 0; i < len(calls); {
		if !safe(idof(calls[i]["name"])) {
			out[i] = x.Execute(ctx, calls[i])
			i++
			continue
		}
		end := i
		for end < len(calls) && safe(idof(calls[end]["name"])) {
			end++
		}
		next := i
		var mu sync.Mutex
		var wg sync.WaitGroup
		for n := 0; n < min(8, end-i); n++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					mu.Lock()
					j := next
					next++
					mu.Unlock()
					if j >= end {
						return
					}
					out[j] = x.Execute(ctx, calls[j])
				}
			}()
		}
		wg.Wait()
		i = end
	}
	return out
}

func boundedReason(s string) string {
	s = strings.TrimSpace(strings.ToValidUTF8(s, ""))
	if r := []rune(s); len(r) > 200 {
		s = string(r[:200]) + "…"
	}
	if s == "" {
		s = "参数不合法"
	}
	return s
}
