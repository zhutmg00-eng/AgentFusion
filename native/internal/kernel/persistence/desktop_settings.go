package persistence

import "errors"

// The desktop seals the entire profile, including the model destinations,
// before handing it to the sole owner of the business database.
const desktopProfileKey = "agentfusion/go-desktop/profile-v1"

func (d *DB) DesktopProfile() (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if e := d.checkPilot(); e != nil {
		return "", e
	}
	rows, e := d.query("SELECT v FROM kv WHERE k=?", desktopProfileKey)
	if e != nil || len(rows) == 0 {
		return "", e
	}
	if rows[0][0].s == "" {
		return "", errors.New("empty desktop profile")
	}
	return rows[0][0].s, nil
}

func (d *DB) SaveDesktopProfile(sealed string) error {
	if sealed == "" || len(sealed) > 16<<20 {
		return errors.New("invalid desktop profile")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.tx(func() error {
		if e := d.checkPilot(); e != nil {
			return e
		}
		_, e := d.query("INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v", desktopProfileKey, sealed)
		return e
	})
}
