package host

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"agentfusion/native/internal/protocol"
)

// Defaults from DESKTOP_PROTOCOL.md and MYGO_DESKTOP.md §3.
const (
	DefaultReadyTimeout    = 10 * time.Second
	DefaultShutdownTimeout = 8 * time.Second
	DefaultStderrTailBytes = 64 * 1024
	// defaultKillWait bounds how long we wait for a killed process to be reaped.
	defaultKillWait = 5 * time.Second
)

// ErrorKind classifies a host failure.
type ErrorKind string

// Failure kinds reported by *Error.
const (
	KindOptions  ErrorKind = "options"
	KindExec     ErrorKind = "exec"
	KindTimeout  ErrorKind = "timeout"
	KindEOF      ErrorKind = "eof"
	KindProtocol ErrorKind = "protocol"
	KindFatal    ErrorKind = "fatal"
	KindExit     ErrorKind = "exit"
	KindShutdown ErrorKind = "shutdown"
)

// Error is a failure while starting, running or stopping the child process.
// It never carries the access token: only the fatal frame fields, the exit
// code and the (redacted) stderr tail are attached.
type Error struct {
	Kind      ErrorKind
	FatalCode string
	FatalMsg  string
	ExitCode  int
	// PID is the child process id when the failure happened after Start, so a
	// caller (and the tests) can confirm the process tree is gone.
	PID    int
	Stderr string
	Err    error
}

// Error implements the error interface.
func (e *Error) Error() string {
	var sb strings.Builder
	sb.WriteString("host: ")
	switch e.Kind {
	case KindFatal:
		sb.WriteString(fmt.Sprintf("子进程报告 fatal(%s)", e.FatalCode))
		if e.FatalMsg != "" {
			sb.WriteString(": " + e.FatalMsg)
		}
	case KindEOF:
		sb.WriteString("子进程在发送 ready 前关闭了 stdout")
		if e.ExitCode != 0 {
			sb.WriteString(fmt.Sprintf("（退出码 %d）", e.ExitCode))
		}
	case KindExit:
		sb.WriteString(fmt.Sprintf("子进程退出，退出码 %d", e.ExitCode))
	case KindTimeout:
		sb.WriteString("等待子进程超时")
	case KindProtocol:
		sb.WriteString("控制帧协议错误")
	case KindShutdown:
		sb.WriteString("关闭子进程失败")
	case KindExec:
		sb.WriteString("无法启动 Node 子进程")
	case KindOptions:
		sb.WriteString("启动参数无效")
	default:
		sb.WriteString(string(e.Kind))
	}
	if e.Err != nil {
		sb.WriteString(": " + e.Err.Error())
	}
	if tail := strings.TrimSpace(e.Stderr); tail != "" {
		sb.WriteString(" | stderr: " + tail)
	}
	return sb.String()
}

// Unwrap exposes the wrapped cause for errors.Is / errors.As.
func (e *Error) Unwrap() error { return e.Err }

// Options configures Launch.
type Options struct {
	// NodePath is the node executable. Empty means "look up node in PATH".
	NodePath string
	// EntryScript is <installDir>/src/desktop/entry.js.
	EntryScript string
	// InstallDir is the read-only install directory used as the child's cwd.
	// Empty means the directory of EntryScript.
	InstallDir string
	// DataRoot is the absolute data root passed as --data-root.
	DataRoot string
	// ExtraEnv appends KEY=VALUE entries after the whitelisted environment.
	// Callers must never put the token here.
	ExtraEnv []string
	// ReadyTimeout bounds the wait for the ready frame (default 10s).
	ReadyTimeout time.Duration
	// ShutdownTimeout bounds the graceful shutdown (default 8s).
	ShutdownTimeout time.Duration
	// StderrTailBytes bounds the retained stderr tail (default 64 KiB).
	StderrTailBytes int
	// StdoutFrameLimit overrides the per-frame stdout limit (default 1 MiB).
	StdoutFrameLimit int
	// Crypto is the credential protection backend answering crypto_request
	// frames (DESKTOP_PROTOCOL.md §8). nil means "no capability": every request
	// is answered with ok:false,error:"unavailable" and the Node side keeps
	// provider credentials in memory only (never plaintext on disk).
	Crypto Crypto
	// GoModels enables the negotiated provider stream on this child's pipes.
	GoModels bool
}

func (o Options) normalized() Options {
	if o.InstallDir == "" && o.EntryScript != "" {
		o.InstallDir = filepath.Dir(o.EntryScript)
	}
	if o.ReadyTimeout <= 0 {
		o.ReadyTimeout = DefaultReadyTimeout
	}
	if o.ShutdownTimeout <= 0 {
		o.ShutdownTimeout = DefaultShutdownTimeout
	}
	if o.StderrTailBytes <= 0 {
		o.StderrTailBytes = DefaultStderrTailBytes
	}
	if o.StdoutFrameLimit <= 0 {
		o.StdoutFrameLimit = protocol.MaxOutFrameBytes
	}
	return o
}

func (o Options) validate() error {
	if strings.TrimSpace(o.EntryScript) == "" {
		return &Error{Kind: KindOptions, Err: errors.New("EntryScript 不能为空")}
	}
	if !filepath.IsAbs(o.EntryScript) {
		return &Error{Kind: KindOptions, Err: fmt.Errorf("EntryScript 必须是绝对路径: %q", o.EntryScript)}
	}
	if _, err := os.Stat(o.EntryScript); err != nil {
		return &Error{Kind: KindOptions, Err: fmt.Errorf("找不到入口脚本 %s", o.EntryScript)}
	}
	if o.DataRoot == "" {
		return &Error{Kind: KindOptions, Err: errors.New("DataRoot 不能为空")}
	}
	if !filepath.IsAbs(o.DataRoot) {
		return &Error{Kind: KindOptions, Err: fmt.Errorf("DataRoot 必须是绝对路径: %q", o.DataRoot)}
	}
	if strings.ContainsRune(o.DataRoot, 0) {
		return &Error{Kind: KindOptions, Err: errors.New("DataRoot 含有非法字符")}
	}
	if _, err := os.Stat(o.InstallDir); err != nil {
		return &Error{Kind: KindOptions, Err: fmt.Errorf("安装目录不可用: %s", o.InstallDir)}
	}
	return nil
}

// Instance is a running Node service child process.
//
// Token is exported because the HTTP client needs it, but it is never logged:
// String() and all error paths redact it.
type Instance struct {
	// Port is the loopback port reported by the ready frame.
	Port int
	// InstanceID is the service instance UUID from the ready frame.
	InstanceID string
	// Version is the service package version from the ready frame.
	Version string
	// PID is the OS process id of the child (matches the ready frame).
	PID int
	// Token is the 64 character lowercase hex access token.
	Token string
	// BaseURL is http://127.0.0.1:<Port>.
	BaseURL string
	// DataRoot is the data root the child was started with.
	DataRoot string

	opts   Options
	models *modelBridge

	cmd    *exec.Cmd
	stdin  *os.File
	stdout *os.File
	stderr *os.File
	enc    *protocol.Encoder
	dec    *protocol.Decoder
	// writeMu serialises every write to the child's stdin: the init frame, the
	// crypto_response frames the pump produces and the shutdown frame plus the
	// stdin close must never interleave on the channel.
	writeMu sync.Mutex
	job     *processJob
	jobErr  error

	tail *tailBuffer

	mu    sync.Mutex
	state childState

	readySig   chan struct{}
	stoppedSig chan struct{}
	fatalSig   chan struct{}
	pumpDone   chan struct{}
	exited     chan struct{}

	exitCode int
	exitErr  error

	killed       atomic.Bool
	shutdownOnce sync.Once
	shutdownErr  error
	killOnce     sync.Once
	killErr      error
	closeOnce    sync.Once
	closeErr     error
}

type childState struct {
	ready       *protocol.Ready
	stopped     *protocol.Stopped
	fatal       *protocol.Fatal
	protocolErr error
	eof         bool
}

// Launch starts the Node child, performs the init/ready handshake and returns
// the running instance. On any failure the child process tree is killed before
// Launch returns, so a failed launch never leaves an orphan behind.
func Launch(ctx context.Context, opts Options) (*Instance, error) {
	opts = opts.normalized()
	if err := opts.validate(); err != nil {
		return nil, err
	}
	nodePath := opts.NodePath
	if nodePath == "" {
		found, err := exec.LookPath("node")
		if err != nil {
			return nil, &Error{Kind: KindOptions, Err: errors.New("PATH 中没有找到 node")}
		}
		nodePath = found
	}

	token, err := newToken()
	if err != nil {
		return nil, &Error{Kind: KindExec, Err: fmt.Errorf("生成访问令牌失败: %w", err)}
	}

	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		return nil, &Error{Kind: KindExec, Err: fmt.Errorf("创建 stdin 管道失败: %w", err)}
	}
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		closeAll(stdinR, stdinW)
		return nil, &Error{Kind: KindExec, Err: fmt.Errorf("创建 stdout 管道失败: %w", err)}
	}
	stderrR, stderrW, err := os.Pipe()
	if err != nil {
		closeAll(stdinR, stdinW, stdoutR, stdoutW)
		return nil, &Error{Kind: KindExec, Err: fmt.Errorf("创建 stderr 管道失败: %w", err)}
	}

	cmd := exec.Command(nodePath, opts.EntryScript, "--data-root", opts.DataRoot)
	cmd.Dir = opts.InstallDir
	cmd.Env = childEnv(opts.ExtraEnv)
	cmd.Stdin = stdinR
	cmd.Stdout = stdoutW
	cmd.Stderr = stderrW
	cmd.SysProcAttr = platformSysProcAttr()

	inst := &Instance{
		Token:      token,
		DataRoot:   opts.DataRoot,
		opts:       opts,
		cmd:        cmd,
		stdin:      stdinW,
		stdout:     stdoutR,
		stderr:     stderrR,
		enc:        protocol.NewEncoder(stdinW, protocol.MaxInFrameBytes),
		dec:        protocol.NewDecoder(stdoutR, opts.StdoutFrameLimit),
		tail:       newTailBuffer(opts.StderrTailBytes),
		readySig:   make(chan struct{}),
		stoppedSig: make(chan struct{}),
		fatalSig:   make(chan struct{}),
		pumpDone:   make(chan struct{}),
		exited:     make(chan struct{}),
	}

	// The parent must close the child-side pipe ends after Start, whether or
	// not it succeeded, so EOF shows up when the child exits.
	startErr := cmd.Start()
	closeAll(stdinR, stdoutW, stderrW)
	if startErr != nil {
		inst.Close()
		return nil, &Error{Kind: KindExec, Err: startErr}
	}
	inst.PID = cmd.Process.Pid

	// Job object attachment. A Windows process cannot be created suspended
	// through os/exec without a custom CreateProcess, so we assign right after
	// Start. The race (a grandchild escaping the job before assignment) is
	// closed by the protocol itself: the child blocks on the init frame we have
	// not written yet and therefore cannot spawn anything before the assignment
	// happens. This keeps the code on the standard os/exec path.
	job, jobErr := newProcessJob()
	if jobErr == nil {
		if err := job.assign(inst.PID); err != nil {
			_ = job.close()
			inst.jobErr = err
		} else {
			inst.job = job
		}
	} else {
		inst.jobErr = jobErr
	}
	if inst.jobErr != nil {
		// 挂载失败意味着进程树清理只剩 killProcessTree（taskkill）兜底：
		// 至少把原因记进日志，不再让 jobErr 无人读。
		log.Printf("agentfusion: host: 子进程 %d 未挂进 job 对象，进程树清理退化为 taskkill 兜底: %v", inst.PID, inst.jobErr)
	}

	init := protocol.Init{Type: protocol.TypeInit, Protocol: protocol.Version, Token: token}
	if opts.GoModels {
		init.ModelTransport = protocol.GoModelTransport
		inst.models = newModelBridge(inst.writeFrame)
	}
	go inst.pump()
	go inst.drainStderr()
	go inst.wait()

	if err := inst.writeFrame(init); err != nil {
		return nil, inst.abort(&Error{Kind: KindExec, Err: fmt.Errorf("写入 init 帧失败: %w", err)})
	}

	if err := inst.waitReady(ctx, opts.ReadyTimeout); err != nil {
		return nil, inst.abort(err)
	}

	st := inst.snapshotState()
	ready := *st.ready
	if ready.ModelTransport != init.ModelTransport {
		return nil, inst.abort(&Error{Kind: KindProtocol, Err: errors.New("模型传输协议不匹配，请检查桌面程序和服务版本")})
	}
	if ready.PID != 0 && ready.PID != inst.PID {
		return nil, inst.abort(&Error{
			Kind: KindProtocol,
			Err:  fmt.Errorf("ready.pid=%d 与子进程 pid=%d 不一致", ready.PID, inst.PID),
		})
	}
	inst.Port = ready.Port
	inst.InstanceID = ready.InstanceID
	inst.Version = ready.Version
	inst.BaseURL = fmt.Sprintf("http://127.0.0.1:%d", ready.Port)
	return inst, nil
}

// abort tears the child down and returns err unchanged.
func (i *Instance) abort(err error) error {
	var herr *Error
	if errors.As(err, &herr) && herr.PID == 0 {
		herr.PID = i.PID
	}
	_ = i.Kill()
	_ = i.Close()
	return err
}

func (i *Instance) waitReady(ctx context.Context, timeout time.Duration) error {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		st := i.snapshotState()
		switch {
		case st.ready != nil:
			if err := st.ready.Validate(); err != nil {
				return &Error{Kind: KindProtocol, Err: err}
			}
			return nil
		case st.fatal != nil:
			return i.fatalError()
		case st.protocolErr != nil:
			return &Error{Kind: KindProtocol, Err: st.protocolErr, Stderr: i.StderrTail()}
		case st.eof:
			// stdout closing usually means the child is exiting; give the
			// waiter a moment so the exit code lands in the error.
			i.awaitExitBriefly(500 * time.Millisecond)
			return &Error{
				Kind:     KindEOF,
				ExitCode: i.exitStatus(),
				Stderr:   i.StderrTail(),
			}
		case i.isExited():
			return &Error{
				Kind:     KindExit,
				ExitCode: i.exitStatus(),
				Err:      i.exitErrValue(),
				Stderr:   i.StderrTail(),
			}
		}
		select {
		case <-i.readySig:
		case <-i.fatalSig:
		case <-i.pumpDone:
		case <-i.exited:
		case <-ctx.Done():
			return &Error{Kind: KindTimeout, Err: ctx.Err(), Stderr: i.StderrTail()}
		case <-timer.C:
			return &Error{
				Kind:   KindTimeout,
				Err:    fmt.Errorf("%s 内没有收到 ready 帧", timeout),
				Stderr: i.StderrTail(),
			}
		}
	}
}

func (i *Instance) fatalError() error {
	st := i.snapshotState()
	e := &Error{Kind: KindFatal, Stderr: i.StderrTail()}
	if st.fatal != nil {
		e.FatalCode = st.fatal.Code
		e.FatalMsg = st.fatal.Message
	}
	if i.isExited() {
		e.ExitCode = i.exitStatus()
	}
	return e
}

// pump reads stdout frames until EOF. After ready it keeps draining so the
// child can never block on a full stdout pipe.
func (i *Instance) pump() {
	defer close(i.pumpDone)
	if i.models != nil {
		defer i.models.close()
	}
	for {
		frame, err := i.dec.ReadFrame()
		if err != nil {
			switch {
			case errors.Is(err, io.EOF):
				i.mu.Lock()
				i.state.eof = true
				i.mu.Unlock()
				return
			case errors.Is(err, protocol.ErrFrameTooLarge), errors.Is(err, protocol.ErrInvalidFrame),
				errors.Is(err, protocol.ErrUnterminatedFrame), errors.Is(err, protocol.ErrFrameNotJSON),
				errors.Is(err, protocol.ErrFrameMissingType):
				// A protocol violation is terminal for the control channel.
				i.mu.Lock()
				i.state.protocolErr = err
				i.mu.Unlock()
				// Keep draining so the child cannot deadlock on a full pipe.
				_, _ = io.Copy(io.Discard, i.stdout)
				return
			default:
				i.mu.Lock()
				if i.state.protocolErr == nil {
					i.state.protocolErr = err
				}
				i.mu.Unlock()
				// 排水后再退出：不排空 stdout，子进程写满 64KB 管道后会挂死。
				// io.Copy 读到进程退出（写端全关 → EOF）或读端被 Close 为止，
				// 没有重试循环。
				_, _ = io.Copy(io.Discard, i.stdout)
				return
			}
		}
		i.handleFrame(frame)
	}
}

func (i *Instance) handleFrame(frame protocol.Frame) {
	switch frame.Type {
	case protocol.TypeReady:
		i.mu.Lock()
		if i.state.ready == nil {
			i.state.ready = frame.Ready
			close(i.readySig)
		}
		i.mu.Unlock()
	case protocol.TypeStopped:
		i.mu.Lock()
		if i.state.stopped == nil {
			i.state.stopped = frame.Stopped
			close(i.stoppedSig)
		}
		i.mu.Unlock()
	case protocol.TypeFatal:
		i.mu.Lock()
		if i.state.fatal == nil {
			i.state.fatal = frame.Fatal
			close(i.fatalSig)
		}
		i.mu.Unlock()
	case protocol.TypeCryptoRequest:
		// Credential bridge (DESKTOP_PROTOCOL.md §8): answered on stdin through
		// the shared write lock. Requests are handled one by one in arrival
		// order; ids are echoed back so Node pairs them however it likes.
		i.handleCryptoRequest(frame.CryptoRequest)
	case protocol.TypeModelRequest, protocol.TypeModelCancel, protocol.TypeModelPull:
		if i.models != nil {
			r := i.snapshotState().ready
			if r != nil && r.ModelTransport == protocol.GoModelTransport &&
				r.Validate() == nil && (r.PID == 0 || r.PID == i.PID) {
				i.models.handle(frame)
			}
		}
	default:
		// Unknown frame types are ignored (DESKTOP_PROTOCOL.md §2), and a
		// duplicate terminal frame cannot happen because the state is latched.
	}
}

// writeFrame writes one control frame to the child's stdin under the shared
// write lock, so a crypto_response can never be interleaved with the init or
// shutdown frames.
func (i *Instance) writeFrame(v any) error {
	i.writeMu.Lock()
	defer i.writeMu.Unlock()
	return i.enc.Encode(v)
}

// writeShutdown asks the child to stop and closes stdin (EOF is the documented
// fallback). Both steps happen under the write lock: no crypto_response may
// slip between the shutdown frame and the EOF.
func (i *Instance) writeShutdown() {
	if i.models != nil {
		i.models.close()
	}
	i.writeMu.Lock()
	defer i.writeMu.Unlock()
	_ = i.enc.Encode(protocol.Shutdown{Type: protocol.TypeShutdown})
	_ = i.stdin.Close()
}

func (i *Instance) drainStderr() {
	buf := make([]byte, 4096)
	for {
		n, err := i.stderr.Read(buf)
		if n > 0 {
			_, _ = i.tail.Write(buf[:n])
		}
		if err != nil {
			return
		}
	}
}

func (i *Instance) wait() {
	err := i.cmd.Wait()
	i.mu.Lock()
	i.exitErr = err
	i.exitCode = exitCodeOf(i.cmd.ProcessState, err)
	i.mu.Unlock()
	close(i.exited)
}

func (i *Instance) snapshotState() childState {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.state
}

func (i *Instance) isExited() bool {
	select {
	case <-i.exited:
		return true
	default:
		return false
	}
}

func (i *Instance) exitStatus() int {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.exitCode
}

func (i *Instance) exitErrValue() error {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.exitErr
}

// Shutdown asks the child to stop, waits for the stopped frame and the process
// exit, and kills the whole tree when the deadline passes. It is idempotent.
func (i *Instance) Shutdown() error {
	i.shutdownOnce.Do(func() { i.shutdownErr = i.shutdown() })
	return i.shutdownErr
}

func (i *Instance) shutdown() error {
	if i.isExited() {
		return i.classifyExit()
	}
	// Ask nicely, then close stdin: EOF is the documented fallback and also
	// covers a child that missed the frame.
	// A stalled child may have a full stdin pipe while streaming. Include
	// waiting for the write lock and flushing shutdown in the deadline.
	go i.writeShutdown()

	deadline := time.NewTimer(i.opts.ShutdownTimeout)
	defer deadline.Stop()

	for {
		select {
		case <-i.stoppedSig:
			// The terminal frame arrived; wait for the process to exit.
			select {
			case <-i.exited:
				return i.classifyExit()
			case <-deadline.C:
				return i.killAfterTimeout()
			}
		case <-i.exited:
			return i.classifyExit()
		case <-deadline.C:
			return i.killAfterTimeout()
		}
	}
}

func (i *Instance) killAfterTimeout() error {
	_ = i.Kill()
	return &Error{
		Kind:   KindTimeout,
		Err:    fmt.Errorf("%s 内子进程没有退出，已强制结束进程树", i.opts.ShutdownTimeout),
		Stderr: i.StderrTail(),
	}
}

// classifyExit turns the observed terminal state into an error (or nil).
func (i *Instance) classifyExit() error {
	st := i.snapshotState()
	switch {
	case st.fatal != nil:
		e := &Error{
			Kind:      KindFatal,
			FatalCode: st.fatal.Code,
			FatalMsg:  st.fatal.Message,
			ExitCode:  i.exitStatus(),
			Stderr:    i.StderrTail(),
		}
		return e
	case st.stopped != nil:
		if st.stopped.Code != 0 {
			return &Error{
				Kind:     KindShutdown,
				ExitCode: i.exitStatus(),
				Err:      fmt.Errorf("stopped 帧 code=%d", st.stopped.Code),
				Stderr:   i.StderrTail(),
			}
		}
		if err := i.exitErrValue(); err != nil {
			return &Error{Kind: KindExit, ExitCode: i.exitStatus(), Err: err, Stderr: i.StderrTail()}
		}
		return nil
	case i.exitStatus() != 0:
		return &Error{
			Kind:     KindExit,
			ExitCode: i.exitStatus(),
			Err:      i.exitErrValue(),
			Stderr:   i.StderrTail(),
		}
	default:
		// Exited 0 without a stopped frame: treat as a clean exit.
		return nil
	}
}

// Kill terminates the child process tree immediately. It is safe to call at
// any time and never blocks for more than defaultKillWait.
func (i *Instance) Kill() error {
	i.killOnce.Do(func() {
		if i.models != nil {
			i.models.close()
		}
		i.killed.Store(true)
		if i.job != nil {
			_ = i.job.terminate()
		} else {
			_ = killProcessTree(i.PID)
		}
		if i.cmd != nil && i.cmd.Process != nil {
			_ = i.cmd.Process.Kill()
		}
		_ = i.stdin.Close()
		i.killErr = i.waitExit(defaultKillWait)
	})
	return i.killErr
}

func (i *Instance) waitExit(timeout time.Duration) error {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-i.exited:
		return nil
	case <-timer.C:
		return fmt.Errorf("子进程 %d 在 %s 内没有退出", i.PID, timeout)
	}
}

// awaitExitBriefly waits for the child to be reaped, up to timeout. It is used
// on error paths where the exit status makes the message more useful.
func (i *Instance) awaitExitBriefly(timeout time.Duration) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-i.exited:
	case <-timer.C:
	}
}

// Close releases every handle. It kills a still running child first, then
// closes the job object (KILL_ON_JOB_CLOSE is the last backstop), the pipes and
// the process handles. It is idempotent.
func (i *Instance) Close() error {
	i.closeOnce.Do(func() {
		if i.cmd != nil && i.cmd.Process != nil && !i.isExited() {
			_ = i.Kill()
		}
		var errs []error
		if i.job != nil {
			if err := i.job.close(); err != nil {
				errs = append(errs, err)
			}
		}
		if i.stdin != nil {
			_ = i.stdin.Close()
		}
		// Closing the read ends unblocks the pumps if a lingering descendant
		// still holds the write end.
		if i.stdout != nil {
			_ = i.stdout.Close()
		}
		if i.stderr != nil {
			_ = i.stderr.Close()
		}
		i.closeErr = errors.Join(errs...)
	})
	return i.closeErr
}

// Done is closed when the child process has been reaped.
func (i *Instance) Done() <-chan struct{} { return i.exited }

// Killed reports whether the host had to terminate the child tree.
func (i *Instance) Killed() bool { return i.killed.Load() }

// Exited reports whether the child process has been reaped.
func (i *Instance) Exited() bool { return i.isExited() }

// Wait blocks until the child is reaped and returns its exit status summary.
func (i *Instance) Wait() error {
	<-i.exited
	return i.exitErrValue()
}

// StderrTail returns the retained stderr tail with the access token redacted.
func (i *Instance) StderrTail() string {
	tail := i.tail.String()
	if tail == "" {
		return ""
	}
	if i.Token != "" {
		tail = strings.ReplaceAll(tail, i.Token, "<token>")
	}
	return tail
}

// Stderr returns the bounded stderr buffer (implements io.Writer) so callers
// can keep draining outside the instance lifetime if they need to.
func (i *Instance) Stderr() io.Writer { return i.tail }

// Redacted returns the token in a log safe form.
func (i *Instance) Redacted() string {
	if i.Token == "" {
		return "<none>"
	}
	return fmt.Sprintf("<%d hex chars redacted>", len(i.Token))
}

// String keeps the token out of %v / %+v output.
func (i *Instance) String() string {
	return fmt.Sprintf("host.Instance{pid:%d port:%d instance:%s version:%s token:%s}",
		i.PID, i.Port, i.InstanceID, i.Version, i.Redacted())
}

// GoString keeps the token out of %#v output.
func (i *Instance) GoString() string { return i.String() }

func newToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func exitCodeOf(state *os.ProcessState, err error) int {
	if state != nil {
		return state.ExitCode()
	}
	if err != nil {
		return -1
	}
	return 0
}

func closeAll(files ...*os.File) {
	for _, f := range files {
		if f != nil {
			_ = f.Close()
		}
	}
}

// tailBuffer keeps the last max bytes written to it.
type tailBuffer struct {
	mu  sync.Mutex
	max int
	buf []byte
}

func newTailBuffer(max int) *tailBuffer {
	if max <= 0 {
		max = DefaultStderrTailBytes
	}
	return &tailBuffer{max: max}
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.max {
		t.buf = append([]byte(nil), t.buf[len(t.buf)-t.max:]...)
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.buf) == 0 {
		return ""
	}
	s := string(t.buf)
	// Drop a split UTF-8 sequence at the truncation boundary.
	for len(s) > 0 && !utf8Start(s[0]) {
		s = s[1:]
	}
	return s
}

func utf8Start(b byte) bool { return b&0xC0 != 0x80 }

// envWhitelist is the minimal environment the Node child needs. Nothing else
// (no NODE_OPTIONS, no FUSION_DATA_ROOT, never the token) is inherited.
var envWhitelist = []string{
	"SystemRoot",
	"SystemDrive",
	"windir",
	"PATH",
	"Path",
	"TEMP",
	"TMP",
	"TMPDIR",
	"USERPROFILE",
	"HOME",
	"HOMEDRIVE",
	"HOMEPATH",
	"APPDATA",
	"LOCALAPPDATA",
	"PROGRAMDATA",
	"ProgramFiles",
	"ProgramFiles(x86)",
	"ComSpec",
	"PATHEXT",
	"Number_of_Processors",
	"OS",
	"PROCESSOR_ARCHITECTURE",
	"LANG",
	"LC_ALL",
}

func childEnv(extra []string) []string {
	seen := make(map[string]bool, len(envWhitelist)+len(extra))
	env := make([]string, 0, len(envWhitelist)+len(extra))
	add := func(key, value string) {
		lower := strings.ToLower(key)
		if seen[lower] || value == "" {
			return
		}
		seen[lower] = true
		env = append(env, key+"="+value)
	}
	for _, key := range envWhitelist {
		if v, ok := os.LookupEnv(key); ok {
			add(key, v)
		}
	}
	for _, entry := range extra {
		if idx := strings.IndexByte(entry, '='); idx > 0 {
			add(entry[:idx], entry[idx+1:])
		}
	}
	return env
}
