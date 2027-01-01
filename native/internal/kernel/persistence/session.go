package persistence

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
)

// IDs and timestamps are supplied by the caller so replay never creates a
// second identity accidentally. Omitted parent chains to the current leaf;
// Root explicitly forks a new root, and ParentID forks an existing entry.
type EntryInput struct {
	ID, Kind, CreatedAt string
	ParentID            *string
	Root                bool
	Payload             json.RawMessage
}
type Entry struct {
	Seq                            int64
	ID, SessionID, Kind, CreatedAt string
	ParentID                       *string
	Payload                        json.RawMessage
}

func (db *DB) CreateSession(id, cwd, model string, metadata json.RawMessage, at string) error {
	if id == "" || at == "" {
		return errors.New("session id and timestamp required")
	}
	var m map[string]json.RawMessage
	if len(metadata) == 0 {
		metadata = json.RawMessage("{}")
	}
	if e := json.Unmarshal(metadata, &m); e != nil || m == nil {
		return errors.New("metadata must be an object")
	}
	db.mu.Lock()
	defer db.mu.Unlock()
	return db.tx(func() error {
		_, e := db.query("INSERT INTO kernel_sessions(session_id,cwd,model_id,metadata_json,created_at,updated_at) VALUES(?,?,?,?,?,?)", id, cwd, model, string(metadata), at, at)
		return e
	})
}
func (db *DB) AppendEntries(session string, items []EntryInput, updatedAt string) error {
	if session == "" || updatedAt == "" {
		return errors.New("session and timestamp required")
	}
	if len(items) == 0 {
		return nil
	}
	for _, m := range items {
		if m.ID == "" || strings.TrimSpace(m.Kind) == "" || m.CreatedAt == "" || !json.Valid(m.Payload) || m.Root && m.ParentID != nil {
			return errors.New("invalid session entry")
		}
	}
	db.mu.Lock()
	defer db.mu.Unlock()
	return db.tx(func() error {
		rows, e := db.query("SELECT leaf_entry_id FROM kernel_sessions WHERE session_id=?", session)
		if e != nil {
			return e
		}
		if len(rows) != 1 {
			return errors.New("unknown session")
		}
		var parent any
		if !rows[0][0].null {
			parent = rows[0][0].s
		}
		for _, m := range items {
			if m.Root {
				parent = nil
			}
			if m.ParentID != nil {
				r, e := db.query("SELECT 1 FROM kernel_entries WHERE session_id=? AND entry_id=?", session, *m.ParentID)
				if e != nil {
					return e
				}
				if len(r) != 1 {
					return errors.New("unknown or foreign parent")
				}
				parent = *m.ParentID
			}
			if _, e = db.query("INSERT INTO kernel_entries(session_id,entry_id,parent_id,kind,payload_json,created_at) VALUES(?,?,?,?,?,?)", session, m.ID, parent, m.Kind, string(m.Payload), m.CreatedAt); e != nil {
				return e
			}
			parent = m.ID
		}
		_, e = db.query("UPDATE kernel_sessions SET leaf_entry_id=?,updated_at=? WHERE session_id=?", parent, updatedAt, session)
		return e
	})
}
func (db *DB) SetLeaf(session, id, at string) error {
	db.mu.Lock()
	defer db.mu.Unlock()
	return db.tx(func() error {
		r, e := db.query("SELECT 1 FROM kernel_entries WHERE session_id=? AND entry_id=?", session, id)
		if e != nil {
			return e
		}
		if len(r) != 1 {
			return errors.New("unknown or foreign leaf")
		}
		_, e = db.query("UPDATE kernel_sessions SET leaf_entry_id=?,updated_at=? WHERE session_id=?", id, at, session)
		return e
	})
}

// Branch returns root-to-leaf rows, stopping at the latest compaction's
// keepFromEntryId when contextOnly. Missing/cyclic/foreign chains fail closed.
func (db *DB) Branch(session string, leaf *string, contextOnly bool) ([]Entry, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	if e := db.exec("BEGIN"); e != nil {
		return nil, e
	}
	defer db.exec("ROLLBACK")
	r, e := db.query("SELECT leaf_entry_id FROM kernel_sessions WHERE session_id=?", session)
	if e != nil {
		return nil, e
	}
	if len(r) != 1 {
		return nil, errors.New("unknown session")
	}
	id := r[0][0].s
	if leaf != nil {
		id = *leaf
	}
	if id == "" {
		return []Entry{}, nil
	}
	// The recursive CTE carries only links, kinds and the effective stop anchor;
	// it does not materialize payloads for forks or old compacted history. UNION
	// bounds cycles even in corrupt databases. A compacted branch that names a
	// missing/non-ancestor keep point walks to the root, as the Node reference does.
	anchor := "NULL"
	if contextOnly {
		anchor = "CASE WHEN e.kind<>'compaction' THEN NULL WHEN NOT json_valid(e.payload_json) THEN e.entry_id WHEN json_type(e.payload_json,'$.keepFromEntryId')='text' THEN COALESCE(NULLIF(json_extract(e.payload_json,'$.keepFromEntryId'),''),e.entry_id) WHEN json_type(e.payload_json,'$.keepFromEntryId') IN ('array','object','true') OR (json_type(e.payload_json,'$.keepFromEntryId') IN ('integer','real') AND json_extract(e.payload_json,'$.keepFromEntryId')!=0) THEN X'01' ELSE e.entry_id END"
	}
	sql := "WITH RECURSIVE chain(seq,id,parent,kind,ts,stop) AS (SELECT e.seq,e.entry_id,e.parent_id,e.kind,e.created_at," + anchor + " FROM kernel_entries e WHERE e.session_id=? AND e.entry_id=? UNION SELECT e.seq,e.entry_id,e.parent_id,e.kind,e.created_at,COALESCE(c.stop," + anchor + ") FROM chain c JOIN kernel_entries e ON e.session_id=? AND e.entry_id=c.parent WHERE c.stop IS NULL OR c.stop!=c.id) SELECT * FROM chain"
	rr, e := db.query(sql, session, id, session)
	if e != nil {
		return nil, e
	}
	links := make(map[string][]cell, len(rr))
	for _, row := range rr {
		links[row[1].s] = row
	}
	out := make([]Entry, 0, len(rr))
	seen := map[string]bool{}
	for {
		if seen[id] {
			return nil, errors.New("cyclic entry chain")
		}
		seen[id] = true
		x, ok := links[id]
		if !ok {
			return nil, errors.New("dangling or foreign entry")
		}
		seq, e := strconv.ParseInt(x[0].s, 10, 64)
		if e != nil {
			return nil, e
		}
		m := Entry{Seq: seq, SessionID: session, ID: id, Kind: x[3].s, CreatedAt: x[4].s}
		if !x[2].null {
			p := x[2].s
			m.ParentID = &p
		}
		out = append(out, m)
		if m.ParentID == nil || (x[5].value == id) {
			break
		}
		id = *m.ParentID
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	const chunk = 250
	for start := 0; start < len(out); start += chunk {
		end := min(start+chunk, len(out))
		args := make([]any, 1, end-start+1)
		args[0] = session
		for i := start; i < end; i++ {
			args = append(args, out[i].ID)
		}
		res, e := db.query("SELECT entry_id,payload_json FROM kernel_entries WHERE session_id=? AND entry_id IN ("+strings.TrimSuffix(strings.Repeat("?,", end-start), ",")+")", args...)
		if e != nil {
			return nil, e
		}
		payloads := map[string]json.RawMessage{}
		for _, row := range res {
			p := json.RawMessage(row[1].s)
			if !json.Valid(p) {
				p = json.RawMessage("null")
			}
			payloads[row[0].s] = p
		}
		for i := start; i < end; i++ {
			p, ok := payloads[out[i].ID]
			if !ok {
				return nil, errors.New("missing branch payload")
			}
			out[i].Payload = p
		}
	}
	return out, nil
}
