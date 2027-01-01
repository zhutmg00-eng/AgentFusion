package sessionflow

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestHTTPDeletionAndReplayFence(t *testing.T) {
	mock := mockChat(t)
	defer mock.Close()
	root := t.TempDir()
	v, e := Open(context.Background(), root, mock.URL, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer v.Close()
	file := filepath.Join(root, "workspace", "owned-by-user.txt")
	if e = os.WriteFile(file, []byte("never remove"), 0600); e != nil {
		t.Fatal(e)
	}
	body := M{"session_id": "delete-first", "prompt": "complete"}
	wire(t, v, "POST", "/api/sessions", body, 201)
	idle(t, v, "delete-first")
	wire(t, v, "DELETE", "/api/sessions/delete-first?artifacts_mode=other", nil, 400)
	wire(t, v, "GET", "/api/sessions/delete-first", nil, 200)
	wire(t, v, "DELETE", "/api/sessions/delete-first", nil, 200)
	wire(t, v, "GET", "/api/sessions/delete-first", nil, 404)
	if e = v.Close(); e != nil {
		t.Fatal(e)
	}
	v, e = Open(context.Background(), root, mock.URL, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer v.Close()
	wire(t, v, "GET", "/api/sessions/delete-first", nil, 404)
	wire(t, v, "POST", "/api/sessions", body, 410)
	if b, e := os.ReadFile(file); e != nil || string(b) != "never remove" {
		t.Fatal("workspace modified on delete")
	}
}
