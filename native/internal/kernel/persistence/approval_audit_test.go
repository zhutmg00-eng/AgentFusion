package persistence

import (
	"path/filepath"
	"testing"
)

func TestPilotApprovalHistoryNeverStoresArguments(t *testing.T) {
	p := filepath.Join(t.TempDir(), "go-pilot.db")
	d, e := OpenPilotBusiness(p)
	if e != nil {
		t.Fatal(e)
	}
	row := map[string]any{"id": "1", "request_id": "test-id", "tool": "browser_close", "decision": "allow", "scope": "once", "by": "user", "status": "approved", "room_id": "s", "session_id": "s", "bot_id": "main", "reason": "关闭本次试验的隔离浏览器会话", "ts": "2027-01-01T00:00:00.000Z"}
	row["args"] = "private"
	if d.AppendPilotApprovalAudit(row) == nil {
		t.Fatal("unexpected argument field accepted")
	}
	delete(row, "args")
	if e = d.AppendPilotApprovalAudit(row); e != nil {
		t.Fatal(e)
	}
	if e = d.AppendPilotApprovalAudit(row); e == nil {
		t.Fatal("duplicate audit record")
	}
	d.Close()
	d, e = OpenPilotBusiness(p)
	if e != nil {
		t.Fatal(e)
	}
	defer d.Close()
	rows, e := d.LoadPilotApprovalAudit()
	if e != nil || len(rows) != 1 || rows[0]["request_id"] != "test-id" || rows[0]["args"] != nil {
		t.Fatal(rows, e)
	}
}
