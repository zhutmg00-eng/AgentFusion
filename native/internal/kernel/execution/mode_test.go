package execution

import "testing"

func TestModeDecisionContract(t *testing.T) {
	for _, mode := range []string{"ask", "smart", "assist", "yolo"} {
		for _, c := range []struct {
			tool                        string
			inside, alwaysRead, limited bool
		}{
			{"read", false, true, false}, {"data_analyze", false, true, false}, {"task_file_save", false, false, true},
			{"write", true, false, true}, {"write", false, false, false}, {"move", true, false, true}, {"move", false, false, false},
		} {
			want := "ask"
			if c.alwaysRead || mode == "yolo" || (mode == "smart" || mode == "assist") && c.limited {
				want = "allow"
			}
			out, e := DecideApprovalMode(M{"tool": c.tool, "mode": mode, "inside": c.inside})
			if e != nil || out["decision"] != want {
				t.Fatalf("%s %s %t %v %v", mode, c.tool, c.inside, out, e)
			}
		}
	}
	for _, bad := range []M{{"tool": "browser_eval", "mode": "yolo", "inside": true}, {"tool": "write", "mode": "other", "inside": true}, {"tool": "read", "mode": "ask", "inside": true}, {"tool": "write", "mode": "ask", "inside": "true"}, {"tool": "write", "mode": "ask", "inside": true, "allow": true}} {
		if _, e := DecideApprovalMode(bad); e == nil {
			t.Fatal("unexpected facts accepted")
		}
	}
}
