package views

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// Exercise the real approval view, with an in-memory controller and a harmless
// action counter. A grant for one foreground request never releases its peer.
func TestForegroundApprovalKeyboardIsolation(t *testing.T) {
	for _, key := range []struct {
		name string
		key  ui.Key
	}{{"Enter", ui.KeyEnter}, {"Space", ui.KeySpace}} {
		for _, allow := range []bool{false, true} {
			name := "deny"
			want := DecideDeny
			if allow {
				name = "once"
				want = DecideApproveOnce
			}
			t.Run(key.name+"/"+name, func(t *testing.T) {
				m := approvalModel(Approval{ID: "one", Tool: "foreground", OnceOnly: true}, Approval{ID: "two", Tool: "foreground", OnceOnly: true})
				var decisions []ApprovalDecision
				executed := map[string]int{}
				a := Actions{OnApproval: func(id string, d ApprovalDecision) {
					decisions = append(decisions, d)
					if id != "one" || len(decisions) != 1 {
						t.Fatalf("unexpected decision %s %v", id, decisions)
					}
					if d == DecideApproveOnce {
						executed[id]++
					}
					detail := *m.Current()
					pending := append([]Approval(nil), detail.Approvals...)
					detail.Approvals = pending[1:]
					m.SetDetail(&detail)
				}}
				tt := openTester(t, m, a, 1320, 860)
				defer tt.Close()
				tt.Advance(time.Second)
				if err := tt.Focus("拒绝"); err != nil {
					t.Fatal(err)
				}
				if allow {
					tt.Key(0, ui.KeyTab)
					if !tt.Focused("允许一次") {
						t.Fatal("Tab did not move to the one-time grant")
					}
				} else if !tt.Focused("拒绝") {
					t.Fatal("deny did not receive focus")
				}
				tt.Key(0, key.key)
				tt.Advance(time.Second)
				if len(decisions) != 1 || decisions[0] != want || executed["two"] != 0 || (allow && executed["one"] != 1) || (!allow && executed["one"] != 0) {
					t.Fatalf("decisions=%v; simulated executions=%v", decisions, executed)
				}
				if p := m.Current().Approvals; len(p) != 1 || p[0].ID != "two" {
					t.Fatalf("peer request changed: %+v", p)
				}
				for _, label := range []string{"本会话允许", "永久允许…"} {
					if _, exists := tt.AccessByRole(ui.RoleButton, label); exists {
						t.Fatalf("unexpected grant scope %s", label)
					}
				}
			})
		}
	}
}
