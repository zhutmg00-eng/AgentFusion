package persistence

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// EventJournal owns a dedicated SQLite connection, independent of business
// records. A sequence becomes visible to live subscribers only after commit.
type EventJournal struct {
	db   *DB
	base int64
}

func (j *EventJournal) Base() uint64 { return uint64(j.base) }

type JournalEntry struct {
	Seq     uint64
	Thread  string
	Deleted bool
	Wire    json.RawMessage
	TS      float64
}

const eventSchema = `
PRAGMA application_id=1095124273;
PRAGMA user_version=1;
CREATE TABLE event_log(
 seq INTEGER PRIMARY KEY CHECK(seq BETWEEN 1 AND 9007199254740991),
 thread TEXT NOT NULL,
 deleted INTEGER NOT NULL CHECK(deleted IN (0,1)),
 ts REAL NOT NULL,
 wire TEXT
);
CREATE INDEX event_thread ON event_log(thread,seq);
CREATE UNIQUE INDEX event_delete ON event_log(thread) WHERE deleted=1;`

func OpenEventJournal(path string) (*EventJournal, uint64, error) {
	if !filepath.IsAbs(path) {
		return nil, 0, errors.New("absolute event journal path required")
	}
	for _, suffix := range []string{"", "-journal", "-shm", "-wal"} {
		st, err := os.Lstat(path + suffix)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || !st.Mode().IsRegular() {
			return nil, 0, errors.New("invalid event journal file")
		}
	}
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		for _, suffix := range []string{"-journal", "-shm", "-wal"} {
			if _, e := os.Lstat(path + suffix); !errors.Is(e, os.ErrNotExist) {
				return nil, 0, errors.New("orphan event journal recovery file")
			}
		}
		if err = CreateFresh(path, func(db *DB) error { return db.exec(eventSchema) }); err != nil {
			return nil, 0, err
		}
	}
	db, err := OpenExclusive(path)
	if err != nil {
		return nil, 0, err
	}
	ok := false
	defer func() {
		if !ok {
			_ = db.Close()
		}
	}()
	for sql, want := range map[string]string{"PRAGMA application_id": "1095124273", "PRAGMA user_version": "1"} {
		rows, e := db.query(sql)
		if e != nil || len(rows) != 1 || rows[0][0].s != want {
			return nil, 0, errors.New("unrecognized event journal")
		}
	}
	if err = db.exec("PRAGMA secure_delete=ON; PRAGMA synchronous=FULL"); err != nil {
		return nil, 0, err
	}
	if err = db.exec("CREATE TABLE IF NOT EXISTS import_cursor(id INTEGER PRIMARY KEY CHECK(id=1), base INTEGER NOT NULL CHECK(base BETWEEN 0 AND 9007199254740987))"); err != nil {
		return nil, 0, err
	}
	br, err := db.query("SELECT COALESCE((SELECT base FROM import_cursor WHERE id=1),0)")
	if err != nil || len(br) != 1 {
		return nil, 0, errors.New("invalid journal baseline")
	}
	base, valid := br[0][0].value.(int64)
	if !valid || base < 0 || base > 9007199254740987 {
		return nil, 0, errors.New("invalid journal baseline")
	}
	rows, err := db.query("SELECT count(*),coalesce(max(seq),?),coalesce(min(seq),?+1) FROM event_log", base, base)
	if err != nil || len(rows) != 1 || rows[0][1].value != rows[0][0].value.(int64)+base || rows[0][2].value != base+1 {
		return nil, 0, errors.New("invalid event journal cursor")
	}
	if err = db.exec("CREATE TABLE IF NOT EXISTS terminal_receipt(thread TEXT NOT NULL, turn_id TEXT NOT NULL, first_seq INTEGER NOT NULL, PRIMARY KEY(thread,turn_id))"); err != nil {
		return nil, 0, err
	}
	seq := rows[0][1].value.(int64)
	if err = db.ensureApprovalIndex(); err != nil {
		return nil, 0, err
	}
	ok = true
	return &EventJournal{db, base}, uint64(seq), nil
}

func (j *EventJournal) Close() error { return j.db.Close() }

// SessionThreads returns all represented sessions, including those outside
// the bounded SSE replay window. A delete event is a permanent tombstone.
func (j *EventJournal) SessionThreads() (map[string]bool, error) {
	j.db.mu.Lock()
	defer j.db.mu.Unlock()
	rows, e := j.db.query("SELECT thread,max(deleted) FROM event_log WHERE thread LIKE 'session:%' GROUP BY thread ORDER BY thread")
	if e != nil {
		return nil, e
	}
	out := make(map[string]bool, len(rows))
	for _, row := range rows {
		out[row[0].s] = row[1].s == "1"
	}
	return out, nil
}

func validEventWire(raw string) bool {
	return len(raw) < 1<<20 && strings.HasPrefix(raw, "{") && !strings.ContainsAny(raw, "\r\n") && json.Valid([]byte(raw))
}

func (j *EventJournal) Append(entry JournalEntry) error {
	if entry.Seq == 0 || entry.Seq > 9007199254740991 || strings.ContainsRune(entry.Thread, 0) || !validEventWire(string(entry.Wire)) {
		return errors.New("invalid journal entry")
	}
	j.db.mu.Lock()
	defer j.db.mu.Unlock()
	return j.db.tx(func() error {
		rows, e := j.db.query("SELECT coalesce(max(seq),?)+1, EXISTS(SELECT 1 FROM event_log WHERE thread=? AND deleted=1) FROM event_log", j.base, entry.Thread)
		if e != nil {
			return e
		}
		if len(rows) != 1 || rows[0][0].value != int64(entry.Seq) || rows[0][1].s != "0" {
			return errors.New("event cursor mismatch or retired thread")
		}
		if entry.Deleted {
			if _, e = j.db.query("DELETE FROM terminal_receipt WHERE thread=?", entry.Thread); e != nil {
				return e
			}
			if _, e = j.db.query("UPDATE event_log SET wire=NULL WHERE thread=?", entry.Thread); e != nil {
				return e
			}
		}
		_, e = j.db.query("INSERT INTO event_log(seq,thread,deleted,ts,wire) VALUES (?,?,?,?,?)", int64(entry.Seq), entry.Thread, entry.Deleted, float64(time.Now().UnixMilli())/1000, string(entry.Wire))
		if e == nil {
			e = j.db.trackApprovalEvent(entry)
		}
		return e
	})
}

// ReadPage uses a fixed high-water mark. An empty thread includes all rows,
// with redacted events represented by null cursor placeholders.
func (j *EventJournal) ReadPage(ctx context.Context, thread string, after, through uint64, limit int) ([]JournalEntry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if limit < 1 || limit > 32 || through > 9007199254740991 || after > 9007199254740991 {
		return nil, errors.New("invalid event page bounds")
	}
	sql := "SELECT seq,thread,deleted,ts,wire FROM event_log WHERE seq>? AND seq<=?"
	args := []any{int64(after), int64(through)}
	if thread != "" {
		sql += " AND thread=? AND wire IS NOT NULL"
		args = append(args, thread)
	}
	j.db.mu.Lock()
	rows, e := j.db.query(sql+" ORDER BY seq LIMIT ?", append(args, limit)...)
	j.db.mu.Unlock()
	if e != nil {
		return nil, e
	}
	out := make([]JournalEntry, 0, len(rows))
	for _, r := range rows {
		seq, ok := r[0].value.(int64)
		ts, good := r[3].value.(float64)
		if !ok || !good || seq <= int64(after) || seq > int64(through) || (!r[4].null && !validEventWire(r[4].s)) {
			return nil, errors.New("corrupt event journal entry")
		}
		wire := json.RawMessage(r[4].s)
		if r[4].null {
			wire = json.RawMessage("null")
		}
		out = append(out, JournalEntry{Seq: uint64(seq), Thread: r[1].s, Deleted: r[2].s == "1", TS: ts, Wire: wire})
	}
	return out, nil
}
