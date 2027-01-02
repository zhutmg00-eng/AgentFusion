package execution

// ReviewReply is a pure, versioned computation over a bounded and redacted
// reviewer reply. It never runs a tool, creates a grant, or writes an audit row.
// Only the session owner may take this result through the final recheck and
// durable audit. A false result means "ask a human", not an execution denial.
func ReviewReply(in M) M {
	fail := M{"allowed": false}
	for k := range in {
		switch k {
		case "ok", "answer", "model", "returnedModel", "stopReason", "aborted":
		default:
			return fail
		}
	}
	ok, isBool := in["ok"].(bool)
	aborted, hasAbort := in["aborted"].(bool)
	answer, isText := in["answer"].(string)
	model, hasModel := in["model"].(string)
	if !isBool || !ok || !hasAbort || aborted || !isText || answer != "ALLOW" || !hasModel || model == "" || len(model) > 1024 {
		return fail
	}
	if v, exists := in["returnedModel"]; exists {
		id, ok := v.(string)
		if !ok || id != model {
			return fail
		}
	}
	if v, exists := in["stopReason"]; exists {
		why, ok := v.(string)
		if !ok || (why != "stop" && why != "end_turn") {
			return fail
		}
	}
	return M{"allowed": true}
}
