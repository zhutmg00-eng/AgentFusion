package orchestration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"agentfusion/native/internal/kernel/persistence"
)

// Revalidate the active contract, latest verdict, successful evaluator and
// generator, and the exact saved evidence before returning a prior sprint pass.
// This is not an instruction to rerun a partially completed or ambiguous job.
func (sd *sprintDriver) check(ctx context.Context, c Child) error {
	top, e := os.OpenRoot(sd.artifacts)
	if e != nil {
		return e
	}
	defer top.Close()
	dir, e := top.OpenRoot(c.ID)
	if e != nil {
		return e
	}
	defer dir.Close()
	matched := 0
	file := func(name, want string) bool {
		f, e := dir.Open(name)
		if e != nil {
			return false
		}
		defer f.Close()
		b, e := io.ReadAll(io.LimitReader(f, (512<<10)+1))
		return e == nil && len(b) <= 512<<10 && bytes.Equal(b, []byte(want))
	}
	return sd.db.KernelLedgerTx(ctx, func(tx *persistence.LedgerTx) error {
		ss, e := tx.Query("SELECT id,sprint_number,status FROM mission_sprints WHERE mission_id=?", c.MissionID)
		if e != nil {
			return e
		}
		for _, s := range ss {
			sid := st(s["id"])
			if !strings.HasPrefix(sid, "sprint:"+c.ID+":") {
				continue
			}
			matched++
			if s["status"] != "passed" {
				return errors.New("sprint no longer passed")
			}
			cons, e := tx.Query("SELECT id,criteria FROM sprint_contracts WHERE sprint_id=? AND status='agreed' ORDER BY version DESC LIMIT 1", sid)
			if e != nil || len(cons) != 1 {
				return errors.New("no active contract")
			}
			evals, e := tx.Query("SELECT contract_id,attempt_number,generator_run_id,evaluator_run_id,grades,overall_passed,feedback_summary FROM sprint_evaluations WHERE sprint_id=? ORDER BY attempt_number DESC LIMIT 1", sid)
			if e != nil || len(evals) != 1 {
				return errors.New("no durable evaluation")
			}
			v := evals[0]
			if v["contract_id"] != cons[0]["id"] || v["overall_passed"] != int64(1) {
				return errors.New("evaluation not valid for active contract")
			}
			runs, e := tx.Query("SELECT r.id AS id,r.status AS status,t.result AS output FROM agent_runs r JOIN kernel_tasks t ON t.id=r.task_id WHERE r.id IN (?,?) AND r.sprint_id=?", v["generator_run_id"], v["evaluator_run_id"], sid)
			if e != nil || len(runs) != 2 {
				return errors.New("missing phase evidence")
			}
			gen, assessment := "", ""
			for _, r := range runs {
				if r["status"] != "completed" {
					return errors.New("phase did not complete")
				}
				if r["id"] == v["generator_run_id"] {
					gen = st(r["output"])
				} else {
					assessment = st(r["output"])
				}
			}
			var criteria []criterion
			var report Object
			if json.Unmarshal([]byte(st(cons[0]["criteria"])), &criteria) != nil || fromJSON(assessment, &report) != nil {
				return errors.New("invalid contract or evaluation")
			}
			grades, pass := grade(criteria, report, true)
			if !pass || js(grades) != st(v["grades"]) {
				return errors.New("evidence does not substantiate stored pass")
			}
			prefix := fmt.Sprintf("sprint-%v-", s["sprint_number"])
			ap := fmt.Sprintf("%s%v-", prefix, v["attempt_number"])
			eval := Object{"grades": grades, "overallPassed": pass, "feedbackSummary": v["feedback_summary"], "contractId": v["contract_id"], "generatorRunId": strings.TrimPrefix(st(v["generator_run_id"]), "run:"), "evaluatorRunId": strings.TrimPrefix(st(v["evaluator_run_id"]), "run:")}
			if !file(prefix+"contract-v1.json", js(criteria)) || !file(ap+"evaluation.json", js(eval)) || !file(ap+"generator.md", gen) {
				return errors.New("sprint artifact differs from durable evidence")
			}
		}
		if matched == 0 {
			return errors.New("no owned sprint evidence")
		}
		return nil
	})
}
