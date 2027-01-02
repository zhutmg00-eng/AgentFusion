//go:build windows

// Command edge is an optional local reader for the v1 external driver
// protocol. It does not attach to, inspect or reuse an existing browser.
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

type request struct {
	V        int
	ID, Name string
	Args     map[string]json.RawMessage
}

func render(html []byte) string {
	if len(html) == 0 {
		return ""
	}
	// Render a static copy at a one-use URL. Edge never receives the original
	// address. A CSP sandbox blocks script, refresh, form and resource loads.
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return ""
	}
	path := "/" + rand.Text()
	srv := http.Server{ReadHeaderTimeout: 2 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path || r.Host != l.Addr().String() {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'; base-uri 'none'; form-action 'none'")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(html)
	})}
	go srv.Serve(l)
	defer srv.Close()
	localURL := "http://" + l.Addr().String() + path
	exe := ""
	for _, candidate := range []string{`C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`, `C:\Program Files\Microsoft\Edge\Application\msedge.exe`} {
		if st, e := os.Stat(candidate); e == nil && st.Mode().IsRegular() {
			exe = candidate
			break
		}
	}
	if exe == "" {
		return ""
	}
	cwd, err := os.Getwd()
	if err != nil || !strings.HasPrefix(filepath.Base(cwd), ".external-") {
		return ""
	}
	profile, err := os.MkdirTemp(cwd, "edge-")
	if err != nil {
		return ""
	}
	args := []string{"--headless=new", "--no-first-run", "--no-default-browser-check", "--disable-sync", "--disable-background-networking", "--disable-extensions", "--disable-component-update", "--disable-gpu", "--disable-breakpad", "--disable-crash-reporter", "--user-data-dir=" + profile, "--dump-dom"}
	args = append(args, "--proxy-server=http://127.0.0.1:1", "--proxy-bypass-list=<-loopback>;"+l.Addr().String(), "--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1", "--disable-quic", "--disable-background-timer-throttling")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, append(args, localURL)...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	cmd.Env = append(os.Environ(), "LOCALAPPDATA="+profile, "APPDATA="+profile)
	out, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return ""
	}
	dom, err := io.ReadAll(io.LimitReader(out, (2<<20)+1))
	if len(dom) > 2<<20 || err != nil {
		cancel()
	}
	if cmd.Wait() != nil || err != nil || ctx.Err() != nil || !utf8.Valid(dom) || bytes.Contains(dom, []byte("chrome-error://")) {
		return ""
	}
	return strings.ReplaceAll(string(dom), localURL, "about:blank")
}

func excerpt(s string, i, n int) string {
	a := max(0, i-512)
	b := min(len(s), i+n)
	return strings.ToValidUTF8(s[a:b], "")
}

func main() { serve(fetchResource) }
func serve(fetch func(string, bool) resource) {
	input := bufio.NewScanner(os.Stdin)
	output := json.NewEncoder(os.Stdout)
	var d *document
	for input.Scan() {
		var r request
		if json.Unmarshal(input.Bytes(), &r) != nil || r.V != 1 || r.ID == "" {
			return
		}
		res := handle(r, &d, fetch)
		if output.Encode(map[string]any{"v": 1, "id": r.ID, "ok": res != nil, "result": res}) != nil {
			return
		}
	}
}
