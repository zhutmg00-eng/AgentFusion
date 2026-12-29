//go:build !windows

package prefs

// retryableRenameError 在 POSIX 上恒为 false：同目录 rename 是原子的，失败（跨设备、
// 权限、目标为目录）都不是等一会儿就会消失的情况，重试只会拖慢报错。
func retryableRenameError(err error) bool { return false }
