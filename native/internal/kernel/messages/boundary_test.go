package messages

import (
	"agentfusion/native/internal/kernel/sse"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Reuse tool-call IDs across conversations. Mixing request-local assembly state
// would attach a file name, usage total or a terminal event to the wrong caller.
func TestConcurrentStreamIsolation(t *testing.T) {
	const count = 64
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var body obj
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		id := str(body["model"])
		w.Header().Set("Content-Type", "text/event-stream")
		parse := func(v obj) {
			packet, _ := json.Marshal(v)
			fmt.Fprintf(w, "data: %s\n\n", packet)
			w.(http.Flusher).Flush()
		}
		parse(obj{"type": "message_start", "message": obj{"usage": obj{"input_tokens": 2}}})
		for i := 0; i < 3; i++ {
			parse(obj{"type": "content_block_start", "index": i, "content_block": obj{"type": "tool_use", "id": fmt.Sprintf("t%d", i), "name": "read"}})
		}
		for i := 2; i >= 0; i-- {
			parse(obj{"type": "content_block_delta", "index": i, "delta": obj{"type": "input_json_delta", "partial_json": "{\"path\":\""}})
		}
		for i := 0; i < 3; i++ {
			parse(obj{"type": "content_block_delta", "index": i, "delta": obj{"type": "input_json_delta", "partial_json": fmt.Sprintf("%s/%d\"}", id, i)}})
		}
		parse(obj{"type": "message_delta", "delta": obj{"stop_reason": "tool_use"}, "usage": obj{"output_tokens": 1}})
		parse(obj{"type": "message_stop"})
	}))
	defer srv.Close()
	var wg sync.WaitGroup
	for i := 0; i < count; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			id := fmt.Sprintf("session-%d", i)
			var ev []obj
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			err := Stream(ctx, obj{"id": id, "baseUrl": srv.URL}, obj{}, "", srv.Client(), func(e obj) error { ev = append(ev, e); return nil })
			if err != nil || len(ev) != 15 {
				t.Errorf("session %s: %v, event count %d", id, err, len(ev))
				return
			}
			for n := 0; n < 3; n++ {
				v := ev[10+n]
				if v["id"] != fmt.Sprintf("t%d", n) || v["type"] != "tool_call_end" || object(v["args"])["path"] != fmt.Sprintf("%s/%d", id, n) {
					t.Errorf("session %s mix-up", id)
					return
				}
			}
			final := ev[len(ev)-1]
			msg := object(final["message"])
			if final["type"] != "finish" || msg["model"] != id || msg["stopReason"] != "tool_calls" || len(list(msg["content"])) != 3 {
				t.Errorf("session %s bad finish", id)
			}
		}(i)
	}
	wg.Wait()
	if n := calls.Load(); n != count {
		t.Fatalf("got %d sends instead of %d", n, count)
	}
}

func TestUnexpectedBodyCutAtProvider(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		// A longer declared Content-Length makes net/http expose actual read failure
		// rather than a clean EOF. The incomplete block must never issue a tool event.
		w.Header().Set("Content-Length", "1000")
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\"")
	}))
	defer srv.Close()
	var kinds []string
	if e := Stream(context.Background(), obj{"baseUrl": srv.URL}, obj{}, "", srv.Client(), func(v obj) error { kinds = append(kinds, str(v["type"])); return nil }); e != nil {
		t.Fatal(e)
	}
	compare(t, kinds, []string{"start", "error"})
	if calls.Load() != 1 {
		t.Fatal("replayed truncated request")
	}
}

func TestMalformedToolArgumentsHaveStableClass(t *testing.T) {
	s := state{blocks: map[int]*block{0: {typ: "tool_use", id: "c", name: "read"}}}
	var got []obj
	s.send = func(v obj) error { got = append(got, v); return nil }
	s.blocks[0].input.WriteString("{")
	if s.finish() != reachedTerminal {
		t.Fatal("missing terminal")
	}
	end := got[0]
	m := object(got[2]["message"])
	c := object(list(m["content"])[0])
	if !strings.HasPrefix(str(end["argumentsError"]), "工具参数不是合法 JSON：") || end["argumentsError"] != c["argumentsError"] || len(object(end["args"])) != 0 {
		t.Fatal("inconsistent malformed arguments")
	}
}

func TestContentBoundDoesNotCompleteOrEmitTool(t *testing.T) {
	s := state{n: maxContent, blocks: map[int]*block{}}
	count := 0
	s.send = func(obj) error { count++; return nil }
	// Feed a valid single-byte delta just beyond the accumulated limit.
	e := s.frame(sse.Frame{Data: `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"x"}}`})
	if e == nil || count != 0 {
		t.Fatal("content cap bypassed", e, count)
	}
}
