package persistence

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const approvalPrefix = "agentfusion/go-pilot-approval-audit/"

var auditKeys = map[string]bool{"id": true, "request_id": true, "tool": true, "decision": true, "scope": true, "by": true, "status": true, "room_id": true, "session_id": true, "bot_id": true, "reason": true, "ts": true}

// Only fixed metadata may be persisted. No model arguments, prompt, clipboard,
// file paths, arbitrary reason text or bearer credential enters this namespace.
func approvalJSON(m map[string]any) (string, string, error) {
	if len(m) != len(auditKeys) {
		return "", "", errors.New("invalid pilot audit fields")
	}
	for k, v := range m {
		s, ok := v.(string)
		if !auditKeys[k] || !ok || s == "" || len(s) > 512 || strings.ContainsFunc(s, unicode.IsControl) {
			return "", "", errors.New("invalid pilot audit metadata")
		}
	}
	seq, e := strconv.ParseInt(m["id"].(string), 10, 64)
	if e != nil || seq < 1 || seq > 1<<52 || m["scope"] != "once" || m["bot_id"] != "main" || m["room_id"] != m["session_id"] {
		return "", "", errors.New("invalid audit identity")
	}
	st, d, by := m["status"], m["decision"], m["by"]
	if !((st == "approved" && d == "allow" && by == "user") || (st == "denied" && d == "deny" && by == "user") || ((st == "aborted" || st == "expired") && d == "deny" && by == "system")) {
		return "", "", errors.New("invalid audit outcome")
	}
	if m["reason"] != "仅允许本次已登记的操作" && m["reason"] != "关闭本次试验的隔离浏览器会话" {
		return "", "", errors.New("noncanonical audit reason")
	}
	if _, e = time.Parse(time.RFC3339Nano, m["ts"].(string)); e != nil {
		return "", "", e
	}
	raw, e := json.Marshal(m)
	return fmt.Sprintf("%s%016d", approvalPrefix, seq), string(raw), e
}
func (d *DB) AppendPilotApprovalAudit(m map[string]any) error {
	k, raw, e := approvalJSON(m)
	if e != nil {
		return e
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.tx(func() error {
		if e := d.checkPilot(); e != nil {
			return e
		}
		_, e := d.query("INSERT INTO kv(k,v) VALUES(?,?)", k, raw)
		return e
	})
}
func (d *DB) LoadPilotApprovalAudit() ([]map[string]any, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if e := d.checkPilot(); e != nil {
		return nil, e
	}
	rows, e := d.query("SELECT k,v FROM kv WHERE substr(k,1,?)=? ORDER BY k DESC LIMIT 1000", len(approvalPrefix), approvalPrefix)
	if e != nil {
		return nil, e
	}
	out := make([]map[string]any, len(rows))
	for i, r := range rows {
		var m map[string]any
		if len(r) != 2 || len(r[1].s) > 8192 || json.Unmarshal([]byte(r[1].s), &m) != nil {
			return nil, errors.New("invalid stored pilot audit")
		}
		k, _, e := approvalJSON(m)
		if e != nil || k != r[0].s {
			return nil, errors.New("stored pilot audit identity mismatch")
		}
		out[len(rows)-1-i] = m
	}
	return out, nil
}
