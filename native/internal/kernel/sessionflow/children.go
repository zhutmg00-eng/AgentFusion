package sessionflow

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"agentfusion/native/internal/kernel/execution"
	"agentfusion/native/internal/kernel/gateway"
	"agentfusion/native/internal/kernel/orchestration"
	"agentfusion/native/internal/kernel/persistence"
	"agentfusion/native/internal/kernel/turn"
)

const childrenMarker = "agentfusion/go-pilot-children-format-v1"

type childService struct {
	db        *persistence.DB
	manager   *orchestration.Manager
	workspace string
	selected  func() string
}

func markerOK(d *persistence.DB) bool {
	entries, e := d.Branch(childrenMarker, nil, false)
	if e != nil || len(entries) != 1 {
		return false
	}
	var meta struct {
		Schema int
		Name   string
	}
	return entries[0].ID == "format-v1" && entries[0].Kind == "pilot_format" && json.Unmarshal(entries[0].Payload, &meta) == nil && meta.Schema == 1 && meta.Name == childrenMarker
}
func openChildren(root, workspace string, g *gateway.Gateway, server *Server) (*childService, error) {
	if g == nil || !filepath.IsAbs(root) || !strings.EqualFold(filepath.Clean(workspace), filepath.Join(root, "workspace")) {
		return nil, errors.New("invalid child pilot root")
	}
	dir := filepath.Join(root, "data")
	real, e := filepath.EvalSymlinks(dir)
	if e != nil || !strings.EqualFold(real, dir) {
		return nil, errors.New("ambiguous child ledger directory")
	}
	f := filepath.Join(dir, "go-pilot-children.db")
	// Build a new ledger under a temporary name and publish it complete
	// (schema + format marker), so a crash never leaves an unmarked file that
	// blocks every later start. A blank leftover of the former in-place
	// creation carries no data and is replaced.
	if fi, e := os.Lstat(f); e == nil {
		if !fi.Mode().IsRegular() {
			return nil, errors.New("invalid child ledger")
		}
		if _, e = persistence.ReplaceBlank(f); e != nil {
			return nil, e
		}
	} else if !errors.Is(e, os.ErrNotExist) {
		return nil, e
	}
	if _, e := os.Lstat(f); errors.Is(e, os.ErrNotExist) {
		e = persistence.CreateFresh(f, func(db *persistence.DB) error {
			if e := db.MigrateKernel(); e != nil {
				return e
			}
			if e := db.CreateSession(childrenMarker, "", "", nil, now()); e != nil {
				return e
			}
			raw, _ := json.Marshal(M{"schema": 1, "name": childrenMarker})
			return db.AppendEntries(childrenMarker, []persistence.EntryInput{{ID: "format-v1", Kind: "pilot_format", CreatedAt: now(), Payload: raw}}, now())
		})
		if e != nil {
			return nil, e
		}
	} else {
		ro, e := persistence.OpenReadOnly(f)
		if e != nil {
			return nil, e
		}
		valid := markerOK(ro)
		if ce := ro.Close(); ce != nil {
			return nil, ce
		}
		if !valid {
			return nil, errors.New("refusing unmarked child ledger")
		}
	}
	db, e := persistence.OpenExclusive(f)
	if e != nil {
		return nil, e
	}
	ok := false
	defer func() {
		if !ok {
			db.Close()
		}
	}()
	if !markerOK(db) {
		return nil, errors.New("child ledger identity changed")
	}
	if e = db.MigrateKernel(); e != nil {
		return nil, e
	}
	w := orchestration.NativeWorker{Journal: func(c context.Context, k orchestration.Child) (turn.Journal, error) {
		if err := c.Err(); err != nil {
			return nil, err
		}
		return &childJournal{db: db, child: k}, nil
	}, Stream: func(c context.Context, k orchestration.Child, req M, emit func(M) error) error {
		if k.Model == "" || k.Model != g.Selected() || req["modelId"] != k.Model || (!k.ReadOnly && effectsOf(c) == nil) {
			return errors.New("unapproved child model or write scope")
		}
		return server.accountedStream(k.ParentSessionID, "child")(c, req, emit)
	}, RenderPDF: server.renderPDFPages,
		ExtraSpecs: func(orchestration.Child) []any {
			if server.desktop == nil {
				return nil
			}
			return []any{officeSkillSpec()}
		},
		ExtraExecute: func(c context.Context, _ orchestration.Child, call M) (M, bool) {
			if server.desktop == nil || s(call["name"]) != "read_skill" {
				return nil, false
			}
			return server.readOfficeSkill(call), true
		},
		OnEvent: func(c context.Context, ch orchestration.Child, ev M) {
			if server.desktop != nil {
				server.onChildEvent(c, ch, ev)
			}
		}}
	lanes := map[string]orchestration.Lane{}
	for _, n := range []string{"worker", "explore", "researcher", "reviewer"} {
		lanes[n] = orchestration.Lane{ReadOnly: true, Allowed: []string{"read", "read_document", "ls", "grep", "find"}, MaxSteps: 16, System: "仅检查当前工作区（支持 read/read_document 读取纯文本、PDF、DOCX、PPTX、XLSX、ZIP，grep/find 检索，以及 read_skill 查阅内置办公文档指南）。只读；根据实际工具结果作答；不可委派。"}
	}
	// Writable members exist only inside a swarm board: without the effects in
	// the context every write is refused and the model call itself is rejected.
	lanes[writerLane] = orchestration.Lane{Allowed: []string{"read", "read_document", "ls", "grep", "find", "write", "edit"}, MaxSteps: 32, System: "你是 swarm 协作中的一名执行者（支持 read/read_document 读取纯文本、PDF、DOCX、PPTX、XLSX、ZIP，grep/find 检索，以及 read_skill 查阅内置办公文档指南）。创建、编辑或转换 PDF / Word / PowerPoint / Excel 文件前，先用 read_skill 读取对应指南再动手。只在分配给你的范围内改文件；根据实际工具结果作答；不可委派。完成后汇报改了哪些文件、结果依据和未完成事项。"}
	bindWriters(&w)
	m, e := orchestration.New(db, lanes, 4, w.Run)
	if e != nil {
		return nil, e
	}
	if e = m.EnableSprint(filepath.Join(dir, "go-pilot-sprints")); e != nil {
		return nil, e
	}
	ok = true
	return &childService{db: db, manager: m, workspace: workspace, selected: g.Selected}, nil
}
func (c *childService) Close() error {
	if c == nil || c.db == nil {
		return nil
	}
	return c.db.Close()
}
func (c *childService) Spec() M {
	job := M{"type": "object", "properties": M{"agent": M{"type": "string", "enum": []string{"worker", "explore", "researcher", "reviewer"}}, "task": M{"type": "string"}, "handoff": M{"type": "object"}}, "required": []string{"task"}, "additionalProperties": false}
	items := M{"type": "array", "maxItems": 8, "items": job}
	return spec("subagent", "委派只读子任务；task、并行 tasks 或顺序 chain 仅选其一。", M{"task": M{"type": "string"}, "agent": M{"type": "string"}, "handoff": M{"type": "object"}, "tasks": items, "chain": items})
}
func (c *childService) Run(ctx context.Context, sid, tid, work string, readonly bool, call M) M {
	return c.runProject(ctx, work, sid, tid, work, readonly, call)
}
func (c *childService) runProject(ctx context.Context, project, sid, tid, work string, readonly bool, call M) M {
	if call["name"] != "subagent" || s(call["id"]) == "" {
		return toolResult(call, "invalid subagent identity", true)
	}
	p := orchestration.Parent{ProjectID: project, SessionID: sid, TurnID: tid, Root: work, Model: c.selected(), Allowed: []string{"subagent", "read", "read_document", "ls", "grep", "find"}, ReadOnly: readonly, MaxSteps: 256, Step: execution.StepOf(ctx)}
	out, e := c.manager.Run(ctx, p, s(call["id"]), o(call["args"]))
	if e != nil {
		return toolResult(call, e.Error(), true)
	}
	v := out.ToolResult()
	v["toolCallId"], v["toolName"] = call["id"], call["name"]
	return v
}

type childJournal struct {
	db    *persistence.DB
	child orchestration.Child
}

func (j *childJournal) Begin(ctx context.Context, tid string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if tid != j.child.ID {
		return errors.New("child turn mismatch")
	}
	if e := j.db.CreateSession(j.child.SessionID, j.child.Root, j.child.Model, nil, now()); e != nil {
		return e
	}
	raw, _ := json.Marshal(M{"turnId": tid})
	return j.db.AppendEntries(j.child.SessionID, []persistence.EntryInput{{ID: "start:" + tid, Kind: "turn_start", CreatedAt: now(), Payload: raw}}, now())
}
func (j *childJournal) Append(ctx context.Context, tid string, ms []M) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if tid != j.child.ID {
		return errors.New("child turn mismatch")
	}
	entries := make([]persistence.EntryInput, 0, len(ms))
	for _, m := range ms {
		raw, e := json.Marshal(M{"message": m})
		if e != nil {
			return e
		}
		entries = append(entries, persistence.EntryInput{ID: id("child-msg-"), Kind: "message", CreatedAt: now(), Payload: raw})
	}
	return j.db.AppendEntries(j.child.SessionID, entries, now())
}
func (j *childJournal) History(ctx context.Context) ([]M, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	es, e := j.db.Branch(j.child.SessionID, nil, true)
	if e != nil {
		return nil, e
	}
	ms := []M{}
	for _, v := range es {
		if v.Kind != "message" {
			continue
		}
		var p struct {
			Message M `json:"message"`
		}
		if e = json.Unmarshal(v.Payload, &p); e != nil || p.Message == nil {
			return nil, errors.New("bad child message")
		}
		ms = append(ms, p.Message)
	}
	return ms, nil
}
func (j *childJournal) End(ctx context.Context, tid string, r turn.Result) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if tid != j.child.ID {
		return errors.New("child turn mismatch")
	}
	raw, e := json.Marshal(M{"turnId": tid, "status": r.Status, "error": r.Error, "steps": r.Steps, "usage": r.Usage})
	if e != nil {
		return e
	}
	return j.db.AppendEntries(j.child.SessionID, []persistence.EntryInput{{ID: "end:" + tid, Kind: "turn_end", Payload: raw, CreatedAt: now()}}, now())
}
