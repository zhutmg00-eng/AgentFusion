package sessionflow

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

func TestApprovalAuditSurvivesReopenButDoesNotGrant(t *testing.T) {
	gw := httptest.NewServer(http.NotFoundHandler())
	defer gw.Close()
	root := t.TempDir()
	v, e := Open(context.Background(), root, gw.URL, nil)
	if e != nil {
		t.Fatal(e)
	}
	ready := make(chan string, 1)
	result := make(chan bool, 1)
	go func() {
		ok, _ := v.approvals.AskNotify(context.Background(), "s", "t", "c", "browser_close", "sensitive sample must not persist", func(event string, r map[string]any) {
			if event == "approval_requested" {
				ready <- r["id"].(string)
			}
		})
		result <- ok
	}()
	var id string
	select {
	case id = <-ready:
	case <-time.After(time.Second):
		t.Fatal("missing request")
	}
	wire(t, v, "POST", "/api/approvals/"+id, M{"decision": "allow", "scope": "once", "by": "user"}, 200)
	if !<-result {
		t.Fatal("approval not delivered")
	}
	if e = v.Close(); e != nil {
		t.Fatal(e)
	}
	v, e = Open(context.Background(), root, gw.URL, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer v.Close()
	code, resp, _ := v.approvals.HTTP("GET", "/api/approvals/audit", url.Values{"session_id": {"s"}}, nil)
	rows := resp.(map[string]any)["audit"].([]map[string]any)
	if code != 200 || len(rows) != 1 || rows[0]["request_id"] != id {
		t.Fatalf("missing historical decision %#v", resp)
	}
	wire(t, v, "POST", "/api/approvals/"+id, M{"decision": "allow", "scope": "once"}, 409)
	a := wire(t, v, "GET", "/api/approvals", nil, 200)
	if len(a["approvals"].([]any)) != 0 {
		t.Fatal("resurrected pending or grant")
	}
}
