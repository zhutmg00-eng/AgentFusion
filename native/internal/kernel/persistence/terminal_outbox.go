package persistence

import (
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// A complete assistant turn is one outbox item. The immutable bytes are
// captured at commit, so retry never reconstructs an update from newer state.
type TerminalBatch struct {
	Session string
	Turn    string
	Frames  [3]json.RawMessage
}

const terminalPrefix = "agentfusion/go-terminal-v1/"

func (b TerminalBatch) key() string { return terminalPrefix + b.Session + "/" + b.Turn }
func (b TerminalBatch) valid() bool {
	if !validPilotID(b.Session) || !validPilotID(b.Turn) || strings.Contains(b.Session+b.Turn, "/") {
		return false
	}
	for i, kind := range []string{"message", "turn_completed", "updated"} {
		var frame struct {
			Topic, Sender string
			Payload       json.RawMessage
		}
		if !validEventWire(string(b.Frames[i])) || json.Unmarshal(b.Frames[i], &frame) != nil || frame.Sender != "server" || frame.Topic != "session."+b.Session+"."+kind || len(frame.Payload) == 0 {
			return false
		}
	}
	return true
}

func (d *DB) NextTerminal() (*TerminalBatch, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	rows, e := d.query("SELECT k,v FROM kv WHERE substr(k,1,?)=? ORDER BY rowid LIMIT 1", len(terminalPrefix), terminalPrefix)
	if e != nil || len(rows) == 0 {
		return nil, e
	}
	var b TerminalBatch
	if json.Unmarshal([]byte(rows[0][1].s), &b) != nil || !b.valid() || b.key() != rows[0][0].s {
		return nil, errors.New("invalid terminal outbox entry")
	}
	return &b, nil
}

func (d *DB) AckTerminal(b TerminalBatch) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, e := d.query("DELETE FROM kv WHERE k=?", b.key())
	return e
}

// Caller holds d.mu inside the transaction that deletes the session.
func (d *DB) deleteTerminals(id string) error {
	prefix := terminalPrefix + id + "/"
	_, e := d.query("DELETE FROM kv WHERE substr(k,1,?)=?", len(prefix), prefix)
	return e
}

// AppendTerminal atomically records all three frames and a stable receipt.
// A lost acknowledgement can only replay the same bytes. Never re-fan-out a
// previous commit or consume another sequence number on that path.
func (j *EventJournal) AppendTerminal(first uint64, b TerminalBatch) (bool, error) {
	if !b.valid() {
		return false, errors.New("invalid terminal frames")
	}
	thread := "session:" + b.Session
	d := j.db
	d.mu.Lock()
	defer d.mu.Unlock()
	fresh := false
	err := d.tx(func() error {
		rows, e := d.query("SELECT first_seq FROM terminal_receipt WHERE thread=? AND turn_id=?", thread, b.Turn)
		if e != nil {
			return e
		}
		if len(rows) > 0 {
			start, ok := rows[0][0].value.(int64)
			if !ok {
				return errors.New("invalid terminal receipt")
			}
			prior, e := d.query("SELECT wire FROM event_log WHERE thread=? AND seq BETWEEN ? AND ? ORDER BY seq", thread, start, start+2)
			if e != nil {
				return e
			}
			if len(prior) != len(b.Frames) {
				return errors.New("incomplete terminal receipt")
			}
			for i, item := range prior {
				if item[0].s != string(b.Frames[i]) {
					return errors.New("mismatched terminal receipt")
				}
			}
			return nil
		}
		rows, e = d.query("SELECT coalesce(max(seq),?)+1, EXISTS(SELECT 1 FROM event_log WHERE thread=? AND deleted=1) FROM event_log", j.base, thread)
		if e != nil {
			return e
		}
		if first > 9007199254740989 || len(rows) != 1 || rows[0][0].value != int64(first) || rows[0][1].s != "0" {
			return errors.New("terminal cursor mismatch or retired thread")
		}
		ts := float64(time.Now().UnixMilli()) / 1000
		for i, wire := range b.Frames {
			if _, e = d.query("INSERT INTO event_log(seq,thread,deleted,ts,wire) VALUES (?,?,0,?,?)", int64(first)+int64(i), thread, ts, string(wire)); e != nil {
				return e
			}
		}
		_, e = d.query("INSERT INTO terminal_receipt(thread,turn_id,first_seq) VALUES (?,?,?)", thread, b.Turn, int64(first))
		fresh = e == nil
		return e
	})
	return fresh && err == nil, err
}
