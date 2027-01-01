package sessionflow

import (
	"encoding/json"
	"errors"
	"sync"
)

// Per-session write ordering.
//
// A session record is still persisted as one JSON document, but the expensive
// part of a journal write (clone, JSON encoding and the SQLite write) no
// longer runs under the server-wide v.mu. While a session has a write in
// flight, every other mutator of that session waits in quiesce (the wait
// releases v.mu), so per-session order is preserved and no update is lost,
// while other sessions and read-only requests proceed. The in-memory record
// is replaced only after the write succeeded, as before.

var errConcurrentWrite = errors.New("session write already in flight")

const maxSessionBytes = 24 * 1024 * 1024

// beforeSessionWrite is a test hook run outside v.mu just before the disk write.
var beforeSessionWrite func(sid string)

type sessionWrites struct {
	once     sync.Once
	cond     *sync.Cond
	inflight map[string]bool
}

func (v *Server) writes() *sessionWrites {
	v.sw.once.Do(func() {
		v.sw.cond = sync.NewCond(&v.mu)
		v.sw.inflight = map[string]bool{}
	})
	return &v.sw
}

// quiesce waits, with v.mu held on entry and on return, until sid has no write
// in flight. Any state read before the call must be re-read after it.
func (v *Server) quiesce(sid string) {
	w := v.writes()
	for w.inflight[sid] {
		w.cond.Wait()
	}
}

// writeOutside persists a record derived from the current one without holding
// v.mu during the clone, the mutation, encoding and the disk write. Called
// with v.mu held after quiesce and the caller's checks; returns with v.mu held.
// mutate runs on a private deep copy and must not touch shared server state.
func (v *Server) writeOutside(sid string, mutate func(*record) error) error {
	w := v.writes()
	if w.inflight[sid] {
		return errConcurrentWrite
	}
	base, ok := v.records[sid]
	if !ok {
		return errors.New("session not found")
	}
	w.inflight[sid] = true
	v.mu.Unlock()
	r := clone(base)
	e := mutate(&r)
	var raw []byte
	if e == nil {
		raw, e = json.Marshal(r)
	}
	if e == nil && len(raw) > maxSessionBytes {
		e = errors.New("pilot session size limit")
	}
	if e == nil {
		if beforeSessionWrite != nil {
			beforeSessionWrite(sid)
		}
		e = v.db.SavePilotSession(sid, raw)
	}
	v.mu.Lock()
	delete(w.inflight, sid)
	w.cond.Broadcast()
	if e == nil {
		v.records[sid] = r
	}
	return e
}
