package migrationhost

import (
	"agentfusion/native/internal/kernel/persistence"

	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	maxKeep    = 2000
	maxHistory = 8 << 20
	maxEvent   = 64 << 10
)

type envelope struct {
	Deleted bool            `json:"deleted,omitempty"`
	Thread  string          `json:"thread,omitempty"`
	Seq     uint64          `json:"seq,omitempty"`
	Wire    json.RawMessage `json:"wire"`
}
type subscriber struct {
	thread string
	ch     chan envelope
}
type bus struct {
	journal *persistence.EventJournal
	privacy sync.RWMutex
	retired map[string]bool
	mu      sync.Mutex
	file    string
	seq     uint64
	history []envelope
	size    int
	subs    map[*subscriber]bool
	closed  bool
}

func newBus(dir string) (*bus, error) {
	b := &bus{retired: map[string]bool{}, file: filepath.Join(dir, "pilot-events.json"), subs: map[*subscriber]bool{}}
	f, e := os.Open(b.file)
	if os.IsNotExist(e) {
		return b, nil
	}
	if e != nil {
		return nil, e
	}
	defer f.Close()
	raw, e := io.ReadAll(io.LimitReader(f, maxHistory*3+1))
	if e != nil || len(raw) > maxHistory*3 || json.Unmarshal(raw, &b.history) != nil || len(b.history) > maxKeep {
		return nil, errors.New("试用事件存储不完整；拒绝覆盖")
	}
	for _, v := range b.history {
		if (b.seq > 0 && v.Seq != b.seq+1) || v.Seq == 0 || v.Seq > 9007199254740991 || !json.Valid(v.Wire) || len(v.Wire) > maxEvent {
			return nil, errors.New("试用事件游标无效")
		}
		b.seq = v.Seq
		b.size += len(v.Wire) + len(v.Thread) + 32
	}
	if b.size > maxHistory {
		return nil, errors.New("试用事件快照超限")
	}
	return b, nil
}
func (b *bus) checkpoint(rows []envelope) error {
	temp, e := os.CreateTemp(filepath.Dir(b.file), ".pending-events-*")
	if e != nil {
		return e
	}
	path := temp.Name()
	defer os.Remove(path)
	enc := json.NewEncoder(temp)
	enc.SetEscapeHTML(false)
	if e = enc.Encode(rows); e == nil {
		e = temp.Sync()
	}
	ce := temp.Close()
	if e != nil {
		return e
	}
	if ce != nil {
		return ce
	}
	for attempt := 0; ; attempt++ {
		e := os.Rename(path, b.file)
		if e == nil {
			return nil
		}
		var errno syscall.Errno
		if runtime.GOOS != "windows" || attempt >= 4 || !errors.As(e, &errno) || (errno != 5 && errno != 32 && errno != 33) {
			return e
		}
		time.Sleep((1 << attempt) * 5 * time.Millisecond)
	}
}
func sessionThread(thread string) (string, bool) {
	id, ok := strings.CutPrefix(thread, "session:")
	return id, ok && id != ""
}
func cleanDelete(sid string) json.RawMessage {
	w, _ := json.Marshal(map[string]any{"topic": "session." + sid + ".deleted", "sender": "server", "payload": map[string]string{"session_id": sid}})
	return w
}
func (b *bus) masked(row envelope) envelope {
	if !b.retired[row.Thread] {
		return row
	}
	if row.Deleted {
		sid, _ := sessionThread(row.Thread)
		row.Wire = cleanDelete(sid)
	} else {
		row.Wire = json.RawMessage("null")
	}
	return row
}

// Caller holds mu. An old frame keeps its sequence/thread but not its payload.
func (b *bus) maskHistory() bool {
	changed := false
	b.size = 0
	rows := make([]envelope, len(b.history))
	for i, row := range b.history {
		m := b.masked(row)
		if !bytes.Equal(row.Wire, m.Wire) {
			changed = true
		}
		rows[i] = m
		b.size += len(m.Wire) + len(m.Thread) + 32
	}
	if changed {
		b.history = rows
	}
	return changed
}

// Reconcile an interrupted delete (DB commit survived, event snapshot did not)
// before starting any endpoint. Errors are fatal, not a reason to expose history.
func (b *bus) reconcile(ctx context.Context, check func(context.Context, string) (bool, error)) error {
	b.privacy.Lock()
	defer b.privacy.Unlock()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.journal != nil {
		threads, e := b.journal.SessionThreads()
		if e != nil {
			return e
		}
		for thread, deleted := range threads {
			sid, ok := sessionThread(thread)
			if !ok {
				return errors.New("invalid session thread")
			}
			del, e := check(ctx, sid)
			if e != nil {
				return e
			}
			if deleted && !del {
				return errors.New("event tombstone disagrees with session store")
			}
			if !del {
				continue
			}
			b.retired[thread] = true
			if !deleted {
				// A crash may have interrupted deletion after the business commit.
				if e = b.journal.Append(persistence.JournalEntry{Thread: thread, Seq: b.seq + 1, Deleted: true, Wire: cleanDelete(sid)}); e != nil {
					return e
				}
				b.seq++
			}
		}
		return b.retireApprovalPrompts(ctx)
	}
	seen := map[string]bool{}
	for _, r := range b.history {
		sid, ok := sessionThread(r.Thread)
		if !ok || seen[r.Thread] {
			continue
		}
		seen[r.Thread] = true
		del, e := check(ctx, sid)
		if e != nil {
			return e
		}
		if del {
			b.retired[r.Thread] = true
		}
	}
	if b.maskHistory() {
		return b.checkpoint(b.history)
	}
	return nil
}
func (b *bus) publish(thread, topic, sender string, payload any, persistent bool) error {
	if topic == "" || len(topic) > 512 || len(thread) > 512 || len(sender) > 256 {
		return errors.New("invalid pilot event envelope")
	}
	sid, isSession := sessionThread(thread)
	isDelete := isSession && topic == "session."+sid+".deleted" && persistent
	if isDelete {
		b.privacy.Lock()
		defer b.privacy.Unlock()
		payload = map[string]string{"session_id": sid}
		sender = "server"
	}
	if payload == nil {
		payload = map[string]any{}
	}
	w, e := json.Marshal(map[string]any{"topic": topic, "sender": sender, "payload": payload})
	if e != nil {
		return e
	}
	if (b.journal == nil && len(w) > maxEvent) || len(w) > (1<<20)-256 {
		return errors.New("pilot event over size limit")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return errors.New("pilot event bus closed")
	}
	if b.retired[thread] && isDelete {
		return nil
	}
	if b.retired[thread] && !isDelete {
		return errors.New("deleted session no longer accepts events")
	}
	if isDelete {
		b.retired[thread] = true
		b.maskHistory()
	}
	row := envelope{Thread: thread, Wire: w, Deleted: isDelete}
	if persistent {
		if b.seq >= 9007199254740991 {
			b.closeLocked()
			return errors.New("pilot sequence exhausted")
		}
		row.Seq = b.seq + 1
		if b.journal != nil {
			if e = b.journal.Append(persistence.JournalEntry{Seq: row.Seq, Deleted: isDelete, Wire: row.Wire, Thread: thread}); e != nil {
				b.closeLocked()
				return e
			}
		} else {
			rows := append(append([]envelope(nil), b.history...), row)
			size := b.size + len(w) + len(thread) + 32
			for len(rows) > maxKeep || size > maxHistory {
				size -= len(rows[0].Wire) + len(rows[0].Thread) + 32
				rows = rows[1:]
			}
			if e = b.checkpoint(rows); e != nil {
				if isDelete {
					b.closeLocked()
				}
				return e
			}
			b.history = rows
			b.size = size
		}
		b.seq = row.Seq
	}
	b.fanoutLocked(row)
	return nil
}
func (b *bus) fanoutLocked(row envelope) {
	for s := range b.subs {
		if !matchTopic(s.thread, row.Thread) {
			continue
		}
		select {
		case s.ch <- row:
		default:
			delete(b.subs, s)
			close(s.ch)
		}
	}
}
func matchTopic(wanted, actual string) bool {
	return wanted == "" || actual == "" || wanted == actual || !strings.Contains(wanted, ":") && "session:"+wanted == actual
}
func eventSize(w uint64, c *http.Request) (uint64, bool) {
	v := c.Header.Get("Last-Event-ID")
	if v != "" {
		n, e := strconv.ParseUint(v, 10, 53)
		if e == nil {
			return min(w, n), true
		}
	}
	n, e := strconv.ParseUint(c.URL.Query().Get("after_seq"), 10, 53)
	if e == nil && n > 0 {
		return min(w, n), true
	}
	return w, false
}
func (b *bus) serveEvents(w http.ResponseWriter, r *http.Request) {
	if !b.checkImportedCursor(w, r, true) {
		return
	}
	s := &subscriber{thread: strings.TrimSpace(r.URL.Query().Get("thread")), ch: make(chan envelope, 16)}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		http.Error(w, "closed", 503)
		return
	}
	latest := b.seq
	cursor, replay := eventSize(latest, r)
	var history []envelope
	if replay {
		for _, v := range b.history {
			if v.Seq > cursor && matchTopic(s.thread, v.Thread) {
				history = append(history, v)
			}
		}
	}
	b.subs[s] = true
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		if b.subs[s] {
			delete(b.subs, s)
			close(s.ch)
		}
		b.mu.Unlock()
	}()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	ctrl := http.NewResponseController(w)
	write := func(data []byte) error {
		_ = ctrl.SetWriteDeadline(time.Now().Add(5 * time.Second))
		if _, e := w.Write(data); e != nil {
			return e
		}
		return ctrl.Flush()
	}
	send := func(f envelope) error {
		b.privacy.RLock()
		defer b.privacy.RUnlock()
		b.mu.Lock()
		closed := b.closed
		f = b.masked(f)
		b.mu.Unlock()
		if closed {
			return errors.New("closed")
		}
		if bytes.Equal(f.Wire, []byte("null")) {
			if f.Seq > 0 {
				return write([]byte(fmt.Sprintf("id: %d\n\n", f.Seq)))
			}
			return nil
		}
		var raw bytes.Buffer
		if f.Seq > 0 {
			fmt.Fprintf(&raw, "id: %d\n", f.Seq)
		}
		raw.WriteString("data: ")
		raw.Write(f.Wire)
		raw.WriteString("\n\n")
		return write(raw.Bytes())
	}
	if replay && b.journal != nil {
		if latest > maxKeep {
			cursor = max(cursor, latest-maxKeep)
		}
		for cursor < latest {
			rows, e := b.journal.ReadPage(r.Context(), "", cursor, latest, 8)
			if e != nil || len(rows) == 0 {
				return
			}
			for _, row := range rows {
				if row.Seq != cursor+1 {
					return
				}
				cursor = row.Seq
				if matchTopic(s.thread, row.Thread) {
					if e = send(envelope{Thread: row.Thread, Seq: row.Seq, Deleted: row.Deleted, Wire: row.Wire}); e != nil {
						return
					}
				}
			}
		}
	}
	for _, f := range history {
		if e := send(f); e != nil {
			return
		}
	}
	if e := write([]byte(fmt.Sprintf("id: %d\n\n", latest))); e != nil {
		return
	}
	timer := time.NewTicker(15 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case f, ok := <-s.ch:
			if !ok {
				return
			}
			if e := send(f); e != nil {
				return
			}
		case <-timer.C:
			if e := write([]byte(": keepalive\n\n")); e != nil {
				return
			}
		}
	}
}
func (b *bus) close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closeLocked()
}
func (b *bus) closeLocked() {
	if b.closed {
		return
	}
	b.closed = true
	if b.journal != nil {
		_ = b.journal.Close()
	}
	for s := range b.subs {
		delete(b.subs, s)
		close(s.ch)
	}
}

func newDurableBus(root string) (*bus, error) {
	dir := filepath.Join(root, "data")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	if real, err := filepath.EvalSymlinks(dir); err != nil || !samePath(real, dir) {
		return nil, errors.New("invalid event directory")
	}
	j, seq, err := persistence.OpenEventJournal(filepath.Join(dir, "go-events.db"))
	if err != nil {
		return nil, err
	}
	return &bus{journal: j, seq: seq, retired: map[string]bool{}, subs: map[*subscriber]bool{}}, nil
}

// Stream bounded pages rather than allocating an unbounded response. A single
// deadline caps the time a slow reader can defer a privacy-sensitive delete.
func (b *bus) serveThread(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		reject(w, 405, "method not allowed")
		return
	}
	thread := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/thread/"), "/events")
	if thread == "" || strings.ContainsAny(thread, "/\x00") || len(thread) > 512 || r.URL.Path != "/api/thread/"+thread+"/events" {
		reject(w, 404, "not found")
		return
	}
	if !b.checkImportedCursor(w, r, false) {
		return
	}
	q := r.URL.Query()
	after, err := strconv.ParseUint(q.Get("after_seq"), 10, 53)
	if err != nil {
		after = 0
	}
	limit, err := strconv.Atoi(q.Get("limit"))
	if err != nil {
		limit = 500
	}
	limit = min(max(limit, 0), 5000)
	b.privacy.RLock()
	defer b.privacy.RUnlock()
	b.mu.Lock()
	latest, closed := b.seq, b.closed
	b.mu.Unlock()
	if closed {
		reject(w, 503, "closed")
		return
	}
	ctrl := http.NewResponseController(w)
	_ = ctrl.SetWriteDeadline(time.Now().Add(5 * time.Second))
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	key, _ := json.Marshal(thread)
	first := true
	writeHeader := func() error {
		_, err := fmt.Fprintf(w, "{\"thread_id\":%s,\"events\":[", key)
		return err
	}
	for after < latest && limit > 0 {
		rows, err := b.journal.ReadPage(r.Context(), thread, after, latest, min(limit, 8))
		if err != nil {
			if first {
				reject(w, 503, "history unavailable")
			}
			return
		}
		if len(rows) == 0 {
			break
		}
		for _, row := range rows {
			if first {
				if writeHeader() != nil {
					return
				}
				first = false
			} else if _, err = io.WriteString(w, ","); err != nil {
				return
			}
			event := struct {
				Seq     uint64          `json:"seq"`
				TS      float64         `json:"ts"`
				Thread  string          `json:"thread_id"`
				Topic   string          `json:"topic"`
				Sender  string          `json:"sender"`
				Payload json.RawMessage `json:"payload"`
			}{}
			if json.Unmarshal(row.Wire, &event) != nil {
				return
			}
			event.Seq, event.TS, event.Thread = row.Seq, row.TS, thread
			if err = json.NewEncoder(w).Encode(event); err != nil {
				return
			}
			after = row.Seq
			limit--
		}
	}
	if first && writeHeader() != nil {
		return
	}
	_, _ = io.WriteString(w, "]}")
}

func (b *bus) publishTerminal(batch persistence.TerminalBatch) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	thread := "session:" + batch.Session
	if b.closed || b.journal == nil || b.retired[thread] {
		return false, errors.New("terminal journal unavailable")
	}
	fresh, err := b.journal.AppendTerminal(b.seq+1, batch)
	if err != nil {
		b.closeLocked()
		return false, err
	}
	if fresh {
		for _, wire := range batch.Frames {
			b.seq++
			b.fanoutLocked(envelope{Seq: b.seq, Thread: thread, Wire: wire})
		}
	}
	return fresh, nil
}
