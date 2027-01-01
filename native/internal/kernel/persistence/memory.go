package persistence

import "errors"

// MemoryRows mirrors memory.contextRows; it is a scoped projection, never
// an unfiltered SELECT exposed to a model. Read-only handles can use it.
func (d *DB) MemoryRows(scope, roomID, botID string) ([]map[string]any, error) {
	const order = " ORDER BY pinned DESC, updated_at DESC, seq DESC"
	q := "SELECT * FROM mem_entries WHERE "
	var args []any
	switch scope {
	case "", "room":
		if roomID == "" {
			return nil, errors.New("room scope requires roomId")
		}
		q += "scope='room' AND room_id=?"
		args = []any{roomID}
	case "bot":
		if botID == "" {
			return nil, errors.New("bot scope requires botId")
		}
		q += "scope='bot' AND bot_id=?"
		args = []any{botID}
	case "global":
		q += "scope='global'"
	default:
		return nil, errors.New("unsupported memory scope")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	r, e := d.query(q+order, args...)
	if e != nil {
		return nil, e
	}
	out := make([]map[string]any, len(r))
	for i, x := range r {
		m := map[string]any{}
		for _, v := range x {
			m[v.name] = v.value
		}
		out[i] = m
	}
	return out, nil
}
