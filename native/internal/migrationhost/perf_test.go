package migrationhost

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// Measures only the pilot's durable event checkpoint and per-event flush.
// The UI, model, database writer and desktop startup are outside this timing.
func BenchmarkPilotDurableAppend(b *testing.B) {
	for _, n := range []int{0, 100, 1000} {
		b.Run(fmt.Sprintf("history%d", n), func(b *testing.B) {
			q, e := newBus(b.TempDir())
			if e != nil {
				b.Fatal(e)
			}
			w, _ := json.Marshal(map[string]any{"topic": "session.fixture.message", "sender": "server", "payload": map[string]string{"text": strings.Repeat("x", 160)}})
			seed := make([]envelope, n)
			size := 0
			for i := range seed {
				seed[i] = envelope{Thread: "session:fixture", Seq: uint64(i + 1), Wire: w}
				size += len(w) + len(seed[i].Thread) + 32
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				b.StopTimer()
				q.history = seed
				q.seq = uint64(n)
				q.size = size
				b.StartTimer()
				if e := q.publish("session:fixture", "session.fixture.message", "server", map[string]string{"text": "one"}, true); e != nil {
					b.Fatal(e)
				}
			}
			b.StopTimer()
		})
	}
}
