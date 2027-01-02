package orchestration

import (
	"agentfusion/native/internal/kernel/execution"
	"agentfusion/native/internal/kernel/turn"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

func (m *Manager) one(ctx context.Context, c Child, shouldSkip bool) (Record, error) {
	settleCtx := func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	}
	if shouldSkip {
		q, cancel := settleCtx()
		defer cancel()
		r, _, e := m.claim(q, c, "skipped")
		return r, e
	}
	// Only a worker that actually acquires a slot enters the running state.
	select {
	case m.sem <- struct{}{}:
		defer func() { <-m.sem }()
	case <-ctx.Done():
		q, done := settleCtx()
		defer done()
		r, _, e := m.claim(q, c, "aborted")
		return r, e
	}
	if ctx.Err() != nil {
		q, done := settleCtx()
		defer done()
		r, _, e := m.claim(q, c, "aborted")
		return r, e
	}
	r, work, e := m.claim(ctx, c, "")
	if e != nil || !work {
		if e == nil && !work && c.SprintAttempts > 0 && r.Status == "done" && m.CheckSprint != nil {
			if x := m.CheckSprint(ctx, c); x != nil {
				r.Status = "interrupted"
				r.Error = "stored sprint verdict requires reconciliation: " + x.Error()
				return r, nil
			}
		}
		return r, e
	}
	meter := &Meter{limit: c.MaxSteps}
	var outcome turn.Result
	func() {
		defer func() {
			if recover() != nil {
				e = errors.New("child worker stopped unexpectedly; status of effects unknown")
			}
		}()
		if c.SprintAttempts > 0 {
			if m.Sprint == nil {
				e = errors.New("sprint policy unavailable")
				return
			}
			outcome, e = m.Sprint(ctx, c, meter)
		} else {
			outcome, e = m.Work(ctx, c, meter)
		}
	}()
	r.EndedAt = now()
	r.Requests = meter.Used()
	r.Tools = len(outcome.ToolCalls)
	r.Result = capString(outcome.Text, 50*1024)
	r.Usage = outcome.Usage
	r.Status = "done"
	if ctx.Err() != nil || outcome.Aborted || errors.Is(e, context.Canceled) {
		r.Status = "aborted"
		r.Error = "父回合已中止"
	} else if e != nil || outcome.Status != "completed" || outcome.Error != "" {
		r.Status = "error"
		r.Error = outcome.Error
		if e != nil {
			r.Error = e.Error()
		}
		if r.Error == "" {
			r.Error = "child did not successfully complete"
		}
	}
	if r.Status == "done" && m.Verify != nil {
		verified, err := m.Verify(ctx, c, outcome)
		if err != nil {
			r.Status = "error"
			r.Error = err.Error()
		} else {
			r.Accepted = verified
		}
	}
	q, done := settleCtx()
	defer done()
	if e = m.finish(q, c, r); e != nil {
		return r, fmt.Errorf("child outcome needs manual reconciliation: %w", e)
	}
	return r, nil
}

// Run registers the entire validated batch atomically before work. Results
// always follow input order. On chain failure subsequent jobs have no worker
// activity; independent parallel siblings are not cancelled by a failed child.
func (m *Manager) Run(ctx context.Context, p Parent, toolCallID string, args Object) (Report, error) {
	if ctx == nil {
		return Report{}, errors.New("context required")
	}
	if e := ctx.Err(); e != nil {
		return Report{}, e
	}
	if strings.TrimSpace(toolCallID) == "" {
		return Report{}, errors.New("invalid or nested parent delegation")
	}
	call := delegationCall(p, toolCallID)
	mode, jobs, e := m.plan(p, call, args)
	if e != nil {
		return Report{}, e
	}
	if e = m.reserve(ctx, p, call, jobs, key("bundle_", args)); e != nil {
		return Report{}, e
	}
	out := Report{Mode: mode, Runs: make([]Record, len(jobs))}
	errs := make([]error, len(jobs))
	if mode == "parallel" {
		var wg sync.WaitGroup
		for i, c := range jobs {
			wg.Add(1)
			go func(i int, c Child) { defer wg.Done(); out.Runs[i], errs[i] = m.one(ctx, c, false) }(i, c)
		}
		wg.Wait()
	} else {
		previous := ""
		skip := false
		for i, c := range jobs {
			if mode == "chain" && i > 0 {
				if strings.Contains(c.Task, "{previous}") {
					c.Task = strings.ReplaceAll(c.Task, "{previous}", previous)
				} else {
					c.Task += "\n\n## 上一步结果（供参考）\n" + previous
				}
				if length(c.Task) > 120*1024 {
					c.Task = capString(c.Task, 120*1024)
				}
				c.Prompt = prompt(c.Task, c.Handoff)
			}
			out.Runs[i], errs[i] = m.one(ctx, c, skip)
			if errs[i] != nil || out.Runs[i].Status != "done" {
				skip = true
			}
			previous = out.Runs[i].Result
		}
	}
	for i, r := range out.Runs {
		if errs[i] != nil || r.Status != "done" {
			out.IsError = true
		}
	}
	return out, errors.Join(errs...)
}
func (r Report) ToolResult() Object {
	var parts []string
	rs := make([]Object, len(r.Runs))
	for i, x := range r.Runs {
		label := "## 子代理 " + x.Agent
		if len(r.Runs) > 1 {
			label = fmt.Sprintf("## 子任务 %d/%d · %s", i+1, len(r.Runs), x.Agent)
		}
		s := x.Result
		if x.Status != "done" {
			s = "状态：" + x.Status + "\n错误：" + x.Error + "\n" + s
		}
		parts = append(parts, label+"\n任务："+short(x.Task, 240)+"\n\n"+capString(s, 50*1024))
		rs[i] = Object{"run_id": x.ID, "agent": x.Agent, "task": x.Task, "status": x.Status, "result": x.Result, "error": x.Error, "modelRequests": x.Requests, "toolReceipts": x.Tools, "verifiedOutputs": x.Accepted}
	}
	out := Object{"content": []Object{{"type": "text", "text": capString(strings.Join(parts, "\n\n---\n\n"), 120*1024)}}, "details": Object{"mode": r.Mode, "runs": rs}}
	if r.IsError {
		out["isError"] = true
	}
	return out
}

// NativeWorker binds the separate child journal and model-call limit to the
// actual Runner and a confined file executor. It never supplies the parent's
// conversation messages, dynamic credentials, or a recursive subagent tool.
type NativeWorker struct {
	Journal       func(context.Context, Child) (turn.Journal, error)
	Stream        func(context.Context, Child, Object, func(Object) error) error
	Authorize     func(context.Context, Child, execution.Request) bool
	ReserveEffect func(context.Context, Child, execution.Request) error
	// Optional for writable children (swarm members): per-write human
	// approval, scope guard and a hook right before a file is written.
	Approve     func(context.Context, Child, execution.Request) (execution.Decision, error)
	Guard       func(context.Context, Child, execution.Request) error
	BeforeWrite func(context.Context, Child, execution.Request) error
	RenderPDF   func(ctx context.Context, pdfBytes []byte, startPage, endPage, width int) (int, [][]byte, error)
	// Optional read-only extra tools (e.g. built-in office read_skill) and
	// ephemeral child turn events for live Swarm progress reporting.
	ExtraSpecs   func(Child) []any
	ExtraExecute func(context.Context, Child, Object) (Object, bool)
	OnEvent      func(context.Context, Child, Object)
}

func (w NativeWorker) Run(ctx context.Context, c Child, meter *Meter) (turn.Result, error) {
	if w.Journal == nil || w.Stream == nil {
		return turn.Result{}, errors.New("child transport and journal required")
	}
	j, e := w.Journal(ctx, c)
	if e != nil {
		return turn.Result{}, e
	}
	cfg := execution.Config{Root: c.Root, SessionID: c.SessionID, Allowed: c.Allowed, ReadOnly: c.ReadOnly, ProtectedPaths: c.ProtectedPaths, RenderPDF: w.RenderPDF}
	if w.Authorize != nil && w.ReserveEffect != nil && !c.ReadOnly {
		cfg.Authorize = func(ctx context.Context, q execution.Request) bool { return w.Authorize(ctx, c, q) }
		cfg.Journal = func(ctx context.Context, q execution.Request) error { return w.ReserveEffect(ctx, c, q) }
		if w.Approve != nil {
			cfg.RequireFileApproval = true
			cfg.Approve = func(ctx context.Context, q execution.Request) (execution.Decision, error) {
				return w.Approve(ctx, c, q)
			}
		}
		if w.Guard != nil {
			cfg.Guard = func(ctx context.Context, q execution.Request) error { return w.Guard(ctx, c, q) }
		}
		if w.BeforeWrite != nil {
			cfg.BeforeWrite = func(ctx context.Context, q execution.Request) error { return w.BeforeWrite(ctx, c, q) }
		}
	}
	x, e := execution.New(cfg)
	if e != nil {
		return turn.Result{}, e
	}
	defer x.Close()
	specs := []any{}
	for _, s := range x.Specs() {
		specs = append(specs, s)
	}
	if w.ExtraSpecs != nil {
		specs = append(specs, w.ExtraSpecs(c)...)
	}
	r := turn.Runner{Store: j, SessionID: c.SessionID, ModelID: c.Model, Cwd: c.Root, System: c.System, Specs: specs, MaxSteps: c.MaxSteps, FinalReportPrompt: "请汇总已完成工作、结果依据和未完成事项，不再调用工具。",
		Stream: func(ctx context.Context, req Object, emit func(Object) error) error {
			if e := meter.BeforeRequest(); e != nil {
				return e
			}
			return w.Stream(ctx, c, req, emit)
		},
		Execute: func(ctx context.Context, b []Object, s turn.Scope) ([]Object, error) {
			if s.SessionID != c.SessionID || s.Cwd != c.Root {
				return nil, errors.New("child scope changed")
			}
			stepCtx := execution.WithStep(ctx, s.Step)
			if w.ExtraExecute == nil {
				return x.ExecuteBatch(stepCtx, b), nil
			}
			var fileCalls []Object
			var fileSlots []int
			out := make([]Object, len(b))
			for i, call := range b {
				if res, ok := w.ExtraExecute(stepCtx, c, call); ok {
					out[i] = res
					continue
				}
				fileCalls = append(fileCalls, call)
				fileSlots = append(fileSlots, i)
			}
			if len(fileCalls) > 0 {
				res := x.ExecuteBatch(stepCtx, fileCalls)
				for j, slot := range fileSlots {
					if j < len(res) {
						out[slot] = res[j]
					}
				}
			}
			return out, nil
		}}
	var onEv func(Object)
	if w.OnEvent != nil {
		onEv = func(ev Object) { w.OnEvent(ctx, c, ev) }
	}
	return r.Run(ctx, c.ID, c.Prompt, onEv)
}
