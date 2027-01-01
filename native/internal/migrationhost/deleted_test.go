package migrationhost

import (
	"bytes"
	"context"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestDeletionReconciliationFailClosed(t *testing.T) {
	dir := t.TempDir()
	b, e := newBus(dir)
	if e != nil {
		t.Fatal(e)
	}
	if e = b.publish("session:a", "session.a.message", "s", map[string]any{"text": "PRIVATE-SYNTHETIC"}, true); e != nil {
		t.Fatal(e)
	}
	if e = b.reconcile(t.Context(), func(context.Context, string) (bool, error) { return false, errors.New("fixture read error") }); e == nil {
		t.Fatal("unverified deletion state accepted")
	}
	old := b.file
	b.file = dir // replacing a non-empty directory as a file must fail
	if e = b.publish("session:a", "session.a.deleted", "s", map[string]any{"unexpected": "PRIVATE-SYNTHETIC"}, true); e == nil {
		t.Fatal("checkpoint failure not reported")
	}
	w := httptest.NewRecorder()
	b.serveEvents(w, httptest.NewRequest("GET", "http://127.0.0.1/api/events", nil))
	if w.Code != 503 {
		t.Fatal("stream did not fail closed", w.Code)
	}
	if e = b.publish("session:a", "session.a.late", "s", "leak", false); e == nil {
		t.Fatal("late event accepted")
	}
	raw, e := os.ReadFile(old)
	if e != nil || !bytes.Contains(raw, []byte("PRIVATE-SYNTHETIC")) {
		t.Fatal("test did not reproduce interrupted cleanup")
	}
	restored, e := newBus(filepath.Dir(old))
	if e != nil {
		t.Fatal(e)
	}
	if e = restored.reconcile(t.Context(), func(context.Context, string) (bool, error) { return true, nil }); e != nil {
		t.Fatal(e)
	}
	raw, e = os.ReadFile(old)
	if e != nil || bytes.Contains(raw, []byte("PRIVATE-SYNTHETIC")) {
		t.Fatal("recovery did not scrub history")
	}
}
