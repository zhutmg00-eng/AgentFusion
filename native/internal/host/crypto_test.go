package host

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"agentfusion/native/internal/protocol"
)

/* --------------------------------------------------------------- fake backends */

// reverseCrypto is the host stand-in for DPAPI: it reverses the bytes, which is
// trivially invertible and lets the tests prove the plaintext really travelled
// through Protect/Unprotect.
type reverseCrypto struct {
	protectCalls   int
	unprotectCalls int
}

func reverseBytes(in []byte) []byte {
	out := make([]byte, len(in))
	for i, b := range in {
		out[len(in)-1-i] = b
	}
	return out
}

func (c *reverseCrypto) Protect(plaintext []byte) ([]byte, error) {
	c.protectCalls++
	if len(plaintext) == 0 {
		return nil, errors.New("fake: empty plaintext")
	}
	return append([]byte("fake:"), reverseBytes(plaintext)...), nil
}

func (c *reverseCrypto) Unprotect(ciphertext []byte) ([]byte, error) {
	c.unprotectCalls++
	if !strings.HasPrefix(string(ciphertext), "fake:") {
		return nil, errors.New("fake: not our ciphertext")
	}
	return reverseBytes([]byte(ciphertext[len("fake:"):])), nil
}

// unsupportedCrypto reports that the machine cannot protect anything.
type unsupportedCrypto struct{}

func (unsupportedCrypto) Protect([]byte) ([]byte, error) {
	return nil, fmt.Errorf("dpapi: %w", ErrCryptoUnsupported)
}

func (unsupportedCrypto) Unprotect([]byte) ([]byte, error) {
	return nil, fmt.Errorf("dpapi: %w", ErrCryptoUnsupported)
}

// failingCrypto fails every call with a non-sentinel error.
type failingCrypto struct{}

func (failingCrypto) Protect([]byte) ([]byte, error)   { return nil, errors.New("dpapi: 未知错误") }
func (failingCrypto) Unprotect([]byte) ([]byte, error) { return nil, errors.New("dpapi: 未知错误") }

/* -------------------------------------------------------------------- helpers */

// runCryptoScript launches the crypto fixture with the given backend, waits for
// the fixture to finish its script and returns the responses keyed by id.
func runCryptoScript(t *testing.T, crypto Crypto) (map[int]protocol.CryptoResponse, *Instance) {
	t.Helper()
	opts := fixtureOptions(t, "entry_crypto.js")
	opts.Crypto = crypto
	inst := mustLaunch(t, opts)

	waitFor(t, "crypto 脚本完成", func() bool {
		return strings.Contains(inst.StderrTail(), "CRYPTO_DONE")
	})

	out := map[int]protocol.CryptoResponse{}
	for _, line := range strings.Split(inst.StderrTail(), "\n") {
		idx := strings.Index(line, "CRYPTO_RESPONSE ")
		if idx < 0 {
			continue
		}
		var resp protocol.CryptoResponse
		if err := json.Unmarshal([]byte(line[idx+len("CRYPTO_RESPONSE "):]), &resp); err != nil {
			t.Fatalf("响应帧不是合法 JSON: %v (%s)", err, line)
		}
		if _, dup := out[resp.ID]; dup {
			t.Fatalf("响应 id %d 重复", resp.ID)
		}
		if resp.Type != protocol.TypeCryptoResponse {
			t.Fatalf("响应 type = %q", resp.Type)
		}
		out[resp.ID] = resp
	}
	if len(out) != 9 {
		t.Fatalf("期望 9 个响应 (id 0..8)，得到 %d 个: %+v", len(out), out)
	}
	return out, inst
}

func expectFailure(t *testing.T, got protocol.CryptoResponse, code string) {
	t.Helper()
	if got.OK {
		t.Fatalf("id %d: 期望失败 %q，得到 ok:true data=%q", got.ID, code, got.Payload())
	}
	if got.Error != code {
		t.Fatalf("id %d: error = %q, want %q", got.ID, got.Error, code)
	}
	if got.Payload() != "" {
		t.Fatalf("id %d: 失败响应不应带 data", got.ID)
	}
}

/* ---------------------------------------------------------------------- tests */

func TestCryptoRoundTripThroughHost(t *testing.T) {
	backend := &reverseCrypto{}
	responses, inst := runCryptoScript(t, backend)

	/* encrypt: base64(plaintext) -> Protect -> base64(ciphertext) */
	enc, ok := responses[1]
	if !ok || !enc.OK {
		t.Fatalf("id 1 (encrypt) 应成功: %+v", enc)
	}
	cipher, err := base64.StdEncoding.DecodeString(enc.Payload())
	if err != nil {
		t.Fatalf("id 1 data 不是 base64: %v", err)
	}
	if want := "fake:" + string(reverseBytes([]byte("agentfusion-凭据-roundtrip"))); string(cipher) != want {
		t.Fatalf("密文 = %q, want %q", cipher, want)
	}

	/* decrypt: the fixture fed that ciphertext straight back */
	dec, ok := responses[2]
	if !ok || !dec.OK {
		t.Fatalf("id 2 (decrypt) 应成功: %+v", dec)
	}
	plain, err := base64.StdEncoding.DecodeString(dec.Payload())
	if err != nil {
		t.Fatalf("id 2 data 不是 base64: %v", err)
	}
	if string(plain) != "agentfusion-凭据-roundtrip" {
		t.Fatalf("往返后明文 = %q", plain)
	}
	/* four encrypts (ids 1, 3, 4, 5) and one decrypt (id 2) reached the backend */
	if backend.protectCalls != 4 || backend.unprotectCalls != 1 {
		t.Fatalf("Protect/Unprotect 调用次数异常: %d/%d", backend.protectCalls, backend.unprotectCalls)
	}

	/* the concurrent batch (ids 3, 4, 5) all answered with their own payload */
	for _, want := range []struct {
		id   int
		text string
	}{{3, "concurrent-3"}, {4, "concurrent-4"}, {5, "concurrent-5"}} {
		got, present := responses[want.id]
		if !present || !got.OK {
			t.Fatalf("id %d 应成功: %+v", want.id, got)
		}
		payload, err := base64.StdEncoding.DecodeString(got.Payload())
		if err != nil {
			t.Fatalf("id %d data 不是 base64: %v", want.id, err)
		}
		wantRaw := "fake:" + string(reverseBytes([]byte(want.text)))
		if string(payload) != wantRaw {
			t.Fatalf("id %d 密文 = %q, want %q", want.id, payload, wantRaw)
		}
	}

	/* the host still shuts down cleanly with the bridge in use */
	if err := inst.Shutdown(); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	if processAlive(inst.PID) {
		t.Fatalf("子进程 %d 仍在运行", inst.PID)
	}
}

func TestCryptoInvalidRequestsNeverReachTheBackend(t *testing.T) {
	backend := &reverseCrypto{}
	responses, _ := runCryptoScript(t, backend)

	/* 6: invalid base64, 7: one byte over 64 KiB, 8: unknown op, 0: non-positive id */
	for _, id := range []int{0, 6, 7, 8} {
		expectFailure(t, responses[id], protocol.CryptoErrInvalid)
	}
	/* only the 5 valid requests (1, 2, 3, 4, 5) reached the backend */
	if backend.protectCalls+backend.unprotectCalls != 5 {
		t.Fatalf("非法请求不应到达后端: protect=%d unprotect=%d", backend.protectCalls, backend.unprotectCalls)
	}
}

func TestCryptoWithoutBackendAnswersUnavailable(t *testing.T) {
	responses, _ := runCryptoScript(t, nil)

	for _, id := range []int{1, 2, 3, 4, 5} {
		expectFailure(t, responses[id], protocol.CryptoErrUnavailable)
	}
	/* validation still wins over the missing capability */
	for _, id := range []int{0, 6, 7, 8} {
		expectFailure(t, responses[id], protocol.CryptoErrInvalid)
	}
}

func TestCryptoUnsupportedBackendAnswersUnavailable(t *testing.T) {
	responses, _ := runCryptoScript(t, unsupportedCrypto{})

	for _, id := range []int{1, 2, 3, 4, 5} {
		expectFailure(t, responses[id], protocol.CryptoErrUnavailable)
	}
}

func TestCryptoFailingBackendAnswersFailed(t *testing.T) {
	responses, _ := runCryptoScript(t, failingCrypto{})

	for _, id := range []int{1, 2, 3, 4, 5} {
		expectFailure(t, responses[id], protocol.CryptoErrFailed)
	}
}

func TestCryptoResponseNeverLeaksPayloadIntoStderr(t *testing.T) {
	responses, inst := runCryptoScript(t, &reverseCrypto{})
	enc, ok := responses[1]
	if !ok || !enc.OK {
		t.Fatalf("id 1 应成功: %+v", enc)
	}
	tail := inst.StderrTail()
	/* the fixture itself printed the responses; the host must not add any echo */
	for _, line := range strings.Split(tail, "\n") {
		if strings.Contains(line, "crypto_response") && !strings.Contains(line, "CRYPTO_RESPONSE") {
			t.Fatalf("host 日志里出现了响应内容: %s", line)
		}
		if strings.Contains(line, enc.Payload()) && !strings.Contains(line, "CRYPTO_RESPONSE") {
			t.Fatalf("host 日志里出现了密文: %s", line)
		}
	}
	/* and the token is still redacted */
	if strings.Contains(tail, inst.Token) {
		t.Fatal("stderr 尾部泄露了 token")
	}
}

func TestCryptoRequestValidationIsIndependentOfTheBackend(t *testing.T) {
	/* the request-level checks live in protocol; the host maps them to invalid */
	if err := (protocol.CryptoRequest{Type: protocol.TypeCryptoRequest, ID: 0, Op: protocol.CryptoOpEncrypt}).Validate(); err == nil {
		t.Fatal("id 0 must not validate")
	}
	if err := (protocol.CryptoRequest{Type: protocol.TypeCryptoRequest, ID: 1, Op: "sign"}).Validate(); err == nil {
		t.Fatal("unknown op must not validate")
	}
}
