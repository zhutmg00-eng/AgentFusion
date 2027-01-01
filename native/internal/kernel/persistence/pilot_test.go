package persistence

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestPilotWriterAndReopen(t *testing.T) {
	base := t.TempDir()
	f := filepath.Join(base, "go-pilot.db")
	d, e := OpenPilotBusiness(f)
	require(t, e)
	original := json.RawMessage(`{"session":"one","version":1,"state":"waiting","messages":[{"text":"draft"}]}`)
	require(t, d.SavePilotSession("one", original))
	require(t, d.SavePilotSession("two", json.RawMessage(`{"state":"idle"}`)))
	if e := d.SavePilotSession("one", json.RawMessage("{")); e == nil {
		t.Fatal("invalid patch")
	}
	if duplicate, e := OpenPilotBusiness(f); e == nil {
		duplicate.Close()
		t.Fatal("simultaneous writer")
	}
	require(t, d.Close())
	d, e = OpenPilotBusiness(f)
	require(t, e)
	defer d.Close()
	m, e := d.LoadPilotSessions()
	require(t, e)
	if len(m) != 2 || string(m["one"]) != string(original) {
		t.Fatal("lost state")
	}
	require(t, d.DeletePilotSession("one"))
	m, e = d.LoadPilotSessions()
	require(t, e)
	if len(m) != 1 || m["two"] == nil {
		t.Fatal("wrong delete")
	}
	// Behaviour change (P1-3): a zero-byte file is what the former non-atomic
	// creation left after a crash; it holds no data and is now treated as new.
	// A non-empty foreign file is still refused and left untouched.
	f2 := filepath.Join(t.TempDir(), "go-pilot.db")
	require(t, os.WriteFile(f2, []byte("foreign bytes"), 0600))
	if unknown, e := OpenPilotBusiness(f2); e == nil {
		unknown.Close()
		t.Fatal("foreign db taken over")
	}
	if b, _ := os.ReadFile(f2); string(b) != "foreign bytes" {
		t.Fatal("foreign db modified")
	}
	if other, e := OpenPilotBusiness(filepath.Join(base, "fusion.db")); e == nil {
		other.Close()
		t.Fatal("production name accepted")
	}
}
