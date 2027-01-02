package external

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type ProcessSpec struct {
	Program string
	Args    []string
	Dir     string
	Env     map[string]string
}
type lineWorker struct {
	cmd      *exec.Cmd
	in       io.WriteCloser
	out      *os.File
	reader   *bufio.Reader
	contain  func() error
	exited   chan struct{}
	once     sync.Once
	closeErr error
	mu       sync.Mutex
}
type packet struct {
	V int `json:"v"`
	Invocation
}
type wireResult struct {
	V      int             `json:"v"`
	ID     string          `json:"id"`
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result"`
	Code   string          `json:"code"`
}

const maxReply = 4 << 20

// NewProcess starts a trusted program under process tree containment. Never populate Program, Args, Dir, Env from model input.
// The child inherits no caller secrets, proxy settings, NODE_OPTIONS or PATH.
func NewProcess(ctx context.Context, spec ProcessSpec) (Worker, error) {
	if ctx == nil || !filepath.IsAbs(spec.Program) || !filepath.IsAbs(spec.Dir) {
		return nil, errors.New("trusted absolute helper and directory required")
	}
	if e := ctx.Err(); e != nil {
		return nil, e
	}
	st, e := os.Stat(spec.Program)
	if e != nil || !st.Mode().IsRegular() {
		return nil, ErrUnavailable
	}
	cmd := exec.Command(spec.Program, spec.Args...)
	cmd.Dir = spec.Dir
	prepareCmd(cmd)
	cmd.Env = []string{}
	for _, k := range []string{"SystemRoot", "WINDIR", "SYSTEMDRIVE", "LANG", "LC_ALL"} {
		if v, ok := os.LookupEnv(k); ok {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}
	for k, v := range spec.Env {
		if strings.ContainsAny(k, "=\x00") || strings.ContainsRune(v, 0) {
			return nil, ErrDenied
		}
		switch strings.ToUpper(k) {
		case "FUSION_DATA_ROOT", "TEMP", "TMP", "TMPDIR", "HOME", "USERPROFILE":
		default:
			return nil, errors.New("unapproved helper environment variable")
		}
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	in, e := cmd.StdinPipe()
	if e != nil {
		return nil, e
	}
	r, w, e := os.Pipe()
	if e != nil {
		in.Close()
		return nil, e
	}
	cmd.Stdout = w
	cmd.Stderr = nil // os.DevNull; no io.Copy goroutine held open by descendants
	if e = cmd.Start(); e != nil {
		in.Close()
		r.Close()
		w.Close()
		return nil, ErrUnavailable
	}
	w.Close()
	contain, e := containProcess(cmd)
	if e != nil {
		in.Close()
		_ = cmd.Process.Kill()
		cmd.Wait()
		r.Close()
		return nil, errors.New("cannot safely contain external process")
	}
	proc := &lineWorker{cmd: cmd, in: in, out: r, reader: bufio.NewReaderSize(r, 32<<10), contain: contain, exited: make(chan struct{})}
	go func() { _ = cmd.Wait(); close(proc.exited) }()
	if ctx.Err() != nil {
		proc.Close()
		return nil, ctx.Err()
	}
	return proc, nil
}
func readLimited(r *bufio.Reader) ([]byte, error) {
	var b []byte
	for {
		x, e := r.ReadSlice('\n')
		if len(b)+len(x) > maxReply {
			return nil, ErrProtocol
		}
		b = append(b, x...)
		if e == nil {
			return bytes.TrimSpace(b), nil
		}
		if !errors.Is(e, bufio.ErrBufferFull) {
			return nil, e
		}
	}
}
func (p *lineWorker) Call(ctx context.Context, in Invocation) (json.RawMessage, error) {
	encoded, e := json.Marshal(packet{1, in})
	if e != nil {
		return nil, ErrProtocol
	}
	return p.exchange(ctx, func() (json.RawMessage, error) {
		if _, e := p.in.Write(append(encoded, '\n')); e != nil {
			return nil, ErrUnavailable
		}
		b, e := readLimited(p.reader)
		var r wireResult
		if e != nil || json.Unmarshal(b, &r) != nil || r.V != 1 || r.ID != in.ID || !json.Valid(r.Result) && r.OK {
			return nil, ErrProtocol
		}
		if !r.OK {
			return nil, errors.New("external tool failed")
		}
		return r.Result, nil
	})
}

func (p *lineWorker) exchange(ctx context.Context, send func() (json.RawMessage, error)) (json.RawMessage, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if e := ctx.Err(); e != nil {
		return nil, e
	}
	type answer struct {
		v json.RawMessage
		e error
	}
	ch := make(chan answer, 1)
	go func() {
		v, e := send()
		ch <- answer{v, e}
	}()
	select {
	case a := <-ch:
		return a.v, a.e
	case <-ctx.Done():
		_ = p.Close()
		return nil, ctx.Err()
	}
}
func (p *lineWorker) Close() error {
	p.once.Do(func() {
		// Stop the entire tree before closing pipes. A blocked Windows
		// WriteFile must not hold the emergency stop hostage.
		ce := p.contain()
		_ = p.in.Close()
		_ = p.out.Close()
		select {
		case <-p.exited:
		case <-time.After(2 * time.Second):
			_ = p.cmd.Process.Kill()
			select {
			case <-p.exited:
			case <-time.After(time.Second):
				ce = errors.Join(ce, fmt.Errorf("external process did not exit"))
			}
		}
		p.closeErr = ce
	})
	return p.closeErr
}
