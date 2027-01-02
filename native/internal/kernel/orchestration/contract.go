// Package orchestration runs bounded child jobs on the same project authority
// as their parent. SQL, credentials and permission decisions never come from
// model-provided handoff text.
package orchestration

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"agentfusion/native/internal/kernel/persistence"
	"agentfusion/native/internal/kernel/turn"
)

type Object = map[string]any

// Parent is constructed from authenticated host state, not the tool arguments.
type Parent struct {
	ProjectID, SessionID, TurnID, Root, Model string
	Allowed, ProtectedPaths                   []string
	ReadOnly, IsChild                         bool
	MaxSteps                                  int
	// Step is the parent's model step that issued the delegation. Call IDs
	// are only unique within one step (many backends restart at call_0), so
	// the reservation key is (step, callID). 0 keeps the legacy key.
	Step int
}

// delegationCall is the ledger identity of one delegation tool call.
func delegationCall(p Parent, callID string) string {
	if p.Step <= 0 {
		return callID
	}
	return fmt.Sprintf("%d\x1f%s", p.Step, callID)
}

type Lane struct {
	Allowed       []string
	ReadOnly      bool
	MaxSteps      int
	Model, System string
}
type Child struct {
	ParentSessionID, ParentTurnID                       string
	SprintAttempts                                      int
	ID, MissionID, SessionID, Agent, Task, Prompt, Mode string
	Handoff                                             Object
	Index, MaxSteps                                     int
	Root, Model, System                                 string
	Allowed, ProtectedPaths                             []string
	ReadOnly                                            bool
}
type Record struct {
	ID        string   `json:"run_id"`
	Agent     string   `json:"agent"`
	Task      string   `json:"task"`
	Status    string   `json:"status"`
	Result    string   `json:"result"`
	Error     string   `json:"error,omitempty"`
	Requests  int      `json:"modelRequests"`
	Tools     int      `json:"toolReceipts"`
	Accepted  []string `json:"verifiedOutputs,omitempty"`
	StartedAt string   `json:"startedAt,omitempty"`
	EndedAt   string   `json:"endedAt,omitempty"`
	Recovered bool     `json:"recovered,omitempty"`
	Usage     any      `json:"usage,omitempty"`
}
type Report struct {
	Mode    string   `json:"mode"`
	Runs    []Record `json:"runs"`
	IsError bool     `json:"isError"`
}
type Worker func(context.Context, Child, *Meter) (turn.Result, error)
type Manager struct {
	Sprint      Worker
	CheckSprint func(context.Context, Child) error
	DB          *persistence.DB
	Profiles    map[string]Lane
	Work        Worker
	Verify      func(context.Context, Child, turn.Result) ([]string, error)
	sem         chan struct{}
}

func New(db *persistence.DB, profiles map[string]Lane, maxParallel int, work Worker) (*Manager, error) {
	if db == nil || len(profiles) == 0 || work == nil {
		return nil, errors.New("orchestration: journal, profiles and worker required")
	}
	if maxParallel <= 0 {
		maxParallel = 4
	}
	if maxParallel > 4 {
		return nil, errors.New("child concurrency exceeds 4")
	}
	p := map[string]Lane{}
	for k, v := range profiles {
		v.Allowed = append([]string{}, v.Allowed...)
		p[strings.ToLower(strings.TrimSpace(k))] = v
	}
	return &Manager{DB: db, Profiles: p, Work: work, sem: make(chan struct{}, maxParallel)}, nil
}

type Meter struct {
	mu          sync.Mutex
	used, limit int
}

// BeforeRequest must wrap the actual provider boundary, not the queue. Counts
// attempts even on failure and refuses any dispatch after the reservation.
func (m *Meter) BeforeRequest() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.used >= m.limit {
		return errors.New("child model-call budget exhausted")
	}
	m.used++
	return nil
}
func (m *Meter) Used() int { m.mu.Lock(); defer m.mu.Unlock(); return m.used }
func st(v any) string      { s, _ := v.(string); return s }
func object(v any) Object  { m, _ := v.(map[string]any); return m }
func asList(v any) []any {
	if a, ok := v.([]any); ok {
		return a
	}
	if a, ok := v.([]Object); ok {
		b := make([]any, len(a))
		for i, x := range a {
			b[i] = x
		}
		return b
	}
	if a, ok := v.([]string); ok {
		b := make([]any, len(a))
		for i, x := range a {
			b[i] = x
		}
		return b
	}
	return nil
}
func asStr(v any) string {
	switch v.(type) {
	case string:
		return strings.TrimSpace(st(v))
	case bool, float64, int, json.Number:
		return strings.TrimSpace(fmt.Sprint(v))
	}
	return ""
}
func lines(v any) []string {
	if s, ok := v.(string); ok {
		s = strings.TrimSpace(s)
		if s == "" {
			return []string{}
		}
		if strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") {
			var a []any
			if json.Unmarshal([]byte(s), &a) == nil {
				v = a
			} else {
				v = []any{s}
			}
		} else {
			v = []any{s}
		}
	}
	a := []string{}
	for _, x := range asList(v) {
		if s := asStr(x); s != "" {
			a = append(a, s)
		}
	}
	return a
}
func length(s string) int { return len(utf16.Encode([]rune(s))) }
func capString(s string, n int) string {
	u := utf16.Encode([]rune(s))
	if len(u) <= n {
		return s
	}
	return string(utf16.Decode(u[:max(0, n-1)])) + "…"
}
func short(s string, n int) string { return capString(strings.Join(strings.Fields(s), " "), n) }
func packet(h Object, goal, txt string) Object {
	g := asStr(h["goal"])
	if g == "" {
		g = goal
	}
	if g == "" {
		g = "Complete the delegated task."
	}
	cc := lines(h["context"])
	if len(cc) == 0 && short(txt, 320) != "" {
		cc = []string{short(txt, 320)}
	}
	deliver := asStr(h["deliverable"])
	if deliver == "" {
		deliver = "Return a concise summary of the work completed and the important outcomes."
	}
	wb := asStr(h["writeBack"])
	switch wb {
	case "summary", "artifact", "decision", "patch":
	default:
		wb = "summary"
	}
	return Object{"goal": g, "context": cc, "constraints": lines(h["constraints"]), "deliverable": deliver, "acceptanceCriteria": lines(h["acceptanceCriteria"]), "artifactRefs": lines(h["artifactRefs"]), "writeBack": wb}
}
func prompt(txt string, p Object) string {
	b := []string{"<handoff>", "Goal: " + st(p["goal"])}
	part := func(label, key string) {
		a := lines(p[key])
		if len(a) > 0 {
			b = append(b, label+":")
			for _, s := range a {
				b = append(b, "- "+s)
			}
		}
	}
	part("Context", "context")
	part("Constraints", "constraints")
	b = append(b, "Deliverable: "+st(p["deliverable"]))
	part("Acceptance criteria", "acceptanceCriteria")
	part("Artifacts to inspect", "artifactRefs")
	b = append(b, "Write back as: "+st(p["writeBack"]), "</handoff>")
	return txt + "\n\n" + strings.Join(b, "\n")
}
func key(prefix string, v any) string {
	b, _ := json.Marshal(v)
	sum := sha256.Sum256(b)
	return prefix + hex.EncodeToString(sum[:])
}
func intersection(parent, child []string, ro bool) []string {
	all := map[string]bool{}
	for _, n := range parent {
		all[n] = true
	}
	seen := map[string]bool{}
	var out []string
	for _, n := range child {
		if n == "subagent" || !all[n] || seen[n] {
			continue
		}
		if ro {
			switch n {
			case "read", "read_document", "ls", "grep", "find":
			default:
				continue
			}
		}
		seen[n] = true
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}
func (m *Manager) plan(p Parent, id string, args Object) (string, []Child, error) {
	if p.IsChild || id == "" || p.ProjectID == "" || p.SessionID == "" || p.TurnID == "" || p.MaxSteps < 1 || !filepath.IsAbs(p.Root) {
		return "", nil, errors.New("invalid or nested parent delegation")
	}
	hasGrant := false
	for _, n := range p.Allowed {
		if n == "subagent" {
			hasGrant = true
		}
	}
	if !hasGrant {
		return "", nil, errors.New("parent cannot delegate")
	}
	mode := ""
	parts := []any{}
	for _, k := range []string{"task", "tasks", "chain"} {
		var list []any
		if k == "task" {
			if strings.TrimSpace(st(args[k])) != "" {
				list = []any{args}
			}
		} else {
			list = asList(args[k])
		}
		if len(list) == 0 {
			continue
		}
		if mode != "" {
			return "", nil, errors.New("choose only one delegation mode")
		}
		mode = map[string]string{"task": "single", "tasks": "parallel", "chain": "chain"}[k]
		parts = list
	}
	if len(parts) < 1 || len(parts) > 8 || len(parts) > p.MaxSteps {
		return "", nil, errors.New("invalid child count or insufficient budget")
	}
	children := make([]Child, len(parts))
	mission := key("m_", []string{p.ProjectID, p.SessionID, p.TurnID})
	for i, item := range parts {
		row := object(item)
		task := strings.TrimSpace(st(row["task"]))
		if task == "" || length(task) > 12000 {
			return "", nil, errors.New("child prompt empty or exceeds 12000 UTF-16 units")
		}
		ag := strings.ToLower(strings.TrimSpace(st(row["agent"])))
		if ag == "" {
			ag = "worker"
		}
		ln, ok := m.Profiles[ag]
		if !ok {
			return "", nil, errors.New("unknown or unavailable lane: " + ag)
		}
		h := object(row["handoff"])
		sprintAttempts := 0
		if v := object(h["harness"]); v["enabled"] == true {
			if v["resume"] == true {
				return "", nil, errors.New("use scoped recovery by previous turn/call; unscoped resumed execution is disabled")
			}
			sprintAttempts = 5
			if n, ok := v["maxIterationsPerSprint"].(float64); ok {
				sprintAttempts = min(20, max(1, int(n)))
			}
			if n, ok := v["maxIterationsPerSprint"].(int); ok {
				sprintAttempts = min(20, max(1, n))
			}
		}
		if sprintAttempts > 0 && m.Sprint == nil {
			return "", nil, errors.New("sprint_harness is not enabled on this Go route")
		}
		hb, err := json.Marshal(h)
		if err != nil || len(hb) > 128<<10 {
			return "", nil, errors.New("unsupported handoff payload")
		}
		desc := short("子代理 "+ag+"："+short(task, 40), 80)
		if len(parts) > 1 {
			desc = short(fmt.Sprintf("子代理 %s #%d：%s", ag, i+1, short(task, 40)), 80)
		}
		pkt := packet(h, desc, task)
		taskID := key("task_", []any{mission, id, i})
		budget := p.MaxSteps / len(parts)
		if i < p.MaxSteps%len(parts) {
			budget++
		}
		if ln.MaxSteps > 0 {
			budget = min(budget, ln.MaxSteps)
		}
		model := ln.Model
		if model == "" {
			model = p.Model
		}
		ro := p.ReadOnly || ln.ReadOnly
		children[i] = Child{ID: taskID, ParentSessionID: p.SessionID, ParentTurnID: p.TurnID, SprintAttempts: sprintAttempts, MissionID: mission, SessionID: "task:" + taskID, Agent: ag, Task: task, Prompt: prompt(task, pkt), Handoff: pkt, Index: i, Mode: mode, MaxSteps: budget, Root: filepath.Clean(p.Root), Model: model, System: ln.System, Allowed: intersection(p.Allowed, ln.Allowed, ro), ProtectedPaths: append([]string{}, p.ProtectedPaths...), ReadOnly: ro}
	}
	return mode, children, nil
}
func now() string { return time.Now().UTC().Format(time.RFC3339Nano) }
