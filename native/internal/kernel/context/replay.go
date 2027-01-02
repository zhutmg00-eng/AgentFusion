package contextview

import (
	"errors"
	"fmt"
	"math"
	"time"
)

const SummaryPrefix = "[Context summary]"

type Snapshot struct {
	Branch         []Object
	Messages       Messages
	MessageEntries []Object
	LeafEntryID    string
	LastCompaction int
}

// BranchForLeaf selects only entries on a particular session's lineage. Missing parents
// fail closed; a second session using the same entry names cannot supply the first's data.
func BranchForLeaf(entries []Object, session, leaf string) ([]Object, error) {
	by := make(map[string]Object)
	for _, e := range entries {
		if st(e["sessionId"]) != session {
			continue
		}
		id := st(e["entryId"])
		if id == "" {
			return nil, errors.New("missing entry id")
		}
		if _, ok := by[id]; ok {
			return nil, errors.New("duplicate entry id")
		}
		by[id] = e
	}
	out := []Object{}
	seen := map[string]bool{}
	for leaf != "" {
		e := by[leaf]
		if e == nil || seen[leaf] {
			return nil, errors.New("invalid branch ancestry")
		}
		seen[leaf] = true
		out = append(out, e)
		leaf = st(e["parentId"])
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, nil
}
func ReplayBranch(branch []Object, now func() time.Time) (Snapshot, error) {
	s := Snapshot{Branch: branch, Messages: Messages{}, MessageEntries: []Object{}, LastCompaction: -1}
	if len(branch) > 0 {
		s.LeafEntryID = st(branch[len(branch)-1]["entryId"])
	}
	for i, e := range branch {
		if e["kind"] == "compaction" {
			s.LastCompaction = i
		}
	}
	start := 0
	if idx := s.LastCompaction; idx >= 0 {
		e := branch[idx]
		payload := obj(e["payload"])
		summary, ok := payload["summary"].(string)
		if !ok {
			return Snapshot{}, fmt.Errorf("compaction %q: missing summary", st(e["entryId"]))
		}
		start = idx + 1
		if k := st(payload["keepFromEntryId"]); k != "" {
			start = -1
			for i, item := range branch {
				if item["entryId"] == k {
					start = i
					break
				}
			}
			if start < 0 || start >= idx {
				return Snapshot{}, errors.New("invalid compaction boundary")
			}
		}
		tm, err := time.Parse(time.RFC3339Nano, st(e["createdAt"]))
		if err != nil {
			if now == nil {
				now = time.Now
			}
			tm = now()
		}
		s.Messages = append(s.Messages, Object{"role": "user", "content": []any{Object{"type": "text", "text": SummaryPrefix + "\n" + summary}}, "synthetic": true, "timestamp": tm.UnixMilli()})
	}
	for _, e := range branch[start:] {
		if e["kind"] == "message" {
			if m := obj(obj(e["payload"])["message"]); m != nil {
				s.MessageEntries = append(s.MessageEntries, e)
				s.Messages = append(s.Messages, m)
			}
		}
	}
	return s, nil
}

// PriorUsage is branch- and model-scoped: a model change or compaction fences prior usage.
func PriorUsage(s Snapshot, model string) Object {
	for i := len(s.Branch) - 1; i >= 0; i-- {
		e := s.Branch[i]
		if e["kind"] == "compaction" || e["kind"] == "model_change" {
			return nil
		}
		m := obj(obj(e["payload"])["message"])
		if m["role"] != "assistant" {
			continue
		}
		if m["model"] != model || obj(m["usage"]) == nil {
			return nil
		}
		u := copyObject(obj(m["usage"]))
		if x, ok := m["promptEstimate"]; ok {
			u["promptEstimate"] = x
		}
		return u
	}
	return nil
}

type Cut struct {
	First           int
	KeepFromEntryID string
	Prefix, Tail    Messages
	Allowance       int
	Reason          string
}

// PlanCut selects complete tool batches and the accompanying synthetic continuation.
// Returns a pure plan, not a summary archive write or permission to commit one.
func PlanCut(s Snapshot, messages Messages, b Budget, system string, tools []any, keep int, force bool, measured Measurement) Cut {
	es := s.MessageEntries
	count := len(es)
	if count == 0 {
		return Cut{Reason: "too_short"}
	}
	at := func(i int) Object { return obj(obj(es[i]["payload"])["message"]) }
	batch := func(i int) int {
		for i > 0 && at(i)["role"] == "tool" {
			i--
		}
		return i
	}
	first := batch(max(0, count-max(1, keep)))
	last := count - 1
	for last > 0 && at(last)["synthetic"] == true {
		last--
	}
	last = batch(last)
	first = min(first, last)
	history := b.Available() - EstimateRequestTokens(system, nil, tools)
	overhead := 4 + EstimateTokens(SummaryPrefix+"\n")
	expected := count
	if s.LastCompaction >= 0 {
		expected++
	}
	aligned := len(messages) == expected
	offset := len(messages) - count
	emergency := measured.OverBudget && !force
	if !force && aligned && history > overhead && (emergency || count <= keep) {
		start := last
		cost := EstimateRequestTokens("", messages[offset+start:], nil)
		for start > first {
			prev := batch(start - 1)
			cost += EstimateRequestTokens("", messages[offset+prev:offset+start], nil)
			if float64(cost+overhead) > float64(history)*.75 {
				break
			}
			start = prev
		}
		first = max(first, start)
	}
	summaryOnly := emergency && s.LastCompaction >= 0 && aligned && first == 0
	id := st(es[first]["entryId"])
	if (!summaryOnly && first <= 0) || id == "" {
		return Cut{Reason: "too_short"}
	}
	prefix, tail := messages, Messages{}
	if aligned {
		prefix = messages[:offset+first]
		tail = messages[offset+first:]
	}
	room := history - overhead - EstimateRequestTokens("", tail, nil)
	if emergency && room < 1 {
		reduced := PruneToolHistory(tail, math.MaxInt, true)
		room = history - overhead - EstimateRequestTokens("", reduced, nil)
		if room < 1 {
			room = history - overhead - EstimateRequestTokens("", omitToolImages(reduced), nil)
		}
	}
	displaced := EstimateRequestTokens("", prefix, nil)
	allowance := room
	if !force {
		allowance = min(room, int(math.Floor(float64(displaced)*.7))-overhead)
	}
	if allowance < 1 || !force && !emergency && measured.MeasuredTokens == 0 && float64(displaced) < math.Min(512, float64(history)*.1) {
		return Cut{Reason: "no_room"}
	}
	return Cut{first, id, prefix, tail, allowance, "ready"}
}
func omitToolImages(msgs Messages) Messages {
	out := append(Messages(nil), msgs...)
	for i, m := range msgs {
		if m["role"] != "tool" {
			continue
		}
		if v, ok := m[factsKey].(rowViews); ok {
			if next, changed := applyView(m, v, -1); changed {
				out[i] = next
			}
			continue
		}
		bl := array(m["content"])
		var arr []any
		for j, v := range bl {
			if typ := obj(v)["type"]; typ == "image" || typ == scopedImage {
				if arr == nil {
					arr = append([]any(nil), bl...)
				}
				arr[j] = Object{"type": "text", "text": "\n[图片未发送：超过模型上下文预算，请勿推测画面内容。]\n"}
			}
		}
		if arr != nil {
			out[i] = copyObject(m)
			out[i]["content"] = arr
		}
	}
	return out
}
