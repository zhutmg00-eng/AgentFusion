package turn

// Tool-result pairing for model requests.
//
// Every provider rejects (or silently mis-replays) an assistant tool_call that
// has no matching tool result. A turn stopped mid-batch, a crash between the
// assistant append and the result append, or an older journal can leave such an
// orphan on disk. The request view therefore gets a synthetic, non-persisted
// result telling the model the outcome is unknown and must not be replayed.

const (
	// AbortedNotRunText marks a call that a stopped turn never dispatched.
	AbortedNotRunText = "已中止·未执行。本轮已停止，此调用没有执行；如仍需要，请在新的回合重新判断后再调用。"
	// MissingResultText is the request-only stand-in for a lost result.
	MissingResultText = "工具结果缺失。执行状态未知，勿重放；先核实结果，勿重复写入。"
)

func abortedResult(call Object) Object {
	return Object{
		"toolCallId": call["id"],
		"toolName":   call["name"],
		"content":    []any{Object{"type": "text", "text": AbortedNotRunText}},
		"isError":    true,
		"recovery":   Object{"kind": "aborted", "executed": false, "hint": "操作已取消，停止重试。"},
		"durationMs": 0,
	}
}

// PairToolResults returns hist unchanged when every assistant tool_call has a
// tool result among the tool messages that directly follow it. Otherwise it
// returns a copy with a synthetic error result inserted after those messages,
// in call order. The input slice is never modified.
func PairToolResults(hist []Object) []Object {
	var out []Object
	changed := false
	for i := 0; i < len(hist); i++ {
		m := hist[i]
		if out != nil {
			out = append(out, m)
		}
		if m["role"] != "assistant" {
			continue
		}
		var calls []Object
		for _, x := range blocks(m["content"]) {
			if b := obj(x); b["type"] == "tool_call" && str(b["id"]) != "" {
				calls = append(calls, b)
			}
		}
		if len(calls) == 0 {
			continue
		}
		seen := map[string]bool{}
		j := i + 1
		for ; j < len(hist) && hist[j]["role"] == "tool"; j++ {
			seen[str(hist[j]["toolCallId"])] = true
		}
		var missing []Object
		for _, c := range calls {
			if !seen[str(c["id"])] {
				missing = append(missing, c)
			}
		}
		if len(missing) == 0 {
			continue
		}
		if !changed {
			changed = true
			out = append(make([]Object, 0, len(hist)+len(missing)), hist[:i+1]...)
		}
		out = append(out, hist[i+1:j]...)
		for _, c := range missing {
			out = append(out, Object{"role": "tool", "toolCallId": str(c["id"]), "toolName": str(c["name"]), "content": []any{Object{"type": "text", "text": MissingResultText}}, "isError": true, "synthetic": true})
		}
		i = j - 1
	}
	if !changed {
		return hist
	}
	return out
}
