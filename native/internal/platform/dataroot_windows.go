//go:build windows

package platform

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"golang.org/x/sys/windows"
)

// DataRootLock 是数据根上的 OS 排他锁（MYGO_DESKTOP §3.2）。
//
// 锁由 Windows 字节范围锁（LockFileEx，独占 + 立即失败）实现，覆盖
// <dataRoot>/.agentfusion.lock 的第 0 个字节。进程崩溃时操作系统随句柄回收释放锁，
// 因此残留的锁文件不会阻塞下次启动：判断是否被占用看的是锁本身，不是文件是否存在。
//
// 锁文件内容只是诊断信息（pid + 获取时间），不参与判定，也不写任何敏感内容。锁文件
// 在 Release 后保留（删除会引入“刚删就被人抢先锁上”的竞态）。
//
// 同一个 DataRootLock 只能由一个 goroutine 使用；Release 幂等，可从任意 goroutine 调用。
type DataRootLock struct {
	mu       sync.Mutex
	file     *os.File
	path     string
	released bool
}

// AcquireDataRootLock 在 dataRoot 上取得排他锁，失败（已被占用）时返回包装
// ErrDataRootLocked 的错误。
//
// 步骤：MkdirAll(dataRoot, 0o755) → 打开/创建 <dataRoot>/.agentfusion.lock →
// LockFileEx 独占且非阻塞 → 截断并写入含 pid 与时间的诊断 JSON → 持有句柄直到 Release。
func AcquireDataRootLock(dataRoot string) (*DataRootLock, error) {
	if dataRoot == "" {
		return nil, errors.New("platform: 数据根路径为空")
	}
	if err := os.MkdirAll(dataRoot, 0o755); err != nil {
		return nil, fmt.Errorf("platform: 创建数据根 %s 失败: %w", dataRoot, err)
	}
	path := LockFilePath(dataRoot)
	// 读写打开：独占字节范围锁要求句柄带 GENERIC_READ 或 GENERIC_WRITE。
	// os.OpenFile 在 Windows 上带 FILE_SHARE_READ|WRITE|DELETE，别的进程仍能打开同一文件
	// 尝试加锁，从而得到“已被占用”而不是“文件被占用”的错误。
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, fmt.Errorf("platform: 打开锁文件 %s 失败: %w", path, err)
	}
	overlapped := lockOverlapped()
	if err := windows.LockFileEx(
		windows.Handle(file.Fd()),
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY,
		0,
		1, // 锁 1 个字节即可
		0,
		&overlapped,
	); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("%w: %s: %v", ErrDataRootLocked, path, err)
	}
	if err := writeLockDiagnostics(file); err != nil {
		// 拿不到诊断信息说明数据根不可写（磁盘满、只读），按失败处理并先放锁。
		ov := lockOverlapped()
		_ = windows.UnlockFileEx(windows.Handle(file.Fd()), 0, 1, 0, &ov)
		_ = file.Close()
		return nil, fmt.Errorf("platform: 写入锁诊断信息失败: %w", err)
	}
	return &DataRootLock{file: file, path: path}, nil
}

// lockByteOffset 是持锁字节在文件里的位置。刻意不锁第 0 个字节：Windows 的字节范围
// 锁会挡住其他句柄对同一区间的读写，而锁文件同一位置要放诊断 JSON，锁在 0 就没人读得到
// 它了。诊断内容只有几十字节，1 GiB 处既不和内容重叠也不占磁盘（锁可以超出文件末尾）。
const lockByteOffset uint32 = 1 << 30

// lockOverlapped 返回定位到 lockByteOffset 的 OVERLAPPED：LockFileEx/UnlockFileEx 的
// 起锁定偏移放在 OVERLAPPED 里，LockFileEx 的第三个参数是必须为 0 的保留字段。
func lockOverlapped() windows.Overlapped {
	return windows.Overlapped{Offset: lockByteOffset}
}

// lockDiagnostics 是锁文件的诊断内容，刻意只放 pid 与时间（不含路径、用户名、令牌）。
type lockDiagnostics struct {
	PID        int    `json:"pid"`
	AcquiredAt string `json:"acquiredAt"`
}

// writeLockDiagnostics 截断锁文件并写入一行诊断 JSON。必须在持有锁之后调用。
func writeLockDiagnostics(file *os.File) error {
	payload, err := json.Marshal(lockDiagnostics{
		PID:        os.Getpid(),
		AcquiredAt: time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		return err
	}
	if err := file.Truncate(0); err != nil {
		return err
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if _, err := file.Write(append(payload, '\n')); err != nil {
		return err
	}
	// 诊断内容只用于事后排查，Sync 失败不算拿锁失败，留给下一次截断覆盖。
	return nil
}

// Release 解锁并关闭句柄。幂等：重复调用（含并发调用）安全，第一次之后的调用是空操作。
func (l *DataRootLock) Release() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.released {
		return nil
	}
	l.released = true
	file := l.file
	l.file = nil
	if file == nil {
		return nil
	}
	overlapped := lockOverlapped()
	unlockErr := windows.UnlockFileEx(windows.Handle(file.Fd()), 0, 1, 0, &overlapped)
	closeErr := file.Close()
	if unlockErr != nil {
		return fmt.Errorf("platform: 解除数据根锁 %s 失败: %w", l.path, unlockErr)
	}
	if closeErr != nil {
		return fmt.Errorf("platform: 关闭数据根锁文件 %s 失败: %w", l.path, closeErr)
	}
	return nil
}
