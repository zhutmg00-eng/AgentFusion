package persistence

import "errors"

// seedImportBase is used only on the private, unpublished journal of a new import.
func (j *EventJournal) seedImportBase(n int64) error {
	if n < 0 || n > 9007199254740987 {
		return errors.New("invalid imported event frontier")
	}
	d := j.db
	d.mu.Lock()
	defer d.mu.Unlock()
	e := d.tx(func() error {
		rows, e := d.query("SELECT (SELECT count(*) FROM event_log)+(SELECT count(*) FROM terminal_receipt)+(SELECT count(*) FROM import_cursor)")
		if e != nil || len(rows) != 1 || rows[0][0].value != int64(0) {
			return errors.New("import requires unused event journal")
		}
		_, e = d.query("INSERT INTO import_cursor(id,base) VALUES(1,?)", n)
		return e
	})
	if e == nil {
		j.base = n
	}
	return e
}
