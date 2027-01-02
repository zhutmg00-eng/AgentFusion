package sessionflow

import (
	"agentfusion/native/internal/kernel/persistence"
	"encoding/json"
	"errors"
)

// Bound by the standalone host after reconciling deletions and before serving
// any HTTP requests. The pilot keeps its existing Notify callback.
func (v *Server) BindTerminalSink(sink func(persistence.TerminalBatch) (bool, error)) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if sink == nil || v.terminalSink != nil || v.closing || len(v.runs) != 0 {
		return errors.New("invalid terminal sink binding")
	}
	v.terminalSink = sink
	return v.drainTerminal()
}

// Called with v.mu held. Do not clear an item until SQLite has confirmed either
// the first write or the pre-existing receipt for the exact same bytes.
func (v *Server) drainTerminal() error {
	v.terminalPending = true
	for {
		batch, err := v.db.NextTerminal()
		if err != nil {
			return err
		}
		if batch == nil {
			v.terminalPending = false
			return nil
		}
		if _, err = v.terminalSink(*batch); err != nil {
			return err
		}
		if err = v.db.AckTerminal(*batch); err != nil {
			return err
		}
	}
}

func (v *Server) commitTerminal(r record, tid string) error {
	snap := v.snapshot(r, false)
	batch := persistence.TerminalBatch{Session: r.ID, Turn: tid}
	msg := r.Messages[len(r.Messages)-1]
	payloads := [3]M{{"message": msg}, {"turn_id": tid, "state": snap["state"], "error": snap["error"]}, snap}
	for i, kind := range []string{"message", "turn_completed", "updated"} {
		event := M{"topic": "session." + r.ID + "." + kind, "sender": "server", "payload": payloads[i]}
		raw, err := json.Marshal(event)
		if err != nil {
			return err
		}
		if len(raw) > (1<<20)-256 {
			// A client cannot consume a 1 MiB SSE frame. Keep the full message
			// in the session and signal a snapshot refresh on this same topic.
			event["payload"] = M{"session_id": r.ID, "turn_id": tid, "state": r.State, "refresh_required": true}
			raw, err = json.Marshal(event)
			if err != nil {
				return err
			}
		}
		batch.Frames[i] = raw
	}
	if err := v.saveWithTerminal(r, &batch); err != nil {
		return err
	}
	// The business transaction has committed. A failed delivery is retained
	// for startup or the next admission, never a reason to repeat a model call.
	_ = v.drainTerminal()
	return nil
}
