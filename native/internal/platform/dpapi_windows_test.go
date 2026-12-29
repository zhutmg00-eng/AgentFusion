//go:build windows

package platform

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestProtectUnprotectRoundTrip(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("AgentFusion 凭据测试 sk-0123456789abcdef ", 210) // ~8 KB
	if len(long) < 8*1024 {
		t.Fatalf("长样本只有 %d 字节", len(long))
	}
	cases := []struct {
		name  string
		plain string
	}{
		{name: "空串", plain: ""},
		{name: "ASCII", plain: "sk-test-credential"},
		{name: "中文", plain: "中文密文往返：模型网关密钥与令牌"},
		{name: "长文本", plain: long},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sealed, err := Protect([]byte(tc.plain))
			if err != nil {
				t.Fatalf("Protect(%d 字节) 失败: %v", len(tc.plain), err)
			}
			if len(sealed) == 0 {
				t.Fatal("Protect 返回空密文")
			}
			if bytes.Contains(sealed, []byte("sk-test-credential")) {
				t.Fatal("密文里出现了明文")
			}
			got, err := Unprotect(sealed)
			if err != nil {
				t.Fatalf("Unprotect 失败: %v", err)
			}
			if string(got) != tc.plain {
				t.Fatalf("往返不一致: 期望 %d 字节，得到 %d 字节", len(tc.plain), len(got))
			}
		})
	}
}

func TestUnprotectRejectsTampered(t *testing.T) {
	t.Parallel()

	sealed, err := Protect([]byte("sk-tamper-target"))
	if err != nil {
		t.Fatalf("Protect 失败: %v", err)
	}
	for _, offset := range []int{0, len(sealed) / 3, len(sealed) / 2, len(sealed) - 1} {
		tampered := append([]byte(nil), sealed...)
		tampered[offset] ^= 0x01
		if _, err := Unprotect(tampered); err == nil {
			t.Fatalf("篡改第 %d 字节后仍解密成功", offset)
		} else if !errors.Is(err, ErrInvalidCiphertext) {
			t.Fatalf("篡改第 %d 字节的错误没有包装 ErrInvalidCiphertext: %v", offset, err)
		}
	}
}

func TestUnprotectRejectsEmptyAndTruncated(t *testing.T) {
	t.Parallel()

	if _, err := Unprotect(nil); !errors.Is(err, ErrInvalidCiphertext) {
		t.Fatalf("空密文应报 ErrInvalidCiphertext，得到: %v", err)
	}
	if _, err := Unprotect([]byte{}); !errors.Is(err, ErrInvalidCiphertext) {
		t.Fatalf("空切片应报 ErrInvalidCiphertext，得到: %v", err)
	}
	sealed, err := Protect([]byte("sk-truncate-target"))
	if err != nil {
		t.Fatalf("Protect 失败: %v", err)
	}
	for _, cut := range []int{1, 8, len(sealed) / 2, len(sealed) - 1} {
		if _, err := Unprotect(sealed[:cut]); err == nil {
			t.Fatalf("截断到 %d 字节后仍解密成功", cut)
		} else if !errors.Is(err, ErrInvalidCiphertext) {
			t.Fatalf("截断到 %d 字节的错误没有包装 ErrInvalidCiphertext: %v", cut, err)
		}
	}
}

func TestUnprotectRejectsForeignData(t *testing.T) {
	t.Parallel()

	// 非 DPAPI 数据（长度也够）必须失败，而不是被当成密文解开。
	junk := bytes.Repeat([]byte{0x41}, 64)
	if _, err := Unprotect(junk); !errors.Is(err, ErrInvalidCiphertext) {
		t.Fatalf("非 DPAPI 数据应报 ErrInvalidCiphertext，得到: %v", err)
	}
}
