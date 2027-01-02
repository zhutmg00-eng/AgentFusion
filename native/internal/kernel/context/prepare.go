package contextview

import (
	"math"
	"regexp"
	"sort"
	"strings"
)

type Input struct {
	ArchiveReserve       int // explicit only; deducted before invoking a summarizer
	Snapshot             Snapshot
	Model                Object
	System               string
	Tools                []any    // tools are already authorized; context never expands this list
	Override             Messages // nil = replay the selected branch
	Budget               *Budget
	Suspension           Object // persisted on session; only applies to matching compaction
	FailedLeaf           string // last soft-summary failure (turn-local; no cross-session reuse)
	KeepRecent, MinSteps int    // zero means defaults 4 and 2; negative MinSteps disables throttling
	Force                bool
}
type Result struct {
	Messages    Messages
	Budget      Budget
	Measurement Measurement
	Cut         Cut
	Reason      string
	LastUsage   Object
}

// Prepare returns a projection and a cut *proposal*. A ready cut must go through
// a summarizer and atomic expected-leaf commit, never commit the projection itself.
// Even if a soft summary fails, an over-budget result must not be sent to the model.
func Prepare(in Input) Result {
	return prepareWithUsage(in, PriorUsage(in.Snapshot, st(in.Model["id"])))
}

// prepareWithUsage also accepts the previous same-model usage resolved by the owning session reader.
func prepareWithUsage(in Input, usage Object) Result {
	b := NewTurnBudget(in.Model)
	if in.Budget != nil {
		b = *in.Budget
	}
	s := in.Snapshot
	msgs := in.Override
	if msgs == nil {
		msgs = s.Messages
	}

	susp := in.Suspension
	if in.Force {
		susp = nil
	}
	if id := st(susp["entryId"]); id != "" {
		if s.LastCompaction < 0 || s.LastCompaction >= len(s.Branch) || id != st(s.Branch[s.LastCompaction]["entryId"]) {
			susp = nil
		}
	}
	view := ProjectMessages(msgs, in.Model, b.Available()-EstimateRequestTokens(in.System, nil, in.Tools))
	m := b.Measure(in.System, view, in.Tools, usage, susp)
	out := Result{Messages: view, Budget: b, Measurement: m, LastUsage: usage}
	if !in.Force && in.FailedLeaf != "" {
		found := false
		n := 0
		for _, e := range s.Branch {
			if found && obj(obj(e["payload"])["message"])["role"] == "assistant" {
				n++
			}
			if e["entryId"] == in.FailedLeaf {
				found = true
			}
		}
		if found && n < 2 && !m.OverBudget {
			out.Reason = "throttled"
			return out
		}
	}
	emergency := !in.Force && m.OverBudget
	if !in.Force && m.ThresholdReached {
		pruned := PruneToolHistory(view, pruneTarget(m.EffectiveTokens, b), emergency)
		after := b.Measure(in.System, pruned, in.Tools, usage, susp)
		if after.EstimatedTokens != m.EstimatedTokens && (!after.ThresholdReached || emergency && !after.OverBudget) {
			out.Reason = "pruned"
			out.Measurement = after
			out.Messages = pruned
			return out
		}
	}
	if !in.Force && s.LastCompaction >= 0 {
		added := 0
		switched := false
		for _, e := range s.Branch[s.LastCompaction+1:] {
			if e["kind"] == "message" {
				added++
			}
			if e["kind"] == "model_change" {
				switched = true
			}
		}
		steps := in.MinSteps
		if steps == 0 {
			steps = 2
		}
		small := added < steps || m.ThresholdReached && !emergency && added > 0 && float64(EstimateRequestTokens("", view[max(0, len(view)-added):], nil)) < math.Min(1024, float64(b.Available())*.1)
		if added == 0 && !(emergency && switched) || !emergency && steps > 0 && small {
			out.Reason = "throttled"
			return out
		}
	}
	if !in.Force && m.Suspended {
		out.Reason = "suspended"
		return out
	}
	if !in.Force && !m.ShouldCompact {
		out.Reason = "below_threshold"
		return out
	}
	keep := in.KeepRecent
	if keep <= 0 {
		keep = 4
	}
	out.Cut = PlanCut(s, view, b, in.System, in.Tools, keep, in.Force, m)
	out.Reason = out.Cut.Reason
	return out
}

// FinalView applies last-resort relief only when the prepared request is still too large.
func FinalView(r Result, system string, tools []any) Result {
	if !r.Measurement.OverBudget {
		return r
	}
	r.Messages = PruneToolHistory(r.Messages, int(math.Ceil(r.Measurement.EffectiveTokens-float64(r.Budget.Available()))), true)
	r.Measurement = r.Budget.Measure(system, r.Messages, tools, r.LastUsage, nil)
	if r.Measurement.OverBudget {
		r.Messages = omitToolImages(r.Messages)
		r.Measurement = r.Budget.Measure(system, r.Messages, tools, r.LastUsage, nil)
	}
	return r
}

// CanonicalizeToolSpecs is stable on ties, in JS UTF-16 code-unit order rather than locale/rune order.
func CanonicalizeToolSpecs(tools []any) []any {
	out := append([]any{}, tools...)
	sort.SliceStable(out, func(i, j int) bool {
		a, b := units(jsString(obj(out[i])["name"])), units(jsString(obj(out[j])["name"]))
		for k := 0; k < min(len(a), len(b)); k++ {
			if a[k] != b[k] {
				return a[k] < b[k]
			}
		}
		return len(a) < len(b)
	})
	return out
}

var constraintRE = regexp.MustCompile("(?i)必须|禁止|不得|不要|不允许|务必|只允许|不可|\\b(?:must|never|do not|required)\\b")

func renderBlocks(c any) string {
	if s, ok := c.(string); ok {
		return s
	}
	var p []string
	for _, x := range array(c) {
		b := obj(x)
		switch b["type"] {
		case "text":
			p = append(p, jsString(b["text"]))
		case "image":
			p = append(p, "[image]")
		}
	}
	return strings.Join(p, "\n")
}

// UserConstraints never promotes tool/assistant text to user instructions.
func UserConstraints(prior []string, prefix Messages, tokenLimit int) []string {
	seen := map[string]bool{}
	var all []string
	add := func(s string) {
		if !seen[s] {
			seen[s] = true
			all = append(all, s)
		}
	}
	for _, p := range prior {
		add(p)
	}
	for _, m := range prefix {
		if m["role"] != "user" || m["synthetic"] == true {
			continue
		}
		for _, l := range strings.Split(strings.ReplaceAll(renderBlocks(m["content"]), "\r\n", "\n"), "\n") {
			if constraintRE.MatchString(l) {
				add(jsTrim(l))
			}
		}
	}
	keep := []string{}
	for i := len(all) - 1; i >= 0; i-- {
		cost := EstimateTokens(all[i]) + 1
		if cost > tokenLimit {
			continue
		}
		keep = append(keep, all[i])
		tokenLimit -= cost
	}
	for i, j := 0, len(keep)-1; i < j; i, j = i+1, j-1 {
		keep[i], keep[j] = keep[j], keep[i]
	}
	return keep
}

// pruneTarget rounds the savings the threshold asks for up to whole steps of a
// quarter of the input budget. Pruning is recomputed from the full history on
// every request, so an exact target moves the fold boundary by one message per
// step and breaks the provider's prefix cache every step; a stepped target
// keeps the same messages folded until the history grows by another step.
func pruneTarget(effective float64, b Budget) int {
	need := effective - math.Floor(float64(b.Available())*b.Threshold*.9)
	if need <= 0 {
		return 0
	}
	step := math.Max(2048, float64(b.Available())/4)
	return int(math.Ceil(need/step) * step)
}
