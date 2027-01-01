package persistence

import (
	"os"
	"path/filepath"
	"testing"
)

func TestScopedReadOnlyMemory(t *testing.T) {
	f := filepath.Join(t.TempDir(), "mem.db")
	require(t, os.WriteFile(f, nil, 0600))
	d, e := OpenExclusive(f)
	require(t, e)
	require(t, d.exec("CREATE TABLE mem_entries(seq INTEGER PRIMARY KEY,scope TEXT,room_id TEXT,bot_id TEXT,pinned INTEGER,updated_at TEXT); INSERT INTO mem_entries VALUES(1,'global',NULL,NULL,0,'t'),(2,'room','one',NULL,0,'b'),(3,'room','one',NULL,1,'a'),(4,'room','two',NULL,0,'t'),(5,'bot',NULL,'a',0,'t')"))
	require(t, d.Close())
	d, e = OpenReadOnly(f)
	require(t, e)
	defer d.Close()
	r, e := d.MemoryRows("room", "one", "")
	require(t, e)
	if len(r) != 2 || r[0]["seq"] != int64(3) || r[1]["seq"] != int64(2) {
		t.Fatal("scope or ordering mismatch")
	}
	if _, e = d.MemoryRows("bot", "", ""); e == nil {
		t.Fatal("missing owner widened scope")
	}
	if _, e = d.MemoryRows("other", "", ""); e == nil {
		t.Fatal("unknown scope accepted")
	}
}
