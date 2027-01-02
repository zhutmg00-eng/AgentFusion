package persistence

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

const pilotTag = "agentfusion/go-pilot-format"
const pilotPrefix = "agentfusion/go-pilot-session/"

// OpenPilotBusiness opens only the explicitly named, isolated Go pilot DB.
// A foreign or unmarked existing database is rejected before any migrations.
// Keep the actual data-root lock around the service lifetime as well.
func OpenPilotBusiness(path string) (*DB, error) {
	if !filepath.IsAbs(path) || filepath.Base(path) != "go-pilot.db" {
		return nil, errors.New("dedicated go-pilot.db required")
	}
	// A leftover from the former non-atomic creation (empty file or schema-less
	// database) holds no data: replace it instead of refusing every later start.
	if _, e := os.Lstat(path); e == nil {
		if _, e = ReplaceBlank(path); e != nil {
			return nil, e
		}
	} else if !errors.Is(e, os.ErrNotExist) {
		return nil, e
	}
	if _, e := os.Lstat(path); errors.Is(e, os.ErrNotExist) {
		e = CreateFresh(path, func(d *DB) error {
			if e := d.MigrateBusiness(); e != nil {
				return e
			}
			return d.tx(func() error { _, e := d.query("INSERT INTO kv(k,v) VALUES(?,?)", pilotTag, "1"); return e })
		})
		if e != nil {
			return nil, e
		}
	}
	d, e := OpenExclusive(path)
	if e != nil {
		return nil, e
	}
	ok := false
	defer func() {
		if !ok {
			d.Close()
		}
	}()
	if e = d.checkPilot(); e != nil {
		return nil, e
	}
	if e = d.MigrateBusiness(); e != nil {
		return nil, e
	}
	ok = true
	return d, nil
}
func (d *DB) checkPilot() error {
	r, e := d.query("SELECT v FROM kv WHERE k=?", pilotTag)
	if e != nil || len(r) != 1 || r[0][0].s != "1" {
		return errors.New("unrecognized database: pilot writer disabled")
	}
	return nil
}
func validPilotID(id string) bool { return id != "" && len(id) <= 512 && !strings.ContainsRune(id, 0) }
func (d *DB) SavePilotSession(id string, state json.RawMessage) error {
	return d.SavePilotTerminal(id, state, nil)
}
func (d *DB) SavePilotTerminal(id string, state json.RawMessage, batch *TerminalBatch) error {
	if !validPilotID(id) || len(state) == 0 || !json.Valid(state) {
		return errors.New("invalid pilot state")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.tx(func() error {
		if e := d.checkPilot(); e != nil {
			return e
		}
		dead, e := d.query("SELECT 1 FROM kv WHERE k=?", "agentfusion/go-pilot-tombstone/"+id)
		if e != nil {
			return e
		}
		if len(dead) > 0 {
			return ErrScope
		}
		_, e = d.query("INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v", pilotPrefix+id, string(state))
		if e != nil || batch == nil {
			return e
		}
		if batch.Session != id || !batch.valid() {
			return errors.New("invalid turn completion")
		}
		raw, err := json.Marshal(batch)
		if err != nil {
			return err
		}
		_, err = d.query("INSERT INTO kv(k,v) VALUES(?,?)", batch.key(), string(raw))
		return err
	})
}
func (d *DB) LoadPilotSessions() (map[string]json.RawMessage, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if e := d.checkPilot(); e != nil {
		return nil, e
	}
	r, e := d.query("SELECT k,v FROM kv WHERE substr(k,1,?)=? ORDER BY k", len(pilotPrefix), pilotPrefix)
	if e != nil {
		return nil, e
	}
	out := map[string]json.RawMessage{}
	for _, v := range r {
		id, ok := strings.CutPrefix(v[0].s, pilotPrefix)
		data := json.RawMessage(v[1].s)
		if !ok || !validPilotID(id) || !json.Valid(data) {
			return nil, errors.New("corrupt pilot state")
		}
		out[id] = data
	}
	return out, nil
}
func (d *DB) DeletePilotSession(id string) error {
	if !validPilotID(id) {
		return errors.New("invalid pilot id")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.tx(func() error {
		if e := d.checkPilot(); e != nil {
			return e
		}
		if e := d.deleteTerminals(id); e != nil {
			return e
		}
		_, e := d.query("DELETE FROM kv WHERE k=?", pilotPrefix+id)
		return e
	})
}
