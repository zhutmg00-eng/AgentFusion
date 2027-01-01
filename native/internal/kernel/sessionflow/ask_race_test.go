package sessionflow

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

// The ask timer fires, but the user's answer takes the lock first: the answer
// is accepted (200) and the turn receives it, instead of 200 + a lost answer.
// After the timeout has settled, a late answer is refused with 409.
func TestAskAnswerTimeoutRace(t *testing.T) {
	g := mockChat(t)
	defer g.Close()
	var mu sync.Mutex
	statuses := []string{}
	v, e := Open(context.Background(), t.TempDir(), g.URL, func(_, topic, _ string, p any, _ bool) error {
		if strings.HasSuffix(topic, ".ask_answered") {
			mu.Lock()
			statuses = append(statuses, s(o(p)["status"]))
			mu.Unlock()
		}
		return nil
	})
	if e != nil {
		t.Fatal(e)
	}
	defer v.Close()
	oldTimeout := askTimeout
	askTimeout = 80 * time.Millisecond
	fired, release := make(chan struct{}, 4), make(chan struct{})
	beforeAskSettle = func(status string) {
		if status == "timeout" {
			fired <- struct{}{}
			<-release
		}
	}
	defer func() { askTimeout, beforeAskSettle = oldTimeout, nil }()
	sid := "askrace"
	p := "/api/sessions/" + sid
	wire(t, v, "POST", "/api/sessions", M{"session_id": sid, "prompt": "/plan /goal take input"}, 201)
	var askID string
	for until := time.Now().Add(10 * time.Second); askID == "" && time.Now().Before(until); time.Sleep(2 * time.Millisecond) {
		if arr, _ := wire(t, v, "GET", p, nil, 200)["pending_asks"].([]any); len(arr) > 0 {
			askID = s(o(arr[0])["id"])
		}
	}
	if askID == "" {
		t.Fatal("ask not received")
	}
	<-fired // timer won the select; the turn has not settled yet
	wire(t, v, "POST", p+"/asks/"+askID+"/answer", M{"text": "yes"}, 200)
	beforeAskSettle = nil
	close(release)
	idle(t, v, sid)
	mu.Lock()
	got := append([]string{}, statuses...)
	mu.Unlock()
	if len(got) == 0 || got[0] != "answered" {
		t.Fatal("accepted answer reported as", got)
	}
	wire(t, v, "POST", p+"/asks/"+askID+"/answer", M{"text": "again"}, 409)
}
