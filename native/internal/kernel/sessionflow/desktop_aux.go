package sessionflow

import (
	"agentfusion/native/internal/kernel/auxbudget"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"
)

type auxRates struct {
	Input  float64 `json:"inputPerMillion"`
	Output float64 `json:"outputPerMillion"`
}
type auxRecapTiming struct {
	Idle  int64   `json:"idleDelayMs"`
	Hours float64 `json:"displayIntervalHours"`
}
type desktopAuxConfig struct {
	Model      string          `json:"modelId"`
	Prices     *auxRates       `json:"prices,omitempty"`
	Money      *float64        `json:"moneyLimit"`
	Counts     map[string]int  `json:"dailyCounts,omitempty"`
	Recap      bool            `json:"recapEnabled"`
	Timing     *auxRecapTiming `json:"recap,omitempty"`
	Reflection bool            `json:"reflectionEnabled"`
}

func (p desktopProfile) auxConfig(raw any) (*desktopAuxConfig, error) {
	m := o(raw)
	if m == nil {
		return nil, bad(400, "辅助设置须为对象")
	}
	if e := checkedKeys(m, "modelId", "prices", "moneyLimit", "dailyCounts", "recapEnabled", "reflectionEnabled", "recap"); e != nil {
		return nil, e
	}
	data, e := json.Marshal(m)
	if e != nil || len(data) > 8192 {
		return nil, bad(400, "辅助配置过大")
	}
	a := new(desktopAuxConfig)
	if e = json.Unmarshal(data, a); e != nil {
		return nil, bad(400, "辅助设置类型无效")
	}
	if a.Model != "" && p.find(a.Model) == nil {
		return nil, bad(400, "请先在当前模型目录选择辅助模型")
	}
	if a.Reflection {
		return nil, bad(422, "此 Go 版本尚未启用自动复盘；没有保存或发起请求")
	}
	if a.Recap && a.Model == "" {
		return nil, bad(400, "回顾需要明确选择辅助模型")
	}
	if x := m["prices"]; x != nil {
		rb, _ := json.Marshal(x)
		if _, e = auxbudget.DecodePrices(rb); e != nil {
			return nil, bad(400, "请完整填写辅助模型输入和输出单价")
		}
	}
	if a.Money != nil && (*a.Money < 0 || *a.Money > 1e6) {
		return nil, bad(400, "金额上限无效")
	}
	for k, n := range a.Counts {
		if k != "title" && k != "session_summary" && k != "reflection" || n < 0 || n > 100000 {
			return nil, bad(400, "辅助预算项无效")
		}
	}
	if a.Timing != nil && (a.Timing.Idle < 0 || a.Timing.Idle > 604800000 || a.Timing.Hours < 0 || a.Timing.Hours > 8760) {
		return nil, bad(400, "回顾时间范围无效")
	}
	return a, nil
}
func (v *Server) auxService() *auxbudget.Service {
	if v.desktop == nil {
		return nil
	}
	a := v.desktop.profile.Aux
	if a == nil || a.Model == "" || a.Prices == nil {
		return nil
	}
	svc, e := auxbudget.New(v.gw, v.db, auxbudget.Config{ModelID: a.Model, Prices: &auxbudget.Prices{InputPerMillion: a.Prices.Input, OutputPerMillion: a.Prices.Output}, MoneyLimit: a.Money, DailyCounts: a.Counts})
	if e != nil {
		return nil
	}
	return svc
}
func (v *Server) auxView() any {
	a := v.desktop.profile.Aux
	if a == nil {
		return nil
	}
	m := M{}
	b, _ := json.Marshal(a)
	_ = json.Unmarshal(b, &m)
	if svc := v.auxService(); svc != nil {
		if s, e := svc.Snapshot(v.ctx); e == nil {
			m["usage"] = M{"day": s.Day, "reserved": M{"input": s.Pending.Input, "output": s.Pending.Output, "cost": float64(s.PendingPico) / 1e12, "calls": s.Held}, "spent": M{"input": s.Spent.Input, "output": s.Spent.Output, "cost": float64(s.SpentPico) / 1e12, "calls": s.Calls}, "moneyLimit": a.Money, "costKnown": true}
		}
	}
	return m
}

type auxWork struct{ cancel context.CancelFunc }

func (v *Server) stopAux(key string) {
	if v.desktop == nil {
		return
	}
	if job := v.desktop.auxJobs[key]; job != nil {
		job.cancel()
		delete(v.desktop.auxJobs, key)
	}
}
func (v *Server) resetAux() {
	for key := range v.desktop.auxJobs {
		v.stopAux(key)
	}
}

type auxRecap struct {
	ID          string               `json:"id"`
	GeneratedAt string               `json:"generatedAt"`
	CoveredSeq  int                  `json:"coveredSeq"`
	Sections    map[string][]auxItem `json:"sections"`
}
type auxItem struct {
	Text   string `json:"text"`
	Ref    int    `json:"ref,omitempty"`
	Source string `json:"source,omitempty"`
}
type auxRecord struct {
	AutoName bool
	Revision int64
	Recap    *auxRecap
	Shown    string
	Opened   time.Time
}

var auxPrivate = regexp.MustCompile(`(?i)(?:[a-z]:[\\/]|/(?:home|users)/)[^\s"'，。；]+|(?:api[_-]?key|secret|token|password|passwd|access[_-]?key|密钥|密码|口令|凭证)\s*[:：=]\s*\S+|\b(?:sk-|rk-|gsk-|gh[pousr]_|xox[baprs]-|Bearer\s+)[A-Za-z0-9_./+-]{8,}|\bAKIA[A-Z0-9]{16}\b|\b[A-Fa-f0-9]{32,}\b|\b[A-Za-z0-9+/]{40,}={0,2}\b|\b[\w.%+-]+@[\w.-]+\.[a-z]{2,}\b`)

func auxText(t, key string, limit int) string {
	if key != "" {
		t = strings.ReplaceAll(t, key, "[已隐藏]")
	}
	t = auxPrivate.ReplaceAllString(t, "[已隐藏]")
	r := []rune(strings.TrimSpace(t))
	if len(r) > limit {
		r = r[:limit]
	}
	return string(r)
}
func concrete(t string) bool {
	var b strings.Builder
	for _, r := range strings.ToLower(t) {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			b.WriteRune(r)
		}
	}
	switch b.String() {
	case "", "你好", "您好", "hi", "hello", "hey", "谢谢", "thanks", "thankyou":
		return false
	}
	return true
}
func (v *Server) queueTitle(sid, tid, text string) {
	if v.desktop == nil {
		return
	}
	r := v.records[sid]
	a := v.desktop.profile.Aux
	if r.Active != tid || !r.Aux.AutoName || a == nil || a.Counts != nil && a.Counts["title"] == 0 || !concrete(text) {
		return
	}
	svc := v.auxService()
	if svc == nil {
		return
	}
	r.Aux.AutoName = false // Durable at-most-once mark before any dispatch.
	if e := v.save(r); e != nil {
		return
	}
	rev := r.Aux.Revision
	msg := auxText(text, v.desktop.profile.Config.Key, 400)
	v.auxJob("title:"+sid, sid, svc, 0, func(r record) bool { return r.Aux.Revision == rev }, func(ctx context.Context) (func(*record), bool) {
		out, e := svc.Generate(ctx, auxID(sid, "title", 0), "title", "title: 仅返回简短的会话标题，不要添加解释。", msg, "head")
		if e != nil {
			return nil, false
		}
		t := strings.Trim(strings.TrimSpace(out.Text), "\"'“”")
		if !concrete(t) || strings.ContainsAny(t, "\r\n") || len([]rune(t)) > 80 || auxPrivate.MatchString(t) {
			return nil, false
		}
		return func(r *record) { r.Title = t }, true
	})
}
func auxID(sid, p string, n int) string {
	return fmt.Sprintf("%s:%x", p, sha256.Sum256([]byte(fmt.Sprintf("%s:%d", sid, n))))
}
func (v *Server) queueRecap(sid string) {
	if v.desktop == nil {
		return
	}
	r := v.records[sid]
	a := v.desktop.profile.Aux
	if a == nil || !a.Recap || a.Counts != nil && a.Counts["session_summary"] == 0 || len(r.Messages) < 6 && r.DeliveryTurn == "" {
		return
	}
	svc := v.auxService()
	if svc == nil {
		return
	}
	if len(r.Messages) == 0 {
		return
	}
	covered := seq(r.Messages[len(r.Messages)-1]["seq"])
	if covered <= 0 {
		return
	}
	wait := 10 * time.Minute
	if a.Timing != nil && a.Timing.Idle > 0 {
		wait = time.Duration(a.Timing.Idle) * time.Millisecond
	}
	var lines []string
	refs := map[int]string{}
	for _, m := range r.Messages[max(0, len(r.Messages)-24):] {
		role := s(m["speaker"])
		n := seq(m["seq"])
		if (role != "user" && role != "assistant") || n <= 0 {
			continue
		}
		t := auxText(s(m["content"]), v.desktop.profile.Config.Key, 400)
		if t == "" {
			continue
		}
		refs[n] = role
		lines = append(lines, fmt.Sprintf("%d %s: %s", n, role, t))
	}
	msg := strings.Join(lines, "\n")
	v.auxJob("recap:"+sid, sid, svc, wait, func(r record) bool {
		return r.Active == "" && len(r.Messages) > 0 && seq(r.Messages[len(r.Messages)-1]["seq"]) == covered
	}, func(ctx context.Context) (func(*record), bool) {
		out, e := svc.Generate(ctx, auxID(sid, "recap", covered), "session_summary", "session_summary: 仅输出 JSON {done:[{text,ref}],pending:[{text,ref}],next:[{text,ref}]}。ref 是确实支持条目的消息序号，已完成必须引用助手实际结果。", msg, "tail")
		if e != nil {
			return nil, false
		}
		var items map[string][]auxItem
		if json.Unmarshal([]byte(out.Text), &items) != nil {
			return nil, false
		}
		good := map[string][]auxItem{}
		for _, section := range []string{"done", "pending", "next"} {
			for _, it := range items[section] {
				it.Text = auxText(it.Text, "", 220)
				if it.Text == "" || section == "done" && refs[it.Ref] != "assistant" || it.Ref != 0 && refs[it.Ref] == "" {
					continue
				}
				it.Source = ""
				if section == "next" {
					it.Source = "suggested"
				}
				good[section] = append(good[section], it)
				if len(good[section]) >= 3 {
					break
				}
			}
		}
		if len(good) == 0 {
			return nil, false
		}
		rec := &auxRecap{ID: auxID(sid, "recap", covered), GeneratedAt: now(), CoveredSeq: covered, Sections: good}
		return func(r *record) { r.Aux.Recap = rec }, true
	})
}

// Called under Server.mu. Workers hold the same token across provider dispatch;
// they can never replace a newer result or modify records after a config switch.
func (v *Server) auxJob(key, sid string, svc *auxbudget.Service, delay time.Duration, valid func(record) bool, generate func(context.Context) (func(*record), bool)) {
	d := v.desktop
	if d.auxJobs == nil {
		d.auxJobs = map[string]*auxWork{}
		d.auxSlot = make(chan struct{}, 1)
	}
	v.stopAux(key)
	if v.closing || len(d.auxJobs) >= 128 {
		return
	}
	ctx, cancel := context.WithCancel(v.ctx)
	job := &auxWork{cancel}
	d.auxJobs[key] = job
	v.wg.Add(1)
	go func() {
		defer v.wg.Done()
		defer cancel()
		defer func() {
			v.mu.Lock()
			if d.auxJobs[key] == job {
				delete(d.auxJobs, key)
			}
			v.mu.Unlock()
		}()
		if delay > 0 {
			t := time.NewTimer(delay)
			defer t.Stop()
			select {
			case <-t.C:
			case <-ctx.Done():
				return
			}
		}
		select {
		case d.auxSlot <- struct{}{}:
		case <-ctx.Done():
			return
		}
		defer func() { <-d.auxSlot }()
		check := func() bool {
			r, exists := v.records[sid]
			return !v.closing && exists && ctx.Err() == nil && d.auxJobs[key] == job && valid(r)
		}
		v.mu.Lock()
		ok := check()
		v.mu.Unlock()
		if !ok {
			return
		}
		netctx, stop := context.WithTimeout(ctx, 45*time.Second)
		defer stop()
		apply, ok := generate(netctx)
		if !ok {
			return
		}
		v.mu.Lock()
		v.quiesce(sid)
		if !check() {
			v.mu.Unlock()
			return
		}
		rec := v.records[sid]
		apply(&rec)
		e := v.save(rec)
		view := v.snapshot(rec, false)
		v.mu.Unlock()
		if e == nil {
			v.notify(sid, "updated", view, true)
		}
	}()
}
func (v *Server) recapView(r record, manual bool) M {
	data := r.Aux.Recap
	out := M{"show": false, "fallback": "last_reply", "recap": nil}
	if data == nil {
		return out
	}
	hours := 72.
	a := v.desktop.profile.Aux
	if a == nil || !a.Recap {
		return out
	}
	if a.Timing != nil && a.Timing.Hours > 0 {
		hours = a.Timing.Hours
	}
	opened := r.Aux.Opened
	if opened.IsZero() {
		opened, _ = time.Parse(time.RFC3339Nano, r.Created)
	}
	show := manual || r.Active == "" && r.Aux.Shown != data.ID && time.Since(opened).Hours() >= hours
	if show {
		out["show"] = true
		out["recap"] = data
		out["stale"] = len(r.Messages) > 0 && seq(r.Messages[len(r.Messages)-1]["seq"]) > data.CoveredSeq
	}
	return out
}
