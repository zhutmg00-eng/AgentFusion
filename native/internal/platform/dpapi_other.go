//go:build !windows

package platform

// Protect 在非 Windows 平台没有实现（DPAPI 是 Windows 独有的当前用户密钥保护），
// 一律返回 ErrUnsupported，让调用方按“加密不可用 → 仅本次有效”降级（DESKTOP_PROTOCOL §8）。
func Protect(plain []byte) ([]byte, error) { return nil, ErrUnsupported }

// Unprotect 在非 Windows 平台没有实现，一律返回 ErrUnsupported。
func Unprotect(sealed []byte) ([]byte, error) { return nil, ErrUnsupported }
