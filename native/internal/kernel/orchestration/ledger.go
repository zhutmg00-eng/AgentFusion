package orchestration

import (
	"agentfusion/native/internal/kernel/persistence"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

type metadata struct {
	Version                          int `json:"goMissionVersion"`
	Project, Turn, Call, Fingerprint string
	Receipt                          *Record `json:"goMissionReceipt,omitempty"`
}

func js(v any) string { b, _ := json.Marshal(v); return string(b) }
func (m *Manager) reserve(ctx context.Context, p Parent, call string, children []Child, bundle string) error {
	return m.DB.KernelLedgerTx(ctx, func(tx *persistence.LedgerTx) error {
		rows, e := tx.Query("SELECT id,max_steps,meta_json FROM kernel_tasks WHERE thread_id=?", p.SessionID)
		if e != nil {
			return e
		}
		already := map[string]metadata{}
		used := int64(0)
		for _, r := range rows {
			var a metadata
			if json.Unmarshal([]byte(st(r["meta_json"])), &a) != nil || a.Version != 1 {
				continue
			}
			already[st(r["id"])] = a
			if a.Project == p.ProjectID && a.Turn == p.TurnID {
				v, _ := r["max_steps"].(int64)
				used += v
			}
		}
		at := now()
		mission := children[0].MissionID
		if e = tx.Exec("INSERT OR IGNORE INTO agent_missions (id,thread_id,root_message_id,title,objective,status,created_at,updated_at) VALUES (?,?,?,?,?,'running',?,?)", mission, p.SessionID, p.TurnID, short(children[0].Task, 80), short(children[0].Task, 220), at, at); e != nil {
			return e
		}
		for _, c := range children {
			fp := key("fp_", []any{p.ProjectID, p.SessionID, p.TurnID, call, bundle, c})
			if a, ok := already[c.ID]; ok {
				if a.Fingerprint != fp {
					return errors.New("delegation ID reused with a different request or permissions")
				}
				continue
			}
			if used+int64(c.MaxSteps) > int64(p.MaxSteps) {
				return errors.New("parent turn's reserved model-call budget is exhausted")
			}
			used += int64(c.MaxSteps)
			meta := metadata{Version: 1, Project: p.ProjectID, Turn: p.TurnID, Call: call, Fingerprint: fp}
			if e = tx.Exec("INSERT INTO kernel_tasks(id,thread_id,session_id,description,prompt,lane,agent_id,model_id,max_steps,status,meta_json,allowed_tools_json,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,'created',?,?,?,?)", c.ID, p.SessionID, c.SessionID, short(c.Task, 80), c.Prompt, c.Agent, c.Agent, c.Model, c.MaxSteps, js(meta), js(c.Allowed), at, at); e != nil {
				return e
			}
			if e = tx.Exec("INSERT INTO agent_runs(id,mission_id,task_id,agent_id,agent_name,spawned_by_handoff_id,execution_mode,model,status,input_summary,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,'queued',?,?,?)", "run:"+c.ID, mission, c.ID, c.Agent, c.Agent, "handoff:"+c.ID, c.Agent, c.Model, short(c.Task, 220), at, at); e != nil {
				return e
			}
			if e = tx.Exec("INSERT INTO agent_handoffs(id,mission_id,to_agent_id,to_agent_name,to_run_id,status,packet,created_at,updated_at) VALUES(?,?,?,?,?,'created',?,?,?)", "handoff:"+c.ID, mission, c.Agent, c.Agent, "run:"+c.ID, js(c.Handoff), at, at); e != nil {
				return e
			}
		}
		return nil
	})
}

// claim transitions created→running atomically. An in-flight row never causes
// a second model/tool call, including following a process restart.
func (m *Manager) claim(ctx context.Context, c Child, skip string) (r Record, work bool, err error) {
	r = Record{ID: c.ID, Task: c.Task, Agent: c.Agent}
	err = m.DB.KernelLedgerTx(ctx, func(tx *persistence.LedgerTx) error {
		rows, e := tx.Query("SELECT status,meta_json FROM kernel_tasks WHERE id=? AND session_id=?", c.ID, c.SessionID)
		if e != nil {
			return e
		}
		if len(rows) != 1 {
			return errors.New("missing child ledger")
		}
		var a metadata
		if json.Unmarshal([]byte(st(rows[0]["meta_json"])), &a) != nil || a.Version != 1 {
			return errors.New("incompatible child ledger")
		}
		if a.Receipt != nil {
			r = *a.Receipt
			r.Recovered = true
			return nil
		}
		if rows[0]["status"] != "created" {
			r.Status = "interrupted"
			r.Error = "child state unresolved; do not replay"
			r.Recovered = true
			return nil
		}
		at := now()
		if skip != "" {
			r.Status = skip
			r.EndedAt = at
			r.Error = "前一步子任务未成功，未执行"
			if skip == "aborted" {
				r.Error = "父回合已中止，子任务未启动"
			}
			return settle(tx, c, &a, r)
		}
		WorkPrompt := c.Prompt
		if e = tx.Exec("UPDATE kernel_tasks SET status='running',prompt=?,updated_at=? WHERE id=? AND status='created'", WorkPrompt, at, c.ID); e != nil {
			return e
		}
		if e = tx.Exec("UPDATE agent_runs SET status='running',updated_at=? WHERE task_id=?", at, c.ID); e != nil {
			return e
		}
		if e = tx.Exec("UPDATE agent_handoffs SET status='accepted',updated_at=? WHERE id=?", at, "handoff:"+c.ID); e != nil {
			return e
		}
		if e = tx.Exec("UPDATE agent_missions SET status='running',updated_at=? WHERE id=?", at, c.MissionID); e != nil {
			return e
		}
		r.StartedAt = at
		work = true
		return nil
	})
	return
}
func settle(tx *persistence.LedgerTx, c Child, a *metadata, r Record) error {
	if a.Receipt != nil {
		return errors.New("child already has a terminal receipt")
	}
	status := "failed"
	if r.Status == "done" {
		status = "completed"
	} else if r.Status == "aborted" || r.Status == "skipped" {
		status = "cancelled"
	}
	a.Receipt = &r
	at := r.EndedAt
	if e := tx.Exec("UPDATE kernel_tasks SET status=?,result=?,error=?,usage_json=?,meta_json=?,updated_at=? WHERE id=?", status, r.Result, r.Error, js(r.Usage), js(a), at, c.ID); e != nil {
		return e
	}
	if e := tx.Exec("UPDATE agent_runs SET status=?,output_summary=?,updated_at=? WHERE task_id=?", status, short(r.Result, 220), at, c.ID); e != nil {
		return e
	}
	hs := "failed"
	if status == "completed" {
		hs = "completed"
	}
	if e := tx.Exec("UPDATE agent_handoffs SET status=?,result_summary=?,updated_at=? WHERE id=?", hs, short(r.Result, 220), at, "handoff:"+c.ID); e != nil {
		return e
	}
	rows, e := tx.Query("SELECT status FROM agent_runs WHERE mission_id=?", c.MissionID)
	if e != nil {
		return e
	}
	active, failed := false, false
	for _, row := range rows {
		switch st(row["status"]) {
		case "queued", "running":
			active = true
		case "failed", "cancelled":
			failed = true
		}
	}
	ms := "completed"
	if active {
		ms = "running"
	} else if failed {
		ms = "failed"
	}
	return tx.Exec("UPDATE agent_missions SET status=?,updated_at=? WHERE id=?", ms, at, c.MissionID)
}
func (m *Manager) finish(ctx context.Context, c Child, r Record) error {
	return m.DB.KernelLedgerTx(ctx, func(tx *persistence.LedgerTx) error {
		rows, e := tx.Query("SELECT status,meta_json FROM kernel_tasks WHERE id=? AND session_id=?", c.ID, c.SessionID)
		if e != nil {
			return e
		}
		if len(rows) != 1 || rows[0]["status"] != "running" {
			return errors.New("invalid terminal transition")
		}
		var a metadata
		if e = json.Unmarshal([]byte(st(rows[0]["meta_json"])), &a); e != nil {
			return e
		}
		return settle(tx, c, &a, r)
	})
}

// Records is a read-only scoped view suitable for parent restoration. Queued and
// in-flight jobs have no model-usage or acceptance evidence. Do not retry them.
func (m *Manager) Records(ctx context.Context, project, session, turn string) ([]Record, error) {
	if strings.TrimSpace(project) == "" || session == "" || turn == "" {
		return nil, fmt.Errorf("project/session/turn required")
	}
	out := []Record{}
	e := m.DB.KernelLedgerTx(ctx, func(tx *persistence.LedgerTx) error {
		rs, e := tx.Query("SELECT id,lane,status,description,meta_json FROM kernel_tasks WHERE thread_id=? ORDER BY created_at,id", session)
		if e != nil {
			return e
		}
		for _, v := range rs {
			var a metadata
			if json.Unmarshal([]byte(st(v["meta_json"])), &a) != nil || a.Version != 1 || a.Project != project || a.Turn != turn {
				continue
			}
			if a.Receipt != nil {
				r := *a.Receipt
				r.Recovered = true
				out = append(out, r)
				continue
			}
			out = append(out, Record{ID: st(v["id"]), Agent: st(v["lane"]), Task: st(v["description"]), Status: st(v["status"]), Recovered: true})
		}
		return nil
	})
	return out, e
}
