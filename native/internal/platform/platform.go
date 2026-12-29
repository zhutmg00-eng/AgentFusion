// Package platform 收纳 AgentFusion 原生桌面依赖的操作系统能力：当前用户 DPAPI
// 加解密（MYGO_DESKTOP §3「凭据与升级」、DESKTOP_PROTOCOL §8）与数据根排他锁
// （MYGO_DESKTOP §3.2「互斥」）。
//
// 真实实现只在 Windows（`golang.org/x/sys/windows`，见 DEV_CONVENTIONS §2.2 的
// 唯一 Win32 依赖面）；其他平台是返回 ErrUnsupported 的 stub，调用方因此只需一条代码
// 路径就能处理“能力不可用”的降级：凭据仅本次有效（禁止明文落盘）、数据根不锁。
//
// 这两个能力都不缓存、不落日志：明文与密文只在调用期间存在于内存里。
package platform

import (
	"errors"
	"path/filepath"
)

// LockFileName 是数据根排他锁的文件名，位于数据根目录下。
const LockFileName = ".agentfusion.lock"

// 平台层的哨兵错误。调用方用 errors.Is 判定，绝不比较错误字符串。
var (
	// ErrUnsupported 表示该能力在当前平台没有实现（非 Windows 的 stub 返回）。
	ErrUnsupported = errors.New("platform: 该能力只在 Windows 上可用")
	// ErrDataRootLocked 表示数据根已被另一个进程（或同一进程的另一个句柄）排他锁定。
	ErrDataRootLocked = errors.New("platform: 数据根已被其他 AgentFusion 进程锁定")
	// ErrInvalidCiphertext 表示传入的密文为空、被截断、被篡改或不是当前用户的 DPAPI 数据。
	ErrInvalidCiphertext = errors.New("platform: 密文无效")
)

// LockFilePath 返回数据根锁文件的绝对或原样路径（不解析符号链接：锁键就是调用方给出的
// 规范化的数据根，见 MYGO_DESKTOP §3.2）。
func LockFilePath(dataRoot string) string {
	return filepath.Join(dataRoot, LockFileName)
}
