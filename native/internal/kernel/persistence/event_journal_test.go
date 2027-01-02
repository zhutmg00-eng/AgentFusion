package persistence

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestEventJournalRollbackAndDelete(t *testing.T) {
	path := filepath.Join(t.TempDir(), "event.db")
	j, seq, e := OpenEventJournal(path)
	if e != nil || seq != 0 {
		t.Fatal(e, seq)
	}
	defer j.Close()
	entry := JournalEntry{Thread: "session:test", Seq: 1, Wire: json.RawMessage(`{"topic":"x","payload":{},"sender":"server"}`)}
	if e = j.Append(entry); e != nil {
		t.Fatal(e)
	}
	if e = j.Append(entry); e == nil {
		t.Fatal("duplicate sequence")
	}
	entry.Seq = 3
	if e = j.Append(entry); e == nil {
		t.Fatal("sequence gap")
	}
	entry.Seq = 2
	entry.Deleted = true
	entry.Wire = json.RawMessage(`{"topic":"session.test.deleted","payload":{"session_id":"test"},"sender":"server"}`)
	if e = j.db.exec("CREATE TEMP TRIGGER fail_delete BEFORE INSERT ON event_log WHEN NEW.deleted=1 BEGIN SELECT RAISE(ABORT, 'fixture'); END"); e != nil {
		t.Fatal(e)
	}
	if e = j.Append(entry); e == nil {
		t.Fatal("fault did not interrupt transaction")
	}
	rows, e := j.ReadPage(t.Context(), entry.Thread, 0, 2, 2)
	if e != nil || len(rows) != 1 || rows[0].Seq != 1 {
		t.Fatal("failed transaction altered history", e)
	}
	if e = j.db.exec("DROP TRIGGER fail_delete"); e != nil {
		t.Fatal(e)
	}
	if e = j.Append(entry); e != nil {
		t.Fatal(e)
	}
	entry.Seq++
	entry.Deleted = false
	if e = j.Append(entry); e == nil {
		t.Fatal("resurrected deleted thread")
	}
	if e = j.Close(); e != nil {
		t.Fatal(e)
	}
	j, seq, e = OpenEventJournal(path)
	if e != nil || seq != 2 {
		t.Fatal("restart", e, seq)
	}
	defer j.Close()
	rows, e = j.ReadPage(t.Context(), entry.Thread, 0, 2, 2)
	if e != nil || len(rows) != 1 || !rows[0].Deleted || rows[0].Seq != 2 {
		t.Fatal("deletion after restart", e)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, e = j.ReadPage(ctx, "", 0, 2, 2); !errors.Is(e, context.Canceled) {
		t.Fatal("cancellation", e)
	}
	if e = j.db.exec("DELETE FROM event_log WHERE seq=1"); e != nil {
		t.Fatal(e)
	}
	if e = j.Close(); e != nil {
		t.Fatal(e)
	}
	if broken, _, e := OpenEventJournal(path); e == nil {
		broken.Close()
		t.Fatal("accepted incomplete journal")
	}
}

func TestEventJournalRejectsForeignDatabaseAndOrphanSidecar(t *testing.T) {
	path := filepath.Join(t.TempDir(), "event.db")
	if e := CreateFresh(path, func(db *DB) error { return db.exec("CREATE TABLE unrelated(id INTEGER)") }); e != nil {
		t.Fatal(e)
	}
	if j, _, e := OpenEventJournal(path); e == nil {
		j.Close()
		t.Fatal("adopted unrelated database")
	}
	path = filepath.Join(t.TempDir(), "event.db")
	if e := os.WriteFile(path+"-journal", []byte("fixture"), 0600); e != nil {
		t.Fatal(e)
	}
	if j, _, e := OpenEventJournal(path); e == nil {
		j.Close()
		t.Fatal("ignored recovery file")
	}
	if _, e := os.Stat(path); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("unexpected database creation")
	}
}
