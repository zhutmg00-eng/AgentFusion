package app

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"agentfusion/native/internal/client"
	"agentfusion/native/internal/views"
)

func TestDocumentExportAndIntegrity(t *testing.T) {
	root := t.TempDir()
	dest := filepath.Join(root, "saved.doc")
	var opened string
	var reads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer local" {
			t.Error("missing token")
		}
		switch r.URL.RequestURI() {
		case "/api/artifacts/a/raw?version=2", "/api/sessions/s/artifacts/f/raw":
			reads.Add(1)
			fmt.Fprint(w, "content")
		case "/api/sessions/s/files/f":
			fmt.Fprint(w, `{"session_id":"s","file_id":"f","name":"report.doc","binary":true,"size":7}`)
		default:
			t.Errorf("unexpected %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := New(Options{DataRoot: root, SavePreview: func(name string) (string, error) {
		if name != "report.doc" {
			t.Errorf("unsafe filename %q", name)
		}
		return dest, nil
	}, OpenPreview: func(path string) error { opened = path; return nil }})
	api, err := client.New(srv.URL, "local")
	if err != nil {
		t.Fatal(err)
	}
	c.api = api
	f := views.DocumentFile{ID: "a", Version: 2, Name: "../report.doc", Hash: fmt.Sprintf("%x", sha256.Sum256([]byte("content"))), Size: 7}
	if _, err := c.loadDocument(t.Context(), f); err == nil || reads.Load() != 0 || opened != "" {
		t.Fatal("legacy format should require an explicit action")
	}
	if _, err := c.exportDocument(f, false); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(dest); err != nil || string(b) != "content" {
		t.Fatal("missing saved file")
	}
	if err := os.WriteFile(dest, []byte("preserve"), 0600); err != nil {
		t.Fatal(err)
	}
	f.Hash = strings.Repeat("0", 64)
	if _, err := c.exportDocument(f, false); err == nil {
		t.Error("accepted wrong version")
	}
	if b, err := os.ReadFile(dest); err != nil || string(b) != "preserve" {
		t.Fatal("overwrote destination after failed validation")
	}
	p := c.loadPreview(t.Context(), "s", "f")
	if p.File == nil || p.File.Session != "s" || p.File.ID != "f" {
		t.Fatalf("session mapping: %+v", p)
	}
	if _, err := c.exportDocument(*p.File, true); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(opened); err != nil || string(b) != "content" || filepath.Ext(opened) != ".doc" {
		t.Fatal("open copy mismatch")
	}
	c.Close()
	if _, err := os.Stat(opened); !os.IsNotExist(err) {
		t.Error("temporary copy retained")
	}
	if openName("exe") != "预览.bin" || openName("lnk") != "预览.bin" {
		t.Error("unsafe association")
	}
}

func TestArtifactDocumentVersionAndClose(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/artifacts/a/preview":
			fmt.Fprint(w, `{"artifact_id":"a","title":"报告","binary":true,"fallback":true,"version":{"version":2,"size":42,"content_hash":"hash"},"artifact":{"path":"latest.pptx"}}`)
		case "/api/artifacts/a/versions":
			fmt.Fprint(w, `{"artifact":{"current_version":3},"versions":[{"version":2,"path":"files/report.pdf","size":42}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	queue := make(chan func(), 5)
	c := New(Options{})
	c.SetPost(func(fn func()) { queue <- fn })
	api, err := client.New(srv.URL, "local")
	if err != nil {
		t.Fatal(err)
	}
	c.api = api
	c.conn = views.ConnOnline
	defer c.Close()
	next := func() {
		t.Helper()
		select {
		case fn := <-queue:
			fn()
		case <-time.After(15 * time.Second):
			t.Fatal("no preview event")
		}
	}
	c.loadArtifactPreview("a", 0, true)
	next()
	next()
	p := c.model.ArtifactPreview.Peek()
	if p == nil || p.File == nil || p.File.Name != "report.pdf" || p.File.Version != 2 || p.File.Size != 42 || p.File.Hash != "hash" {
		t.Fatalf("wrong version %+v", p)
	}
	c.loadArtifactPreview("a", 2, false)
	next()
	c.model.CloseArtifactPreview()
	next()
	if c.model.ArtifactPreviewOpen.Peek() {
		t.Fatal("late response reopened dialog")
	}
}
