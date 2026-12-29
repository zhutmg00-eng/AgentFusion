//go:build windows

package prefs

import (
	"errors"
	"syscall"
)

// errorSharingViolation 是 Windows 的 ERROR_SHARING_VIOLATION；标准库 syscall 在
// Windows 上只导出了 ERROR_ACCESS_DENIED，这里补一个具名常量。
const errorSharingViolation syscall.Errno = 32

// retryableRenameError 报告 rename 失败是否值得小退避重试。
//
// Windows 上 os.Rename 走 MoveFileEx(REPLACE_EXISTING)：目标文件被另一个进程（杀毒、
// 搜索索引器、刚退出的读者）短暂打开，或者目标文件带只读属性，都会得到
// ERROR_ACCESS_DENIED / ERROR_SHARING_VIOLATION。这类冲突几十毫秒内通常自行消失。
func retryableRenameError(err error) bool {
	var errno syscall.Errno
	if !errors.As(err, &errno) {
		return false
	}
	return errno == syscall.ERROR_ACCESS_DENIED || errno == errorSharingViolation
}
