package orchestration

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestSwarmPlanLegacyContract(t *testing.T) {
	b, e := os.ReadFile("testdata/swarm_decisions.json")
	if e != nil {
		t.Fatal(e)
	}
	var x struct {
		Defaults map[string]any
		Cases    []struct {
			Label string
			Input map[string]any
			W     struct {
				OK                                bool
				Mentions, Wake, HeldWake, Breaker []string
				Contains                          string
			}
		}
	}
	if e = json.Unmarshal(b, &x); e != nil {
		t.Fatal(e)
	}
	for _, c := range x.Cases {
		t.Run(c.Label, func(t *testing.T) {
			m := map[string]any{}
			for k, v := range x.Defaults {
				m[k] = v
			}
			for k, v := range c.Input {
				m[k] = v
			}
			raw, _ := json.Marshal(m)
			v, e := PlanSwarm(raw)
			if e != nil {
				t.Fatal(e)
			}
			p := v.(swarmPlan)
			w := c.W
			if p.OK != w.OK {
				t.Fatalf("decision %+v", p)
			}
			if !p.OK {
				if !strings.Contains(p.Reason, w.Contains) {
					t.Errorf("reason %q", p.Reason)
				}
				return
			}
			if !reflect.DeepEqual(p.Mentions, w.Mentions) || !reflect.DeepEqual(p.Wake, w.Wake) || !reflect.DeepEqual(p.HeldWake, w.HeldWake) || !reflect.DeepEqual(p.Breaker, w.Breaker) {
				t.Errorf("routing %+v", p)
			}
		})
	}
}
func TestSwarmRejectMalformedSnapshots(t *testing.T) {
	for _, s := range []string{"null", "{}", `{"members":[{"name":"***"}]}`, "["} {
		if _, e := PlanSwarm(json.RawMessage(s)); e == nil {
			t.Fatalf("accepted %q", s)
		}
	}
}
