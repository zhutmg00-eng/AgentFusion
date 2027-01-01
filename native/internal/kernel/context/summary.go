package contextview

import (
	"context"
	"errors"
	"regexp"
	"strings"
)

const ArchivePointer = "被折叠的原文已归档："

var sectionTitles = []string{"目标与约束", "已完成的工作", "关键工具结果", "未完成事项与下一步"}
var sectionPatterns = []*regexp.Regexp{regexp.MustCompile("(?i)目标与约束|约束|constraints?"), regexp.MustCompile("(?i)已完成的工作|已完成|完成的工作|completed|done"), regexp.MustCompile("(?i)关键工具结果|工具结果|工具证据|tool\\s*results?|evidence"), regexp.MustCompile("(?i)未完成事项与下一步|未完成事项|下一步|active\\s*work|next\\s*steps?")}
var listRE = regexp.MustCompile("^\\s*(?:[-*•]|\\d+[.、)])\\s+")
var headerRE = regexp.MustCompile("^#{1,6}\\s*")

func heading(line string) (int, string) {
	s := jsTrim(line)
	if s == "" || unitsLen(s) > 80 || listRE.MatchString(s) {
		return -1, ""
	}
	s = headerRE.ReplaceAllString(s, "")
	s = strings.TrimSuffix(strings.TrimPrefix(s, "**"), "**")
	s = strings.TrimSuffix(strings.TrimPrefix(s, "【"), "】")
	pairs := [][2]string{}
	if i := strings.IndexAny(s, ":："); i > 0 && unitsLen(s[:i]) <= 40 {
		r := []rune(s[i:])
		pairs = append(pairs, [2]string{jsTrim(s[:i]), jsTrim(string(r[1:]))})
	}
	pairs = append(pairs, [2]string{jsTrim(strings.TrimRight(jsTrim(s), "-—–")), ""})
	for _, p := range pairs {
		if p[0] == "" || strings.ContainsAny(p[0], "。.!?！？") {
			continue
		}
		for j, re := range sectionPatterns {
			if re.MatchString(p[0]) {
				return j, p[1]
			}
		}
	}
	return -1, ""
}
func StripSummaryFurniture(s string) string {
	out := []string{}
	skip := false
	for _, l := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		t := jsTrim(l)
		if strings.HasPrefix(t, "历史用户要求摘录") {
			skip = true
			continue
		}
		if strings.HasPrefix(t, ArchivePointer) {
			continue
		}
		if skip {
			if k, _ := heading(l); k < 0 {
				continue
			}
			skip = false
		}
		out = append(out, l)
	}
	return strings.Join(out, "\n")
}

type sections struct {
	lead   []string
	bodies map[int][]string
	order  []int
}

func parseSections(s string) sections {
	p := sections{bodies: map[int][]string{}}
	current := -1
	for _, l := range strings.Split(StripSummaryFurniture(s), "\n") {
		if k, r := heading(l); k >= 0 {
			current = k
			if _, ok := p.bodies[k]; !ok {
				p.order = append(p.order, k)
				p.bodies[k] = []string{}
			}
			if r != "" {
				p.bodies[k] = append(p.bodies[k], r)
			}
			continue
		}
		if current >= 0 {
			if t := jsTrim(l); t != "" {
				p.bodies[current] = append(p.bodies[current], t)
			}
		} else {
			p.lead = append(p.lead, l)
		}
	}
	return p
}
func label(s string) string {
	s = listRE.ReplaceAllString(s, "")
	if i := strings.IndexAny(s, ":："); i > 0 && unitsLen(s[:i]) <= 40 {
		return strings.ToLower(jsTrim(s[:i]))
	}
	return ""
}
func FinalizeSummary(summary, previous string, maxTokens int) string {
	base := StripSummaryFurniture(summary)
	next, prev := parseSections(base), parseSections(previous)
	room := maxTokens - EstimateTokens(base)
	take := func(ls []string) []string {
		lines := []string{}
		chars := 0
		for _, l := range ls {
			size := unitsLen(l) + 1
			cost := EstimateTokens(l) + 1
			if len(lines) >= 12 || chars+size > 1500 || cost > room {
				break
			}
			chars += size
			room -= cost
			lines = append(lines, l)
		}
		return lines
	}
	present, labels := map[string]bool{}, map[string]bool{}
	for _, l := range next.bodies[0] {
		present[l] = true
		if k := label(l); k != "" {
			labels[k] = true
		}
	}
	var missing []string
	for _, l := range prev.bodies[0] {
		if (!listRE.MatchString(l) && !constraintRE.MatchString(l)) || present[l] || labels[label(l)] {
			continue
		}
		if !listRE.MatchString(l) {
			l = "- " + l
		}
		missing = append(missing, l)
	}
	opened := false
	if lines := take(missing); len(lines) > 0 {
		if _, ok := next.bodies[0]; !ok {
			opened = true
		}
		next.bodies[0] = append(next.bodies[0], lines...)
	}
	block := func(k int, ls []string) string {
		return strings.TrimRight(sectionTitles[k]+"：\n"+strings.Join(ls, "\n"), " \t\r\n")
	}
	var parts []string
	if lead := jsTrim(strings.Join(next.lead, "\n")); lead != "" {
		parts = append(parts, lead)
	}
	for _, k := range next.order {
		if opened && k > 0 {
			parts = append(parts, block(0, next.bodies[0]))
			opened = false
		}
		parts = append(parts, block(k, next.bodies[k]))
	}
	if opened {
		parts = append([]string{block(0, next.bodies[0])}, parts...)
	}
	additions := []string{}
	for k := 1; k < 4; k++ {
		if len(next.bodies[k]) == 0 {
			if ls := take(prev.bodies[k]); len(ls) > 0 {
				additions = append(additions, block(k, ls))
			}
		}
	}
	text := strings.Join(parts, "\n\n")
	if len(additions) > 0 {
		text = strings.TrimRight(text, " \t\r\n") + "\n\n" + strings.Join(additions, "\n\n")
	}
	return text
}

type Summarizer func(context.Context, Messages, int, string) (string, Object, error)

// Committer must check cancellation and expected leaf and commit in ONE transaction.
// If side effects are uncertain the caller must not retry the failed operation automatically.
// Disk-backed callers needing archive files must implement a separate adapter, not opt out invisibly.
type Committer func(ctx context.Context, expectedLeaf string, entryPayload Object) (Snapshot, error)

var ErrStale = errors.New("context branch changed")

type CompactOutcome struct {
	Result  Result
	Payload Object
	Reason  string
	Err     error
}

// Compact executes an archive-disabled context transaction as used by headless/ephemeral sessions.
// Caller owns session serialization and may retain failure/suspension data. It never makes two model requests.
func Compact(ctx context.Context, in Input, summarize Summarizer, commit Committer) (out CompactOutcome) {
	if err := ctx.Err(); err != nil {
		return CompactOutcome{Reason: "aborted", Err: err}
	}
	r := Prepare(in)
	out.Result = r
	out.Reason = r.Reason
	if r.Reason != "ready" {
		out.Result = FinalView(r, in.System, in.Tools)
		return
	}
	if summarize == nil || commit == nil {
		out.Reason = "needs_compaction"
		return
	}
	reason := "auto"
	if in.Force {
		reason = "manual"
	}
	var prior Object
	if i := in.Snapshot.LastCompaction; i >= 0 && i < len(in.Snapshot.Branch) {
		prior = obj(in.Snapshot.Branch[i]["payload"])
	}
	var old []string
	for _, v := range array(prior["constraints"]) {
		if s, ok := v.(string); ok {
			old = append(old, s)
		}
	}
	constraints := UserConstraints(old, r.Cut.Prefix, min(512, r.Cut.Allowance/4-24))
	quotes := ""
	if len(constraints) > 0 {
		quotes = "\n历史用户要求摘录（后续变更优先）\n" + strings.Join(constraints, "\n")
	}
	cap := r.Cut.Allowance - EstimateTokens(quotes) - max(0, in.ArchiveReserve)
	if cap <= 0 {
		out.Reason = "no_room"
		return
	}
	summary, usage, err := summarize(ctx, r.Cut.Prefix, cap, reason)
	if ctx.Err() != nil {
		out.Reason = "aborted"
		out.Err = ctx.Err()
		return
	}
	if err != nil {
		out.Reason = "summary_failed"
		out.Err = err
		return
	}
	summary = jsTrim(summary)
	if summary == "" {
		out.Reason = "empty_summary"
		return
	}
	if EstimateTokens(summary) > cap {
		out.Reason = "summary_failed"
		out.Err = errors.New("summary exceeds token budget")
		return
	}
	summary = FinalizeSummary(summary, st(prior["summary"]), cap)
	payload := Object{"keepFromEntryId": r.Cut.KeepFromEntryID, "reason": reason, "summary": summary + quotes}
	if len(constraints) > 0 {
		payload["constraints"] = constraints
	}
	if usage != nil {
		payload["usage"] = usage
	}
	s, err := commit(ctx, in.Snapshot.LeafEntryID, payload)
	if err != nil {
		out.Err = err
		if errors.Is(err, ErrStale) {
			out.Reason = "stale"
		} else {
			out.Reason = "commit_failed"
		}
		return
	}
	out.Payload = payload
	view := ProjectMessages(s.Messages, in.Model, r.Budget.Available()-EstimateRequestTokens(in.System, nil, in.Tools))
	r.Messages = view
	r.LastUsage = nil
	r.Measurement = r.Budget.Measure(in.System, view, in.Tools, nil, nil)
	out.Result = FinalView(r, in.System, in.Tools)
	out.Reason = reason
	return
}
