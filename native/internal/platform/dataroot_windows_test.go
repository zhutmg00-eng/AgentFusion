//go:build windows

package platform

import (
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func TestAcquireDataRootLock(t *testing.T) {
	t.Parallel()

	root := t.TempDir()

	first, err := AcquireDataRootLock(root)
	if err != nil {
		t.Fatalf("第一次 AcquireDataRootLock 失败: %v", err)
	}
	t.Cleanup(func() { _ = first.Release() })

	lockPath := LockFilePath(root)
	if _, err := os.Stat(lockPath); err != nil {
		t.Fatalf("锁文件 %s 不存在: %v", lockPath, err)
	}

	// 同一个进程、另一个句柄也必须被拒绝：字节范围锁属于进程，第二个句柄拿不到。
	second, err := AcquireDataRootLock(root)
	if err == nil {
		_ = second.Release()
		t.Fatal("第二个句柄在第一次未释放时也拿到了锁")
	}
	if !errors.Is(err, ErrDataRootLocked) {
		t.Fatalf("第二个句柄的错误没有包装 ErrDataRootLocked: %v", err)
	}

	raw, err := os.ReadFile(lockPath)
	if err != nil {
		t.Fatalf("读取锁文件失败: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("锁文件不是合法 JSON（%q）: %v", string(raw), err)
	}
	pid, ok := payload["pid"].(float64)
	if !ok {
		t.Fatalf("锁文件缺少 pid: %s", string(raw))
	}
	if int(pid) != os.Getpid() {
		t.Fatalf("锁文件 pid = %d，期望 %d", int(pid), os.Getpid())
	}
	if _, ok := payload["acquiredAt"].(string); !ok {
		t.Fatalf("锁文件缺少 acquiredAt: %s", string(raw))
	}
	if extra := len(payload); extra != 2 {
		t.Fatalf("锁文件只应包含 pid 与 acquiredAt，实际字段: %s", string(raw))
	}
	if !strings.Contains(string(raw), strconv.Itoa(os.Getpid())) {
		t.Fatalf("锁文件内容不含 pid: %s", string(raw))
	}

	// Release 幂等。
	if err := first.Release(); err != nil {
		t.Fatalf("第一次 Release 失败: %v", err)
	}
	if err := first.Release(); err != nil {
		t.Fatalf("第二次 Release 应幂等，得到: %v", err)
	}
	if err := first.Release(); err != nil {
		t.Fatalf("第三次 Release 应幂等，得到: %v", err)
	}

	// 释放后可以重新拿锁：说明锁确实跟着句柄释放了，而不是留在文件上。
	third, err := AcquireDataRootLock(root)
	if err != nil {
		t.Fatalf("Release 后重新 Acquire 失败: %v", err)
	}
	if err := third.Release(); err != nil {
		t.Fatalf("第三次 Release 失败: %v", err)
	}
}

func TestAcquireDataRootLockCreatesDataRoot(t *testing.T) {
	t.Parallel()

	root := t.TempDir() + string(os.PathSeparator) + "nested" + string(os.PathSeparator) + "data-root"
	lock, err := AcquireDataRootLock(root)
	if err != nil {
		t.Fatalf("在尚不存在的数据根上 Acquire 失败: %v", err)
	}
	defer func() {
		if err := lock.Release(); err != nil {
			t.Errorf("Release 失败: %v", err)
		}
	}()
	info, err := os.Stat(root)
	if err != nil {
		t.Fatalf("数据根没有被创建: %v", err)
	}
	if !info.IsDir() {
		t.Fatalf("%s 不是目录", root)
	}
}

func TestAcquireDataRootLockRejectsEmptyPath(t *testing.T) {
	t.Parallel()

	lock, err := AcquireDataRootLock("")
	if err == nil {
		_ = lock.Release()
		t.Fatal("空数据根应当报错")
	}
	if errors.Is(err, ErrDataRootLocked) {
		t.Fatalf("空数据根不该报 ErrDataRootLocked: %v", err)
	}
}

// TestReleaseConcurrent 确认多个 goroutine 同时 Release 也安全（幂等由互斥量 + 一次性标志保证）。
func TestReleaseConcurrent(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	lock, err := AcquireDataRootLock(root)
	if err != nil {
		t.Fatalf("AcquireDataRootLock 失败: %v", err)
	}
	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = lock.Release()
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("第 %d 个并发 Release 返回错误: %v", i, err)
		}
	}

	// 释放后必须能重新拿锁：并发 Release 不能把锁留在一个半释放状态。
	again, err := AcquireDataRootLock(root)
	if err != nil {
		t.Fatalf("并发 Release 后重新 Acquire 失败: %v", err)
	}
	if err := again.Release(); err != nil {
		t.Fatalf("Release 失败: %v", err)
	}
}

func TestReleaseOnNilLock(t *testing.T) {
	t.Parallel()

	var lock *DataRootLock
	if err := lock.Release(); err != nil {
		t.Fatalf("nil 锁 Release 应是空操作，得到: %v", err)
	}
}

// TestAcquireDataRootLockLeavesDiagnosticsOnly 确认锁文件被截断重写：第二次拿锁不会
// 把上一次的诊断内容堆在文件尾部。
func TestAcquireDataRootLockLeavesDiagnosticsOnly(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	lockPath := LockFilePath(root)
	if err := os.WriteFile(lockPath, []byte(strings.Repeat("stale ", 512)), 0o644); err != nil {
		t.Fatalf("预置锁文件失败: %v", err)
	}
	lock, err := AcquireDataRootLock(root)
	if err != nil {
		t.Fatalf("AcquireDataRootLock 失败: %v", err)
	}
	defer func() {
		if err := lock.Release(); err != nil {
			t.Errorf("Release 失败: %v", err)
		}
	}()
	raw, err := os.ReadFile(lockPath)
	if err != nil {
		t.Fatalf("读取锁文件失败: %v", err)
	}
	if strings.Contains(string(raw), "stale") {
		t.Fatalf("拿锁后没有截断锁文件: %q", string(raw))
	}
	if got := len(raw); got > 128 {
		t.Fatalf("锁文件过大（%d 字节）: %q", got, string(raw))
	}
	if !strings.Contains(string(raw), strconv.Itoa(os.Getpid())) {
		t.Fatalf("锁文件内容不含 pid: %s", string(raw))
	}
}
