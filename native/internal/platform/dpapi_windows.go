//go:build windows

package platform

import (
	"fmt"
	"math"
	"unsafe"

	"golang.org/x/sys/windows"
)

// 当前用户 DPAPI（CryptProtectData / CryptUnprotectData）。
//
// 语义与 DESKTOP_PROTOCOL §8 对齐：
//   - 作用域是 CurrentUser（CRYPTPROTECT_LOCAL_MACHINE 不设），换用户后解密失败；
//   - CRYPTPROTECT_UI_FORBIDDEN：桌面进程没有可交互的提示窗口，绝不弹框；
//   - 不传自定义 entropy，Node 侧的旧密文与新密文格式不互相推断（MYGO_DESKTOP §3）；
//   - 输出字节由 DPAPI 分配的本地内存承载，必须用 LocalFree 释放，调用方拿到的是拷贝。

// Protect 用当前用户 DPAPI 加密 plain，返回不透明密文。
//
// 空明文是合法输入（往返后仍是空）：CryptProtectData 拒绝 0 字节输入
// （ERROR_INVALID_PARAMETER），所以载荷统一带一个格式标签字节（见 plaintextTagV1），
// 空明文加密的是那个标签本身。除此之外载荷就是原始明文，DPAPI 参数没有任何自定义
// entropy（DESKTOP_PROTOCOL §8）。
func Protect(plain []byte) ([]byte, error) {
	if len(plain) > math.MaxUint32-1 {
		return nil, fmt.Errorf("platform: 明文过大（%d 字节）", len(plain))
	}
	payload := make([]byte, 0, len(plain)+1)
	payload = append(payload, plaintextTagV1)
	payload = append(payload, plain...)
	in := windows.DataBlob{
		Size: uint32(len(payload)),
		Data: &payload[0],
	}
	var out windows.DataBlob
	if err := windows.CryptProtectData(
		&in,
		nil,
		nil,
		0,
		nil,
		windows.CRYPTPROTECT_UI_FORBIDDEN,
		&out,
	); err != nil {
		return nil, fmt.Errorf("platform: DPAPI 加密失败: %w", err)
	}
	return takeBlob(&out), nil
}

// Unprotect 用当前用户 DPAPI 解密 sealed（Protect 的输出）。
//
// 空输入、截断、篡改、换用户或非 DPAPI 数据都返回包装 ErrInvalidCiphertext 的错误，
// 不 panic；错误串里不含密文或明文。
func Unprotect(sealed []byte) ([]byte, error) {
	if len(sealed) == 0 {
		return nil, fmt.Errorf("%w: 密文为空", ErrInvalidCiphertext)
	}
	if len(sealed) > math.MaxUint32 {
		return nil, fmt.Errorf("%w: 密文过大（%d 字节）", ErrInvalidCiphertext, len(sealed))
	}
	// DPAPI blob 自带版本号与 provider GUID 头部，最小也有 0x30 字节上下。这里只用
	// “不足 16 字节”这种显然不可能的截断做快速失败，具体正确性交给 DPAPI 判定。
	if len(sealed) < minSealedBytes {
		return nil, fmt.Errorf("%w: 密文过短（%d 字节，疑似被截断）", ErrInvalidCiphertext, len(sealed))
	}
	in := windows.DataBlob{Size: uint32(len(sealed)), Data: &sealed[0]}
	var out windows.DataBlob
	if err := windows.CryptUnprotectData(
		&in,
		nil,
		nil,
		0,
		nil,
		windows.CRYPTPROTECT_UI_FORBIDDEN,
		&out,
	); err != nil {
		return nil, fmt.Errorf("%w: DPAPI 解密失败: %v", ErrInvalidCiphertext, err)
	}
	payload := takeBlob(&out)
	// 带标签的载荷是当前格式；不带标签的视为直接 CryptProtectData 出来的旧格式密文，
	// 原样返回（内容本身已由 DPAPI 校验过，不会是被伪造的字节）。
	if len(payload) > 0 && payload[0] == plaintextTagV1 {
		return payload[1:], nil
	}
	return payload, nil
}

const (
	// minSealedBytes 是任何真实 DPAPI blob 都超过的保守下界。
	minSealedBytes = 16
	// plaintextTagV1 是 DPAPI 明文载荷的格式标签（版本 1）。它让空明文也能往返，并给
	// 未来的载荷格式变化留出区分位；明文本身在标签之后逐字节不变。
	plaintextTagV1 byte = 0x01
)

// takeBlob 把 DPAPI 写出的本地内存拷贝成 Go 切片并用 LocalFree 释放原内存。
// 空结果返回非 nil 的空切片，方便调用方区分“解出来是空”和“没解出来”。
func takeBlob(b *windows.DataBlob) []byte {
	if b.Data == nil || b.Size == 0 {
		if b.Data != nil {
			_, _ = windows.LocalFree(windows.Handle(unsafe.Pointer(b.Data)))
			b.Data = nil
			b.Size = 0
		}
		return []byte{}
	}
	defer func() {
		_, _ = windows.LocalFree(windows.Handle(unsafe.Pointer(b.Data)))
		b.Data = nil
		b.Size = 0
	}()
	out := make([]byte, b.Size)
	copy(out, unsafe.Slice(b.Data, int(b.Size)))
	return out
}
