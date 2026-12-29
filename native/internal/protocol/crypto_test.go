package protocol

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestCryptoRequestFieldNames(t *testing.T) {
	req := CryptoRequest{
		Type: TypeCryptoRequest,
		ID:   7,
		Op:   CryptoOpEncrypt,
		Data: base64.StdEncoding.EncodeToString([]byte("凭据")),
	}
	line, err := EncodeLine(req, MaxInFrameBytes)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	if !strings.HasSuffix(string(line), "\n") {
		t.Fatalf("frame must be newline terminated: %q", line)
	}
	trimmed := strings.TrimSuffix(string(line), "\n")
	var raw map[string]any
	if err := json.Unmarshal([]byte(trimmed), &raw); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(raw) != 4 {
		t.Fatalf("unexpected field set: %v", raw)
	}
	for _, field := range []string{"type", "id", "op", "data"} {
		if _, ok := raw[field]; !ok {
			t.Fatalf("missing field %q in %s", field, trimmed)
		}
	}

	/* and the same line decodes back into the struct (Node -> host direction) */
	f, err := DecodeFrame([]byte(trimmed))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if f.Type != TypeCryptoRequest || !f.Known() {
		t.Fatalf("unexpected frame: %q known=%v", f.Type, f.Known())
	}
	if f.CryptoRequest == nil || *f.CryptoRequest != req {
		t.Fatalf("payload mismatch: %+v want %+v", f.CryptoRequest, req)
	}
	if f.Init != nil || f.Ready != nil || f.Stopped != nil || f.Fatal != nil || f.Shutdown != nil || f.CryptoResponse != nil {
		t.Fatal("only the crypto_request payload may be populated")
	}
}

func TestCryptoResponseShapes(t *testing.T) {
	ok := NewCryptoSuccess(3, []byte("cipher"))
	line, err := EncodeLine(ok, MaxInFrameBytes)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	want := `{"type":"crypto_response","id":3,"ok":true,"data":"` + base64.StdEncoding.EncodeToString([]byte("cipher")) + `"}`
	if got := strings.TrimSuffix(string(line), "\n"); got != want {
		t.Fatalf("success frame = %s, want %s", got, want)
	}

	/* a successful empty payload still carries the data field */
	empty := NewCryptoSuccess(4, nil)
	line, err = EncodeLine(empty, MaxInFrameBytes)
	if err != nil {
		t.Fatalf("encode empty: %v", err)
	}
	wantEmpty := `{"type":"crypto_response","id":4,"ok":true,"data":""}`
	if got := strings.TrimSuffix(string(line), "\n"); got != wantEmpty {
		t.Fatalf("empty success frame = %s, want %s", got, wantEmpty)
	}

	/* a failure carries only type/id/ok/error */
	for _, code := range []string{CryptoErrUnavailable, CryptoErrInvalid, CryptoErrFailed} {
		fail := NewCryptoFailure(5, code)
		line, err = EncodeLine(fail, MaxInFrameBytes)
		if err != nil {
			t.Fatalf("encode failure: %v", err)
		}
		wantFail := `{"type":"crypto_response","id":5,"ok":false,"error":"` + code + `"}`
		if got := strings.TrimSuffix(string(line), "\n"); got != wantFail {
			t.Fatalf("failure frame = %s, want %s", got, wantFail)
		}
		/* and it decodes into a response with no payload */
		f, err := DecodeFrame([]byte(strings.TrimSuffix(string(line), "\n")))
		if err != nil {
			t.Fatalf("decode: %v", err)
		}
		if f.CryptoResponse == nil || f.CryptoResponse.OK || f.CryptoResponse.Error != code {
			t.Fatalf("decoded response = %+v", f.CryptoResponse)
		}
		if f.CryptoResponse.Payload() != "" {
			t.Fatalf("failure must not carry data: %q", f.CryptoResponse.Payload())
		}
	}
}

func TestCryptoFramesTolerateUnknownFields(t *testing.T) {
	line := `{"type":"crypto_request","id":9,"op":"decrypt","data":"QUJD","extra":{"x":1},"future":"yes"}`
	f, err := DecodeFrame([]byte(line))
	if err != nil {
		t.Fatalf("unknown fields must be tolerated: %v", err)
	}
	if f.CryptoRequest == nil {
		t.Fatal("missing crypto_request payload")
	}
	if f.CryptoRequest.ID != 9 || f.CryptoRequest.Op != CryptoOpDecrypt || f.CryptoRequest.Data != "QUJD" {
		t.Fatalf("payload = %+v", f.CryptoRequest)
	}

	respLine := `{"type":"crypto_response","id":9,"ok":true,"data":"QUJD","future":"yes"}`
	rf, err := DecodeFrame([]byte(respLine))
	if err != nil {
		t.Fatalf("unknown fields must be tolerated: %v", err)
	}
	if rf.CryptoResponse == nil || !rf.CryptoResponse.OK || rf.CryptoResponse.Payload() != "QUJD" {
		t.Fatalf("payload = %+v", rf.CryptoResponse)
	}
}

func TestCryptoRequestValidate(t *testing.T) {
	good := CryptoRequest{Type: TypeCryptoRequest, ID: 1, Op: CryptoOpEncrypt, Data: "QUJD"}
	if err := good.Validate(); err != nil {
		t.Fatalf("valid request rejected: %v", err)
	}
	if err := (CryptoRequest{Type: TypeCryptoRequest, ID: 1, Op: CryptoOpDecrypt}).Validate(); err != nil {
		t.Fatalf("valid decrypt rejected: %v", err)
	}
	for _, bad := range []CryptoRequest{
		{Type: TypeCryptoRequest, ID: 0, Op: CryptoOpEncrypt},
		{Type: TypeCryptoRequest, ID: -3, Op: CryptoOpDecrypt},
		{Type: TypeCryptoRequest, ID: 1, Op: ""},
		{Type: TypeCryptoRequest, ID: 1, Op: "sign"},
		{Type: TypeCryptoRequest, ID: 1, Op: "ENCRYPT"},
	} {
		err := bad.Validate()
		if err == nil {
			t.Fatalf("request %+v must be rejected", bad)
		}
		if !errors.Is(err, ErrInvalidCryptoID) && !errors.Is(err, ErrInvalidCryptoOp) {
			t.Fatalf("unexpected error kind: %v", err)
		}
	}
}

func TestCryptoFramesRedactPayloadWhenFormatted(t *testing.T) {
	secret := "sk-test-secret-value"
	encoded := base64.StdEncoding.EncodeToString([]byte(secret))
	req := CryptoRequest{Type: TypeCryptoRequest, ID: 2, Op: CryptoOpEncrypt, Data: encoded}
	resp := NewCryptoSuccess(2, []byte(secret))
	fail := NewCryptoFailure(2, CryptoErrFailed)

	for _, s := range []string{
		req.String(), req.GoString(),
		resp.String(), resp.GoString(),
		fail.String(), fail.GoString(),
	} {
		if strings.Contains(s, secret) || strings.Contains(s, encoded) {
			t.Fatalf("formatted frame leaked the payload: %s", s)
		}
	}
	if !strings.Contains(req.String(), "redacted") {
		t.Fatalf("request description should note the redaction: %s", req.String())
	}
}

func TestCryptoFrameDecodeErrorsDoNotEchoPayload(t *testing.T) {
	secret := "sk-test-bad-type"
	encoded := base64.StdEncoding.EncodeToString([]byte(secret))
	/* `id` must be a number; the error must not echo the payload either. */
	line := `{"type":"crypto_request","id":"` + encoded + `","op":"encrypt","data":"` + encoded + `"}`
	_, err := DecodeFrame([]byte(line))
	if err == nil {
		t.Fatal("a non-numeric id must be a decode error")
	}
	if strings.Contains(err.Error(), encoded) || strings.Contains(err.Error(), secret) {
		t.Fatalf("decode error leaked the payload: %v", err)
	}
}
