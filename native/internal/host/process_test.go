package host

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"agentfusion/native/internal/protocol"
)

// The fixtures under testdata/ implement docs/DESKTOP_PROTOCOL.md with plain
// node, so the host is tested without src/desktop/entry.js.

func requireNode(t *testing.T) string {
	t.Helper()
	path, err := exec.LookPath("node")
	if err != nil {
		t.Skip("PATH 中没有 node，跳过 Node 子进程测试")
	}
	return path
}

func fixtureOptions(t *testing.T, fixture string) Options {
	t.Helper()
	node := requireNode(t)
	dir, err := filepath.Abs("testdata")
	if err != nil {
		t.Fatal(err)
	}
	return Options{
		NodePath:    node,
		EntryScript: filepath.Join(dir, fixture),
		InstallDir:  dir,
		DataRoot:    t.TempDir(),
	}
}

func launchContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("等待超时: %s", what)
}

func mustLaunch(t *testing.T, opts Options) *Instance {
	t.Helper()
	inst, err := Launch(launchContext(t), opts)
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	t.Cleanup(func() { _ = inst.Close() })
	return inst
}

func asHostError(t *testing.T, err error) *Error {
	t.Helper()
	var herr *Error
	if !errors.As(err, &herr) {
		t.Fatalf("期望 *host.Error，得到 %T: %v", err, err)
	}
	return herr
}

func TestLaunchShutdownHappyPath(t *testing.T) {
	inst := mustLaunch(t, fixtureOptions(t, "entry_ok.js"))

	if inst.Port != 47821 {
		t.Fatalf("port = %d", inst.Port)
	}
	if inst.InstanceID != "11111111-2222-4333-8444-555555555555" {
		t.Fatalf("instanceId = %q", inst.InstanceID)
	}
	if inst.Version != "0.0.0-fixture" {
		t.Fatalf("version = %q", inst.Version)
	}
	if inst.PID <= 0 {
		t.Fatalf("pid = %d", inst.PID)
	}
	if !protocol.ValidToken(inst.Token) {
		t.Fatalf("token 不是 64 位小写十六进制: %q", inst.Token)
	}
	wantURL := fmt.Sprintf("http://127.0.0.1:%d", inst.Port)
	if inst.BaseURL != wantURL {
		t.Fatalf("base url = %q", inst.BaseURL)
	}
	// The token must never show up in formatting or diagnostics.
	for _, s := range []string{inst.String(), fmt.Sprintf("%v", inst), fmt.Sprintf("%+v", inst), fmt.Sprintf("%#v", inst)} {
		if strings.Contains(s, inst.Token) {
			t.Fatalf("格式化输出泄露了 token: %s", s)
		}
	}

	waitFor(t, "stderr 数据根日志", func() bool {
		return strings.Contains(inst.StderrTail(), "data-root="+inst.DataRoot)
	})

	if err := inst.Shutdown(); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	// Idempotent: a second Shutdown keeps the first result and does not hang.
	if err := inst.Shutdown(); err != nil {
		t.Fatalf("second shutdown: %v", err)
	}
	if processAlive(inst.PID) {
		t.Fatalf("子进程 %d 仍在运行", inst.PID)
	}
	if !inst.Exited() {
		t.Fatal("instance 未标记为已退出")
	}
	if err := inst.Kill(); err != nil {
		t.Fatalf("kill after exit: %v", err)
	}
	if err := inst.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if err := inst.Close(); err != nil {
		t.Fatalf("second close: %v", err)
	}
}

func TestLaunchRejectsBadInit(t *testing.T) {
	opts := fixtureOptions(t, "entry_bad_init.js")
	inst, err := Launch(launchContext(t), opts)
	if inst != nil {
		_ = inst.Close()
		t.Fatal("initialized with a rejected init frame")
	}
	herr := asHostError(t, err)
	if herr.Kind != KindFatal || herr.FatalCode != protocol.FatalBadInit {
		t.Fatalf("kind=%s code=%s err=%v", herr.Kind, herr.FatalCode, err)
	}
	if !strings.Contains(herr.Error(), protocol.FatalBadInit) {
		t.Fatalf("错误信息没有带 fatal code: %v", err)
	}
	if herr.PID <= 0 {
		t.Fatal("error 没有带上子进程 pid")
	}
	if processAlive(herr.PID) {
		t.Fatalf("子进程 %d 仍在运行", herr.PID)
	}
}

func TestLaunchReportsFatalFrame(t *testing.T) {
	opts := fixtureOptions(t, "entry_fatal.js")
	inst, err := Launch(launchContext(t), opts)
	if inst != nil {
		_ = inst.Close()
		t.Fatal("fatal frame must not yield an instance")
	}
	herr := asHostError(t, err)
	if herr.Kind != KindFatal {
		t.Fatalf("kind = %s: %v", herr.Kind, err)
	}
	if herr.FatalCode != protocol.FatalListenFailed {
		t.Fatalf("fatal code = %q", herr.FatalCode)
	}
	if herr.FatalMsg != "端口不可用" {
		t.Fatalf("fatal message = %q", herr.FatalMsg)
	}
	// The code and message must reach the caller, the exit code is attached.
	if !strings.Contains(err.Error(), "listen_failed") || !strings.Contains(err.Error(), "端口不可用") {
		t.Fatalf("error text lost the fatal details: %v", err)
	}
	if processAlive(herr.PID) {
		t.Fatalf("子进程 %d 仍在运行", herr.PID)
	}
}

func TestLaunchReadyTimeout(t *testing.T) {
	opts := fixtureOptions(t, "entry_hang.js")
	opts.ReadyTimeout = 700 * time.Millisecond
	start := time.Now()
	inst, err := Launch(launchContext(t), opts)
	if inst != nil {
		_ = inst.Close()
		t.Fatal("hung child must not yield an instance")
	}
	herr := asHostError(t, err)
	if herr.Kind != KindTimeout {
		t.Fatalf("kind = %s: %v", herr.Kind, err)
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("超时参数没生效，耗时 %s", elapsed)
	}
	if !strings.Contains(herr.Error(), "ready") {
		t.Fatalf("error 未说明缺少 ready 帧: %v", err)
	}
	if herr.PID <= 0 || processAlive(herr.PID) {
		t.Fatalf("超时后子进程仍存活: pid=%d", herr.PID)
	}
}

func TestLaunchReportsEarlyExit(t *testing.T) {
	opts := fixtureOptions(t, "entry_exit_early.js")
	inst, err := Launch(launchContext(t), opts)
	if inst != nil {
		_ = inst.Close()
		t.Fatal("child that exited must not yield an instance")
	}
	herr := asHostError(t, err)
	if herr.Kind != KindEOF && herr.Kind != KindExit {
		t.Fatalf("kind = %s: %v", herr.Kind, err)
	}
	if herr.ExitCode != 3 {
		t.Fatalf("exit code = %d, want 3 (%v)", herr.ExitCode, err)
	}
	if herr.PID <= 0 || processAlive(herr.PID) {
		t.Fatalf("子进程仍存活: %d", herr.PID)
	}
}

func TestShutdownFallsBackToStdinEOF(t *testing.T) {
	inst := mustLaunch(t, fixtureOptions(t, "entry_eof_only.js"))
	// The fixture ignores the shutdown frame and only reacts to stdin EOF,
	// which Shutdown closes right after writing the frame.
	if err := inst.Shutdown(); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	if processAlive(inst.PID) {
		t.Fatalf("子进程 %d 仍在运行", inst.PID)
	}
	waitFor(t, "EOF 日志", func() bool {
		return strings.Contains(inst.StderrTail(), "忽略 shutdown 帧")
	})
}

func TestShutdownTimeoutKillsChild(t *testing.T) {
	opts := fixtureOptions(t, "entry_ignore_shutdown.js")
	opts.ShutdownTimeout = 800 * time.Millisecond
	inst := mustLaunch(t, opts)

	start := time.Now()
	err := inst.Shutdown()
	herr := asHostError(t, err)
	if herr.Kind != KindTimeout {
		t.Fatalf("kind = %s: %v", herr.Kind, err)
	}
	if elapsed := time.Since(start); elapsed > 15*time.Second {
		t.Fatalf("shutdown 超时参数没生效，耗时 %s", elapsed)
	}
	if !inst.Killed() {
		t.Fatal("超时后应标记为已强杀")
	}
	if processAlive(inst.PID) {
		t.Fatalf("强杀后子进程 %d 仍存活", inst.PID)
	}
	if !inst.Exited() {
		t.Fatal("强杀后没有回收子进程")
	}
}

func TestKillRecyclesProcessTree(t *testing.T) {
	opts := fixtureOptions(t, "entry_tree.js")
	opts.ShutdownTimeout = 2 * time.Second
	inst := mustLaunch(t, opts)

	pidRe := regexp.MustCompile(`grandchild_pid=(\d+)`)
	var grandchild int
	waitFor(t, "孙进程 pid", func() bool {
		m := pidRe.FindStringSubmatch(inst.StderrTail())
		if m == nil {
			return false
		}
		pid, err := strconv.Atoi(m[1])
		if err != nil || pid <= 0 {
			return false
		}
		grandchild = pid
		return true
	})
	if !processAlive(grandchild) {
		t.Fatalf("孙进程 %d 在关闭前就已退出，测试无效", grandchild)
	}

	if err := inst.Shutdown(); err == nil {
		t.Fatal("期望关闭超时错误")
	}
	waitFor(t, "子孙进程全部退出", func() bool {
		return !processAlive(inst.PID) && !processAlive(grandchild)
	})
}

func TestStderrTailIsBoundedAndRedactsToken(t *testing.T) {
	opts := fixtureOptions(t, "entry_noisy.js")
	opts.StderrTailBytes = 2048
	inst := mustLaunch(t, opts)

	waitFor(t, "stderr 噪声", func() bool {
		return strings.Contains(inst.StderrTail(), "SPAM-END")
	})
	tail := inst.StderrTail()
	if len(tail) > opts.StderrTailBytes {
		t.Fatalf("stderr 尾部没有被限制: %d > %d", len(tail), opts.StderrTailBytes)
	}
	if strings.Contains(tail, inst.Token) {
		t.Fatalf("stderr 尾部泄露了 token: %q", tail)
	}
	if !strings.Contains(tail, "<token>") {
		t.Fatalf("stderr 尾部没有脱敏标记: %q", tail)
	}
	if strings.Contains(tail, "fixture noisy 日志行 0 ") {
		t.Fatalf("stderr 尾部保留了最早的行: %q", tail)
	}
	if err := inst.Shutdown(); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
}

func TestLaunchValidatesOptions(t *testing.T) {
	node := requireNode(t)
	base := fixtureOptions(t, "entry_ok.js")

	cases := map[string]Options{
		"missing entry":     {NodePath: node, EntryScript: filepath.Join(t.TempDir(), "nope.js"), InstallDir: base.InstallDir, DataRoot: base.DataRoot},
		"relative entry":    {NodePath: node, EntryScript: "testdata/entry_ok.js", InstallDir: base.InstallDir, DataRoot: base.DataRoot},
		"relative root":     {NodePath: node, EntryScript: base.EntryScript, InstallDir: base.InstallDir, DataRoot: "relative/root"},
		"empty root":        {NodePath: node, EntryScript: base.EntryScript, InstallDir: base.InstallDir},
		"missing installed": {NodePath: node, EntryScript: base.EntryScript, InstallDir: filepath.Join(t.TempDir(), "gone"), DataRoot: base.DataRoot},
	}
	for name, opts := range cases {
		t.Run(name, func(t *testing.T) {
			inst, err := Launch(launchContext(t), opts)
			if inst != nil {
				_ = inst.Close()
				t.Fatal("无效参数不应启动子进程")
			}
			herr := asHostError(t, err)
			if herr.Kind != KindOptions {
				t.Fatalf("kind = %s: %v", herr.Kind, err)
			}
			if herr.PID != 0 {
				t.Fatalf("参数错误不应带 pid: %d", herr.PID)
			}
		})
	}
}

func TestLaunchHonorsCanceledContext(t *testing.T) {
	opts := fixtureOptions(t, "entry_hang.js")
	opts.ReadyTimeout = 30 * time.Second
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(300 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	inst, err := Launch(ctx, opts)
	if inst != nil {
		_ = inst.Close()
		t.Fatal("canceled launch must not yield an instance")
	}
	herr := asHostError(t, err)
	if herr.Kind != KindTimeout {
		t.Fatalf("kind = %s: %v", herr.Kind, err)
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("取消没有及时生效，耗时 %s", elapsed)
	}
	if herr.PID <= 0 || processAlive(herr.PID) {
		t.Fatalf("取消后子进程仍存活: %d", herr.PID)
	}
}
