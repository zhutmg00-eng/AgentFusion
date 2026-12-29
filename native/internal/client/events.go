package client

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"sync"
	"time"
)

const (
	// DefaultMaxEventFrame bounds one SSE frame (id + data lines).
	DefaultMaxEventFrame = 1 << 20
	// defaultIdleTimeout drops a stream that stops sending anything, including
	// heartbeat comments (the service sends ": keepalive" every SSE_HEARTBEAT_MS).
	defaultIdleTimeout = 45 * time.Second
	defaultBackoffMin  = 200 * time.Millisecond
	defaultBackoffMax  = 5 * time.Second
)

// Event is one dispatched SSE frame.
//
// ID is only set when *this* frame carried an id: an ephemeral turn_event has
// ID == "" and Persistent == false even though an earlier frame had an id.
type Event struct {
	// ID is the frame's explicit id field ("" when the frame had none).
	ID string
	// Persistent reports whether this frame carried an explicit id, i.e. it is
	// a durable event with a global cursor value.
	Persistent bool
	// OnlyID marks the cursor-only frame the service emits after (re)connect:
	// an id with no data.
	OnlyID bool
	// Event is the SSE event name ("message" when the stream did not set one).
	Event string
	// Data is the payload: multiple data: lines joined with "\n".
	Data string
	// Retry is the reconnection hint from a retry: field, if present.
	Retry    time.Duration
	HasRetry bool
}

// EventStream is one /api/events connection that reconnects by itself.
//
// Next() never fails because a connection dropped: it reconnects with
// Last-Event-ID (only once an id has actually been seen) and keeps going until
// ctx is done or a protocol violation occurs.
type EventStream struct {
	c           *Client
	ctx         context.Context
	lastEventID string // cursor used for Last-Event-ID
	maxFrame    int
	idleTimeout time.Duration
	backoffMin  time.Duration
	backoffMax  time.Duration
	reconnect   bool

	mu     sync.Mutex
	items  chan readItem
	closer io.Closer
}

// readItem is what the connection reader hands to Next().
type readItem struct {
	event     Event
	keepAlive bool
	end       bool
	err       error
}

// Events opens the /api/events SSE stream. lastEventID seeds the reconnect
// cursor (pass "" for a fresh subscription).
func (c *Client) Events(ctx context.Context, lastEventID string) (*EventStream, error) {
	if _, err := c.baseURL(); err != nil {
		return nil, err
	}
	return &EventStream{
		c:           c,
		ctx:         ctx,
		lastEventID: lastEventID,
		maxFrame:    DefaultMaxEventFrame,
		idleTimeout: defaultIdleTimeout,
		backoffMin:  defaultBackoffMin,
		backoffMax:  defaultBackoffMax,
		reconnect:   true,
	}, nil
}

// SetMaxFrame overrides the per-frame byte limit.
func (s *EventStream) SetMaxFrame(n int) {
	if n > 0 {
		s.maxFrame = n
	}
}

// SetIdleTimeout overrides the heartbeat timeout (zero disables it).
func (s *EventStream) SetIdleTimeout(d time.Duration) { s.idleTimeout = d }

// SetBackoff overrides the reconnect backoff bounds.
func (s *EventStream) SetBackoff(min, max time.Duration) {
	if min > 0 {
		s.backoffMin = min
	}
	if max >= min && max > 0 {
		s.backoffMax = max
	}
}

// LastEventID returns the cursor that the next reconnect will send.
func (s *EventStream) LastEventID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastEventID
}

// Close releases the current connection. The stream cannot be reused.
func (s *EventStream) Close() error {
	s.mu.Lock()
	s.reconnect = false
	closer := s.closer
	s.closer = nil
	s.items = nil
	s.mu.Unlock()
	if closer != nil {
		return closer.Close()
	}
	return nil
}

// Next returns the next frame. It returns ctx.Err() when the stream is
// cancelled, and a *Error (Kind KindStream) if the server response is invalid.
func (s *EventStream) Next() (Event, error) {
	backoff := s.backoffMin
	for {
		items, err := s.itemsOrConnect()
		if err != nil {
			if s.ctx.Err() != nil {
				return Event{}, s.ctx.Err()
			}
			var cerr *Error
			if errors.As(err, &cerr) && cerr.Kind == KindStream {
				return Event{}, err
			}
			// Transport failure or a non-2xx response: reconnect after a backoff.
			if waitErr := s.sleep(backoff); waitErr != nil {
				return Event{}, waitErr
			}
			backoff = growBackoff(backoff, s.backoffMax)
			continue
		}
		ev, err := s.readFrom(items)
		if err == nil {
			// Keep the connection open for the next frame.
			return ev, nil
		}
		s.drop()
		if s.ctx.Err() != nil {
			return Event{}, s.ctx.Err()
		}
		if !s.reconnectEnabled() {
			return Event{}, err
		}
		var cerr *Error
		if errors.As(err, &cerr) && cerr.Kind == KindStream {
			// A malformed or oversized frame is a protocol violation, not a
			// connection blip: surface it instead of looping.
			return Event{}, err
		}
		if waitErr := s.sleep(backoff); waitErr != nil {
			return Event{}, waitErr
		}
		backoff = growBackoff(backoff, s.backoffMax)
	}
}

// itemsOrConnect returns the reader channel of the live connection, opening one
// when there is none.
func (s *EventStream) itemsOrConnect() (chan readItem, error) {
	s.mu.Lock()
	if s.items != nil {
		ch := s.items
		s.mu.Unlock()
		return ch, nil
	}
	s.mu.Unlock()
	ch, err := s.connect()
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.items = ch
	s.mu.Unlock()
	return ch, nil
}

func growBackoff(d, max time.Duration) time.Duration {
	d *= 2
	if d > max {
		return max
	}
	return d
}

func (s *EventStream) reconnectEnabled() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reconnect
}

func (s *EventStream) sleep(d time.Duration) error {
	if d <= 0 || !s.reconnectEnabled() {
		select {
		case <-s.ctx.Done():
			return s.ctx.Err()
		default:
			return nil
		}
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-s.ctx.Done():
		return s.ctx.Err()
	case <-timer.C:
		return nil
	}
}

// connect opens one SSE request and starts its frame reader.
func (s *EventStream) connect() (chan readItem, error) {
	req, err := s.c.NewRequest(s.ctx, "GET", "/api/events", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Cache-Control", "no-cache")
	s.mu.Lock()
	if s.lastEventID != "" {
		// Only send the header once a durable id has actually been seen.
		req.Header.Set("Last-Event-ID", s.lastEventID)
	}
	s.mu.Unlock()

	resp, err := s.c.httpClient().Do(req)
	if err != nil {
		return nil, transportError("GET /api/events", req, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		err := errorForResponse("GET /api/events", resp, s.c.Token)
		_ = resp.Body.Close()
		return nil, err
	}
	items := make(chan readItem, 32)
	s.mu.Lock()
	s.closer = resp.Body
	s.mu.Unlock()
	go s.readLoop(resp.Body, items)
	return items, nil
}

func (s *EventStream) drop() {
	s.mu.Lock()
	closer := s.closer
	s.closer = nil
	s.items = nil
	s.mu.Unlock()
	if closer != nil {
		_ = closer.Close()
	}
}

// readFrom waits for the next frame, honouring ctx and the idle timeout.
func (s *EventStream) readFrom(items chan readItem) (Event, error) {
	idle := s.idleTimeout
	timer := time.NewTimer(idle)
	defer timer.Stop()
	if idle <= 0 {
		timer.Stop()
	}
	for {
		select {
		case <-s.ctx.Done():
			return Event{}, s.ctx.Err()
		case <-timer.C:
			// No heartbeat: treat the connection as dead and reconnect.
			return Event{}, errIdleTimeout
		case item, ok := <-items:
			if !ok {
				return Event{}, io.EOF
			}
			if item.keepAlive {
				if idle > 0 && !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				if idle > 0 {
					timer.Reset(idle)
				}
				continue
			}
			if item.end {
				if item.err == nil {
					return Event{}, io.EOF
				}
				return Event{}, item.err
			}
			// A dispatched frame is also proof of life.
			if idle > 0 && !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			if idle > 0 {
				timer.Reset(idle)
			}
			if item.event.Persistent {
				s.mu.Lock()
				s.lastEventID = item.event.ID
				s.mu.Unlock()
			}
			return item.event, nil
		}
	}
}

var errIdleTimeout = errors.New("client: SSE 心跳超时")

// readLoop parses SSE frames from body until EOF or an error.
func (s *EventStream) readLoop(body io.ReadCloser, items chan readItem) {
	defer close(items)
	defer func() { _ = body.Close() }()

	const defaultEventName = "message"
	br := bufio.NewReaderSize(body, 8*1024)
	var (
		id       string
		hasID    bool
		event    string
		data     [][]byte
		hasData  bool
		retry    time.Duration
		hasRetry bool
		frameLen int
	)
	send := func(item readItem) bool {
		select {
		case items <- item:
			return true
		case <-s.ctx.Done():
			return false
		}
	}

	for {
		line, err := readSSELine(br, s.maxFrame-frameLen)
		if err != nil {
			if errors.Is(err, ErrFrameTooLarge) {
				send(readItem{end: true, err: &Error{Kind: KindStream, Op: "GET /api/events", Err: ErrFrameTooLarge}})
				return
			}
			if errors.Is(err, io.EOF) {
				send(readItem{end: true})
				return
			}
			send(readItem{end: true, err: err})
			return
		}
		frameLen += len(line) + 1
		if frameLen > s.maxFrame {
			send(readItem{end: true, err: &Error{Kind: KindStream, Op: "GET /api/events", Err: ErrFrameTooLarge}})
			return
		}
		if len(line) == 0 {
			// Blank line dispatches the frame.
			switch {
			case hasData || hasID:
				ev := Event{
					Event:    defaultEventName,
					Retry:    retry,
					HasRetry: hasRetry,
				}
				if event != "" {
					ev.Event = event
				}
				if hasID {
					ev.ID = id
					ev.Persistent = true
				}
				if hasData {
					ev.Data = string(bytes.Join(data, []byte("\n")))
				} else {
					// id-only frame: the reconnect cursor, no payload.
					ev.OnlyID = true
				}
				if !send(readItem{event: ev}) {
					return
				}
			}
			id, hasID, event, data, hasData, retry, hasRetry, frameLen = "", false, "", nil, false, 0, false, 0
			continue
		}
		if line[0] == ':' {
			// Comment / heartbeat. It produces no event but proves liveness.
			if !send(readItem{keepAlive: true}) {
				return
			}
			continue
		}
		field, value := splitSSEField(line)
		switch field {
		case "data":
			data = append(data, value)
			hasData = true
		case "id":
			// The spec ignores an id containing NUL.
			if !bytes.ContainsRune(value, 0) {
				id = string(value)
				hasID = true
			}
		case "event":
			event = string(value)
		case "retry":
			if n, err := strconv.Atoi(string(value)); err == nil && n >= 0 {
				retry = time.Duration(n) * time.Millisecond
				hasRetry = true
			}
		default:
			// Unknown fields are ignored (SSE spec).
		}
	}
}

// maxLineBytes bounds one physical line so a hostile stream cannot exhaust
// memory before the frame limit trips.
const maxLineBytes = 4 << 20

func readSSELine(br *bufio.Reader, budget int) ([]byte, error) {
	limit := maxLineBytes
	if budget > 0 && budget < limit {
		limit = budget
	}
	var line []byte
	for {
		chunk, err := br.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			if len(line)+len(chunk) > limit {
				return nil, ErrFrameTooLarge
			}
			line = append(line, chunk...)
			continue
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		if len(line)+len(chunk) > limit {
			return nil, ErrFrameTooLarge
		}
		line = append(line, chunk...)
		if errors.Is(err, io.EOF) {
			if len(line) == 0 {
				return nil, io.EOF
			}
			// A trailing line without a newline is dropped: the frame it
			// belongs to was never terminated by a blank line anyway.
			return nil, io.EOF
		}
		break
	}
	line = bytes.TrimSuffix(line, []byte("\n"))
	line = bytes.TrimSuffix(line, []byte("\r"))
	return line, nil
}

func splitSSEField(line []byte) (string, []byte) {
	idx := bytes.IndexByte(line, ':')
	if idx < 0 {
		return string(line), nil
	}
	field := string(line[:idx])
	value := line[idx+1:]
	if len(value) > 0 && value[0] == ' ' {
		value = value[1:]
	}
	return field, value
}

// String describes the stream without leaking the token.
func (s *EventStream) String() string {
	return fmt.Sprintf("client.EventStream{base:%s lastEventID:%q}", s.c.BaseURL, s.LastEventID())
}
