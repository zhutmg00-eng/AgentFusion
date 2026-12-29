//go:build !windows

package platform

import (
	"errors"
	"testing"
)

// TestStubsReportUnsupported 在非 Windows 平台上确认两个能力都退化为 ErrUnsupported，
// 调用方因此可以用同一条代码路径处理“加密不可用”和“不锁数据根”。
func TestStubsReportUnsupported(t *testing.T) {
	t.Parallel()

	if sealed, err := Protect([]byte("sk-test")); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Protect 应返回 ErrUnsupported，得到 %q / %v", string(sealed), err)
	} else if sealed != nil {
		t.Fatalf("Protect 失败时应返回 nil 密文，得到 %q", string(sealed))
	}
	if plain, err := Unprotect([]byte("whatever")); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Unprotect 应返回 ErrUnsupported，得到 %q / %v", string(plain), err)
	}
	lock, err := AcquireDataRootLock(t.TempDir())
	if !errors.Is(err, ErrUnsupported) {
		t.Fatalf("AcquireDataRootLock 应返回 ErrUnsupported，得到 %v", err)
	}
	if lock != nil {
		t.Fatalf("AcquireDataRootLock 失败时应返回 nil 锁，得到 %v", lock)
	}
	var nilLock *DataRootLock
	if err := nilLock.Release(); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("stub Release 应返回 ErrUnsupported，得到 %v", err)
	}
}

// TestLockFilePath 与平台无关：锁文件名固定为 .agentfusion.lock。
func TestLockFilePath(t *testing.T) {
	t.Parallel()

	if LockFileName != ".agentfusion.lock" {
		t.Fatalf("LockFileName = %q", LockFileName)
	}
	got := LockFilePath("/tmp/data-root")
	if got != "/tmp/data-root/.agentfusion.lock" {
		t.Fatalf("LockFilePath = %q", got)
	}
}
