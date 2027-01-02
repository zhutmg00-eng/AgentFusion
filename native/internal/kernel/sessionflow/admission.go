package sessionflow

import (
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"strings"
	"time"
)

// All transitions use Server.mu. Reservations never confer durable authority.
// Claim only after any wait that releases that lock and bind before returning.
type admission struct {
	scope, state, sid, turn string
	expires                 time.Time
}

func (v *Server) admissionAPI(path string, b M) (int, any, error) {
	d := v.desktop
	now := time.Now()
	for key, a := range d.tickets {
		if !now.Before(a.expires) {
			delete(d.tickets, key)
		}
	}
	if path == "/api/session-admission/cancel" {
		token := s(b["admission_id"])
		a := d.tickets[token]
		if a == nil {
			return 200, M{"state": "unknown"}, nil
		}
		switch a.state {
		case "reserved":
			a.state = "cancelled"
		case "accepted":
			a.state = "settled"
			if r := v.runs[a.sid]; r != nil && r.id == a.turn && v.records[a.sid].Active == a.turn {
				r.stop()
				a.state = "stopped"
			}
		}
		return 200, M{"state": a.state}, nil
	}
	scope := s(b["scope"])
	op, target, _ := strings.Cut(scope, ":")
	if !(op == "create" && reqID.MatchString(target) || op == "send" && validID.MatchString(target)) {
		return 0, nil, bad(400, "无效的准入作用域")
	}
	if len(d.tickets) >= 512 {
		for k, a := range d.tickets {
			if a.state != "reserved" && (a.state != "accepted" || v.records[a.sid].Active != a.turn) {
				delete(d.tickets, k)
				break
			}
		}
	}
	if len(d.tickets) >= 512 {
		return 0, nil, bad(429, "准入窗口已满")
	}
	if d.tickets == nil {
		d.tickets = map[string]*admission{}
	}
	var raw [24]byte
	if _, e := rand.Read(raw[:]); e != nil {
		return 0, nil, e
	}
	token := hex.EncodeToString(raw[:])
	d.tickets[token] = &admission{scope: scope, state: "reserved", expires: now.Add(2 * time.Minute)}
	return 201, M{"admission_id": token}, nil
}

func (v *Server) claim(req *http.Request, scope string) (*admission, error) {
	ids := req.Header.Values("X-AF-Admission")
	if len(ids) == 0 {
		return nil, nil
	}
	if v.desktop != nil && len(ids) == 1 {
		a := v.desktop.tickets[ids[0]]
		if a != nil && a.state == "reserved" && a.scope == scope && time.Now().Before(a.expires) && req.Context().Err() == nil {
			a.state = "settled"
			return a, nil
		}
	}
	return nil, bad(409, "提交已取消、已使用或已失效")
}

func (a *admission) bind(r record) {
	if a != nil && r.Active != "" {
		a.state = "accepted"
		a.sid = r.ID
		a.turn = r.Active
	}
}
