package orchestration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"agentfusion/native/internal/kernel/persistence"
	"agentfusion/native/internal/kernel/turn"
)

type criterion struct {
	ID          string  `json:"id"`
	Description string  `json:"description"`
	Threshold   float64 `json:"threshold"`
	Weight      float64 `json:"weight"`
}
type sprintPlan struct {
	Number                           int
	Title, Description, ID, Contract string
	Criteria                         []criterion
}
type score struct {
	ID       string  `json:"criterionId"`
	Passed   bool    `json:"passed"`
	Score    float64 `json:"score"`
	Feedback string  `json:"feedback"`
}
type sprintDriver struct {
	db        *persistence.DB
	work      Worker
	artifacts string
}

func (m *Manager) EnableSprint(root string) error {
	if !filepath.IsAbs(root) {
		return errors.New("sprint evidence root must be absolute")
	}
	if e := os.Mkdir(root, 0700); e != nil && !errors.Is(e, os.ErrExist) {
		return e
	}
	a, e := filepath.EvalSymlinks(root)
	if e != nil || filepath.Clean(a) != filepath.Clean(root) {
		return errors.New("sprint evidence root is not isolated")
	}
	sd := &sprintDriver{db: m.DB, work: m.Work, artifacts: root}
	m.Sprint = sd.run
	m.CheckSprint = sd.check
	return nil
}
func fromJSON(text string, target any) error {
	text = strings.TrimSpace(text)
	if strings.HasPrefix(text, "```json\n") && strings.HasSuffix(text, "\n```") {
		text = strings.TrimSuffix(strings.TrimPrefix(text, "```json\n"), "\n```")
	}
	if len(text) > 512<<10 {
		return errors.New("sprint packet too large")
	}
	return json.Unmarshal([]byte(text), target)
}
func numeric(v any) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case float64:
		return n, !math.IsNaN(n) && !math.IsInf(n, 0)
	}
	return 0, false
}
func parsePlan(c Child, raw string) ([]sprintPlan, error) {
	var rows []Object
	if e := fromJSON(raw, &rows); e != nil || len(rows) < 1 || len(rows) > 16 {
		return nil, errors.New("invalid sprint plan (1–16 sprints required)")
	}
	out := make([]sprintPlan, len(rows))
	nums := map[int]bool{}
	for i, row := range rows {
		n := i + 1
		if v, exists := row["number"]; exists {
			x, ok := numeric(v)
			if !ok || x < 1 || x > 65535 || x != math.Floor(x) {
				return nil, errors.New("invalid sprint number")
			}
			n = int(x)
		}
		if nums[n] {
			return nil, errors.New("duplicate sprint number")
		}
		nums[n] = true
		p := sprintPlan{Number: n, Title: st(row["title"]), Description: st(row["description"]), ID: "sprint:" + c.ID + ":" + strconv.Itoa(n)}
		p.Contract = "contract:" + p.ID + ":1"
		if p.Title == "" {
			p.Title = fmt.Sprintf("Sprint %d", n)
		}
		ids := map[string]bool{}
		for _, v := range asList(row["criteria"]) {
			b := object(v)
			if b == nil {
				continue
			}
			id := strings.TrimSpace(st(b["id"]))
			if id == "" {
				id = fmt.Sprintf("c%d", len(p.Criteria)+1)
			}
			if ids[id] || len(p.Criteria) >= 32 {
				return nil, errors.New("invalid or duplicate criterion")
			}
			ids[id] = true
			th, ok := numeric(b["threshold"])
			if !ok {
				th = 70
			}
			w, ok := numeric(b["weight"])
			if !ok {
				w = 1
			}
			p.Criteria = append(p.Criteria, criterion{id, st(b["description"]), th, w})
		}
		if len(p.Criteria) == 0 {
			p.Criteria = []criterion{{"c1", fmt.Sprintf("Sprint %d %q is fully implemented and working", n, p.Title), 70, 2}}
		}
		out[i] = p
	}
	return out, nil
}
func grade(criteria []criterion, report Object, success bool) ([]score, bool) {
	gs := []score{}
	all := len(criteria) > 0 && success && report != nil && report["overallPassed"] != false
	for _, crit := range criteria {
		x := score{ID: crit.ID, Feedback: "The evaluator did not grade this criterion."}
		if !success {
			x.Feedback = "The evaluator run failed."
		} else if report == nil {
			x.Feedback = "Evaluator did not write evaluation file."
		} else {
			var matches []Object
			for _, raw := range asList(report["grades"]) {
				g := object(raw)
				if g["criterionId"] == crit.ID {
					matches = append(matches, g)
				}
			}
			if len(matches) > 1 {
				x.Feedback = "The evaluator graded this criterion more than once."
			} else if len(matches) == 1 {
				g := matches[0]
				b, bok := g["passed"].(bool)
				val, ok := numeric(g["score"])
				feedback := st(g["feedback"])
				if feedback == "" {
					feedback = "No feedback provided"
				}
				x.Feedback = feedback
				if !ok || !bok {
					x.Feedback = "The evaluator's grade is malformed (passed must be a boolean, score a number). " + feedback
					if ok {
						x.Score = val
					}
				} else if val < 0 || val > 100 || crit.Threshold < 0 || crit.Threshold > 100 {
					x.Feedback = "Score and threshold must be in [0, 100]. " + feedback
				} else {
					x.Score = val
					x.Passed = b && val >= crit.Threshold
				}
			}
		}
		all = all && x.Passed
		gs = append(gs, x)
	}
	return gs, all
}
func save(root *os.Root, name string, data []byte) error {
	f, e := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	_, e = f.Write(data)
	if e == nil {
		e = f.Sync()
	}
	ce := f.Close()
	if e != nil {
		return e
	}
	return ce
}
func (sd *sprintDriver) stage(ctx context.Context, c Child, meter *Meter, role, sprintID string, attempt int, task string) (turn.Result, string, error) {
	if e := ctx.Err(); e != nil {
		return turn.Result{}, "", e
	}
	if meter.Used() >= c.MaxSteps {
		return turn.Result{}, "", errors.New("child model-call budget exhausted")
	}
	child := c
	child.ID = key("phase_", []any{c.ID, role, sprintID, attempt})
	child.SessionID = "task:" + child.ID
	child.Agent = role
	child.SprintAttempts = 0
	child.Task = task
	child.Prompt = task
	child.ReadOnly = c.ReadOnly || role != "generator"
	child.Allowed = intersection(c.Allowed, c.Allowed, child.ReadOnly)
	child.System = c.System + "\n[Sprint role: " + role + "]"
	child.MaxSteps = max(1, c.MaxSteps-meter.Used())
	at := now()
	e := sd.db.KernelLedgerTx(ctx, func(tx *persistence.LedgerTx) error {
		meta := js(Object{"outerTask": c.ID, "sprintRole": role, "sprintId": sprintID, "attempt": attempt})
		if e := tx.Exec("INSERT INTO kernel_tasks(id,parent_task_id,thread_id,session_id,description,prompt,lane,model_id,max_steps,status,meta_json,allowed_tools_json,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,'running',?,?,?,?)", child.ID, c.ID, c.ParentSessionID, child.SessionID, role, task, role, c.Model, child.MaxSteps, meta, js(child.Allowed), at, at); e != nil {
			return e
		}
		return tx.Exec("INSERT INTO agent_runs(id,mission_id,task_id,agent_id,agent_name,parent_run_id,execution_mode,model,status,input_summary,harness_role,sprint_id,attempt_number,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,'running',?,?,?,?,?,?)", "run:"+child.ID, c.MissionID, child.ID, role, role, "run:"+c.ID, role, c.Model, short(task, 200), role, sprintID, attempt, at, at)
	})
	if e != nil {
		return turn.Result{}, "", fmt.Errorf("cannot reserve phase (no replay): %w", e)
	}
	var res turn.Result
	func() {
		defer func() {
			if recover() != nil {
				e = errors.New("phase failed unexpectedly")
			}
		}()
		res, e = sd.work(ctx, child, meter)
	}()
	status := "completed"
	if e != nil || res.Status != "completed" {
		status = "failed"
	}
	if ctx.Err() != nil || res.Aborted {
		status = "cancelled"
	}
	msg := res.Error
	if e != nil {
		msg = e.Error()
	}
	q, done := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer done()
	if es := sd.db.KernelLedgerTx(q, func(tx *persistence.LedgerTx) error {
		if a := tx.Exec("UPDATE kernel_tasks SET status=?,result=?,error=?,usage_json=?,updated_at=? WHERE id=?", status, capString(res.Text, 120*1024), msg, js(res.Usage), now(), child.ID); a != nil {
			return a
		}
		return tx.Exec("UPDATE agent_runs SET status=?,output_summary=?,updated_at=? WHERE id=?", status, short(res.Text, 200), now(), "run:"+child.ID)
	}); es != nil {
		return res, child.ID, es
	}
	if status != "completed" {
		if e == nil {
			e = errors.New("sprint " + role + " failed: " + msg)
		}
		return res, child.ID, e
	}
	return res, child.ID, nil
}
func (sd *sprintDriver) run(ctx context.Context, c Child, meter *Meter) (res turn.Result, err error) {
	// Each invocation owns a fresh evidence directory. Never delete, overwrite
	// or trust an evaluation left by another process or another attempt.
	root, e := os.OpenRoot(sd.artifacts)
	if e != nil {
		return res, e
	}
	defer root.Close()
	if e = root.Mkdir(c.ID, 0700); e != nil {
		return res, errors.New("sprint evidence already exists or cannot be created: reconcile before rerunning")
	}
	dir, e := root.OpenRoot(c.ID)
	if e != nil {
		return res, e
	}
	defer dir.Close()
	res.Status = "error"
	var plans []sprintPlan
	defer func() {
		if res.Status != "completed" && len(plans) > 0 {
			q, done := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer done()
			if sweep := sd.db.KernelLedgerTx(q, func(tx *persistence.LedgerTx) error {
				for _, p := range plans {
					if f := tx.Exec("UPDATE mission_sprints SET status=CASE status WHEN 'active' THEN 'failed' ELSE 'skipped' END,updated_at=? WHERE id=? AND status IN('active','pending')", now(), p.ID); f != nil {
						return f
					}
				}
				return nil
			}); sweep != nil {
				err = errors.Join(err, sweep)
			}
		}
	}()
	userCriteria := lines(c.Handoff["acceptanceCriteria"])
	brief := c.Prompt
	planRun, _, e := sd.stage(ctx, c, meter, "planner", "", 0, "Plan the following work. Return a JSON array of sprints. Each has number, title, description and criteria [{id,description,threshold,weight}]. Retain the requested acceptance criteria.\n"+brief)
	res.Usage = res.Usage.Add(planRun.Usage)
	res.ToolCalls = append(res.ToolCalls, planRun.ToolCalls...)
	if e != nil {
		return res, e
	}
	plans, e = parsePlan(c, planRun.Text)
	if e != nil {
		return res, e
	}
	// User-specified conditions cannot disappear in a planner rewrite.
	for i := range plans {
		for j, txt := range userCriteria {
			found := false
			for _, cc := range plans[i].Criteria {
				if cc.Description == txt {
					found = true
					break
				}
			}
			if !found {
				id := fmt.Sprintf("required-%d", j+1)
				for _, cc := range plans[i].Criteria {
					if cc.ID == id {
						return res, errors.New("reserved user criterion collides with plan")
					}
				}
				plans[i].Criteria = append(plans[i].Criteria, criterion{id, txt, 70, 1})
			}
		}
	}
	if e = save(dir, "sprints.json", []byte(planRun.Text)); e != nil {
		return res, e
	}
	if e = sd.db.KernelLedgerTx(ctx, func(tx *persistence.LedgerTx) error {
		for _, p := range plans {
			if er := tx.Exec("INSERT INTO mission_sprints(id,mission_id,sprint_number,title,description,agent_id,status,created_at,updated_at) VALUES(?,?,?,?,?,?,'pending',?,?)", p.ID, c.MissionID, p.Number, p.Title, p.Description, c.Agent, now(), now()); er != nil {
				return er
			}
			if er := tx.Exec("INSERT INTO sprint_contracts(id,sprint_id,version,criteria,status,created_at,updated_at) VALUES(?,?,1,?,'agreed',?,?)", p.Contract, p.ID, js(p.Criteria), now(), now()); er != nil {
				return er
			}
		}
		return nil
	}); e != nil {
		return res, e
	}
	for _, p := range plans {
		if e := ctx.Err(); e != nil {
			return res, e
		}
		if e := sd.db.KernelLedgerTx(ctx, func(tx *persistence.LedgerTx) error {
			return tx.Exec("UPDATE mission_sprints SET status='active',updated_at=? WHERE id=?", now(), p.ID)
		}); e != nil {
			return res, e
		}
		prefix := "sprint-" + strconv.Itoa(p.Number) + "-"
		if e = save(dir, prefix+"contract-v1.json", []byte(js(p.Criteria))); e != nil {
			return res, e
		}
		passed := false
		fb := ""
		for a := 1; a <= c.SprintAttempts; a++ {
			ap := prefix + strconv.Itoa(a) + "-"
			task := "Produce a concrete result for this sprint, using only your current permissions.\n" + brief + "\nSprint: " + p.Title + "\n" + p.Description + "\nCriteria: " + js(p.Criteria) + "\nPrevious review: " + fb
			gen, gid, e := sd.stage(ctx, c, meter, "generator", p.ID, a, task)
			res.Usage = res.Usage.Add(gen.Usage)
			res.ToolCalls = append(res.ToolCalls, gen.ToolCalls...)
			if e != nil {
				return res, e
			}
			if e = save(dir, ap+"generator.md", []byte(gen.Text)); e != nil {
				return res, e
			}
			ev, eid, everr := sd.stage(ctx, c, meter, "evaluator", p.ID, a, "Review the generator evidence against every criterion. Return a JSON object {grades:[{criterionId,passed,score,feedback}],overallPassed,feedbackSummary}. Do not give automatic credit for a claim.\nCriteria: "+js(p.Criteria)+"\nGenerator: "+capString(gen.Text, 40*1024))
			res.Usage = res.Usage.Add(ev.Usage)
			res.ToolCalls = append(res.ToolCalls, ev.ToolCalls...)
			if ctx.Err() != nil {
				return res, ctx.Err()
			}
			var report Object
			if everr == nil {
				if fromJSON(ev.Text, &report) != nil {
					report = nil
				}
			}
			grades, ok := grade(p.Criteria, report, everr == nil)
			fb = st(report["feedbackSummary"])
			if fb == "" && !ok {
				fb = "One or more criteria were not verified."
			}
			eval := Object{"grades": grades, "overallPassed": ok, "feedbackSummary": fb, "contractId": p.Contract, "generatorRunId": gid, "evaluatorRunId": eid}
			if e = save(dir, ap+"evaluation.json", []byte(js(eval))); e != nil {
				return res, e
			}
			e = sd.db.KernelLedgerTx(ctx, func(tx *persistence.LedgerTx) error {
				if e := tx.Exec("INSERT INTO sprint_evaluations(id,sprint_id,contract_id,attempt_number,generator_run_id,evaluator_run_id,grades,overall_passed,feedback_summary,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?)", fmt.Sprintf("evaluation:%s:%d", p.ID, a), p.ID, p.Contract, a, "run:"+gid, "run:"+eid, js(grades), ok, fb, now(), now()); e != nil {
					return e
				}
				if ok {
					return tx.Exec("UPDATE mission_sprints SET status='passed',updated_at=? WHERE id=?", now(), p.ID)
				}
				return nil
			})
			if e != nil {
				return res, e
			}
			if ok {
				passed = true
				break
			}
			if everr != nil && eid == "" {
				return res, everr
			}
			if meter.Used() >= c.MaxSteps {
				return res, errors.New("sprint budget exhausted")
			}
		}
		if !passed {
			return res, fmt.Errorf("sprint %d failed; remaining sprints skipped", p.Number)
		}
	}
	res.Status = "completed"
	res.Steps = meter.Used()
	res.Text = fmt.Sprintf("Mission completed: %d/%d sprints passed.", len(plans), len(plans))
	if e = save(dir, "summary.md", []byte(res.Text)); e != nil {
		res.Status = "error"
		return res, e
	}
	return res, nil
}
