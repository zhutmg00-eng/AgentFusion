// Package protocol implements the v1 control protocol shared between the Go
// host and the bundled Node service. docs/DESKTOP_PROTOCOL.md is the single
// contract; this package only carries frame shapes, size limits, token rules
// and the NDJSON line codec.
//
// The host writes at most MaxInFrameBytes per line on stdin and accepts at most
// MaxOutFrameBytes per line on stdout. Unknown frame types are decoded into a
// Frame that only carries Type and Raw, so the upper layer can ignore them
// (forward compatibility, DESKTOP_PROTOCOL.md §2).
package protocol

import (
	"encoding/base64"
	"fmt"
	"regexp"
)

const (
	// Version is the only protocol version accepted in this build.
	Version = 1

	// MaxInFrameBytes is the maximum size of one host -> Node frame (stdin).
	MaxInFrameBytes = 64 * 1024

	// MaxOutFrameBytes is the maximum size of one Node -> host frame (stdout).
	MaxOutFrameBytes = 1 * 1024 * 1024
)

// Control frame types.
const (
	TypeInit           = "init"
	TypeShutdown       = "shutdown"
	TypeReady          = "ready"
	TypeStopped        = "stopped"
	TypeFatal          = "fatal"
	TypeCryptoRequest  = "crypto_request"  // Node -> host: protect/unprotect a credential
	TypeCryptoResponse = "crypto_response" // host -> Node: the answer to one request
	GoModelTransport   = "go-v1"
	TypeModelRequest   = "model_request"
	TypeModelPull      = "model_pull"
	TypeModelCancel    = "model_cancel"
	TypeModelEvent     = "model_event"
)

// Credential bridge operations (DESKTOP_PROTOCOL.md §8).
const (
	CryptoOpEncrypt = "encrypt"
	CryptoOpDecrypt = "decrypt"
)

// Credential bridge error codes (DESKTOP_PROTOCOL.md §8).
const (
	// CryptoErrUnavailable means the host offers no protection capability.
	CryptoErrUnavailable = "unavailable"
	// CryptoErrInvalid means the request itself was malformed.
	CryptoErrInvalid = "invalid"
	// CryptoErrFailed means the protection backend failed.
	CryptoErrFailed = "failed"
)

// MaxCryptoDataBytes caps the decoded `data` payload of a crypto frame
// (DESKTOP_PROTOCOL.md §8.2).
const MaxCryptoDataBytes = 64 * 1024

// Machine readable fatal codes (DESKTOP_PROTOCOL.md §2).
const (
	FatalBadArgs         = "bad_args"
	FatalBadInit         = "bad_init"
	FatalProtocolError   = "protocol_error"
	FatalBootstrapFailed = "bootstrap_failed"
	FatalListenFailed    = "listen_failed"
	FatalInternalError   = "internal_error"
)

// TokenPattern is the exact rule from the contract.
const TokenPattern = `^[0-9a-f]{64}$`

var tokenRe = regexp.MustCompile(TokenPattern)

// ValidToken reports whether s is a 64 character lowercase hex token.
func ValidToken(s string) bool { return tokenRe.MatchString(s) }

// Init is the first frame the host writes to the child.
type Init struct {
	Type           string `json:"type"`
	Protocol       int    `json:"protocol"`
	Token          string `json:"token"`
	ModelTransport string `json:"modelTransport,omitempty"`
}

// Shutdown asks the service to close cleanly. It is idempotent.
type Shutdown struct {
	Type string `json:"type"`
}

// Ready is sent once the service listens on 127.0.0.1 and the auth gate is up.
type Ready struct {
	Type           string `json:"type"`
	Protocol       int    `json:"protocol"`
	Port           int    `json:"port"`
	InstanceID     string `json:"instanceId"`
	Version        string `json:"version"`
	PID            int    `json:"pid"`
	ModelTransport string `json:"modelTransport,omitempty"`
}

// Stopped is the terminal frame after a clean shutdown, followed by exit 0.
type Stopped struct {
	Type string `json:"type"`
	Code int    `json:"code"`
}

// Fatal is the terminal frame of a failed start (or an uncaught error).
type Fatal struct {
	Type    string `json:"type"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// CryptoRequest asks the host to protect (encrypt) or unprotect (decrypt) one
// credential with the current user's key. It is sent by the Node side after
// `ready` and answered with exactly one CryptoResponse (DESKTOP_PROTOCOL.md §8).
//
// Data is standard, padded base64 whose decoded form is at most
// MaxCryptoDataBytes. Both Data and the plaintext it carries are sensitive and
// must never reach a log, an error string or telemetry.
type CryptoRequest struct {
	Type string `json:"type"`
	ID   int    `json:"id"`
	Op   string `json:"op"`
	Data string `json:"data"`
}

// Validate checks the parts of a request the host refuses with `invalid`
// (bad id, unknown op). The base64 and size rules are checked by the host so
// that the reason can be reported per field.
func (r CryptoRequest) Validate() error {
	if r.ID <= 0 {
		return fmt.Errorf("%w: id %d", ErrInvalidCryptoID, r.ID)
	}
	switch r.Op {
	case CryptoOpEncrypt, CryptoOpDecrypt:
		return nil
	default:
		return fmt.Errorf("%w: op %q", ErrInvalidCryptoOp, r.Op)
	}
}

// String keeps the credential payload out of logs and %v output.
func (r CryptoRequest) String() string {
	return fmt.Sprintf("crypto_request{id:%d op:%q data:%s}", r.ID, r.Op, redactedPayload(len(r.Data)))
}

// GoString keeps the credential payload out of %#v output as well.
func (r CryptoRequest) GoString() string { return r.String() }

// CryptoResponse is the host's answer to one CryptoRequest.
//
// Data is a pointer so a successful response always carries `data` (even when
// the result is empty) while a failure omits the field entirely, matching the
// two shapes in DESKTOP_PROTOCOL.md §8 byte for byte:
//
//	{"type":"crypto_response","id":1,"ok":true,"data":"<base64>"}
//	{"type":"crypto_response","id":1,"ok":false,"error":"unavailable"}
type CryptoResponse struct {
	Type  string  `json:"type"`
	ID    int     `json:"id"`
	OK    bool    `json:"ok"`
	Data  *string `json:"data,omitempty"`
	Error string  `json:"error,omitempty"`
}

// NewCryptoSuccess builds the `ok:true` response for id, base64 encoding the
// protected/unprotected bytes.
func NewCryptoSuccess(id int, data []byte) CryptoResponse {
	encoded := base64.StdEncoding.EncodeToString(data)
	return CryptoResponse{Type: TypeCryptoResponse, ID: id, OK: true, Data: &encoded}
}

// NewCryptoFailure builds the `ok:false` response for id with one of
// CryptoErrUnavailable, CryptoErrInvalid or CryptoErrFailed.
func NewCryptoFailure(id int, code string) CryptoResponse {
	return CryptoResponse{Type: TypeCryptoResponse, ID: id, OK: false, Error: code}
}

// Payload returns the `data` field or "" for a failure response.
func (r CryptoResponse) Payload() string {
	if r.Data == nil {
		return ""
	}
	return *r.Data
}

// String keeps the credential payload out of logs and %v output.
func (r CryptoResponse) String() string {
	if r.OK {
		return fmt.Sprintf("crypto_response{id:%d ok:true data:%s}", r.ID, redactedPayload(len(r.Payload())))
	}
	return fmt.Sprintf("crypto_response{id:%d ok:false error:%q}", r.ID, r.Error)
}

// GoString keeps the credential payload out of %#v output as well.
func (r CryptoResponse) GoString() string { return r.String() }

// redactedPayload describes the size of a secret payload without revealing it.
func redactedPayload(n int) string {
	if n == 0 {
		return "<empty>"
	}
	return fmt.Sprintf("<%d chars redacted>", n)
}

// String keeps the token out of logs and error strings.
func (i Init) String() string {
	token := "<redacted>"
	if i.Token != "" {
		token = fmt.Sprintf("<%d chars redacted>", len(i.Token))
	}
	return fmt.Sprintf("init{protocol:%d token:%s}", i.Protocol, token)
}

// GoString keeps the token out of %#v output as well.
func (i Init) GoString() string { return i.String() }

// Validate checks the init frame against DESKTOP_PROTOCOL.md §2. The returned
// error never contains the token.
func (i Init) Validate() error {
	if i.Protocol != Version {
		return fmt.Errorf("%w: protocol %d", ErrUnsupportedVersion, i.Protocol)
	}
	if !ValidToken(i.Token) {
		return ErrInvalidToken
	}
	return nil
}

// Validate checks the fields the host depends on before it starts talking HTTP.
func (r Ready) Validate() error {
	if r.Protocol != Version {
		return fmt.Errorf("%w: protocol %d", ErrUnsupportedVersion, r.Protocol)
	}
	if r.Port < 1 || r.Port > 65535 {
		return fmt.Errorf("%w: port %d", ErrInvalidPort, r.Port)
	}
	if r.InstanceID == "" {
		return ErrMissingInstanceID
	}
	return nil
}

// Validate checks the stopped frame code.
func (s Stopped) Validate() error {
	if s.Code < 0 {
		return fmt.Errorf("%w: stopped code %d", ErrInvalidFrame, s.Code)
	}
	return nil
}

// Frame is one decoded control frame. Negotiated model frames and unknown
// types carry only Type and Raw. The host decodes model data after negotiation.
type Frame struct {
	Type           string
	Init           *Init
	Shutdown       *Shutdown
	Ready          *Ready
	Stopped        *Stopped
	Fatal          *Fatal
	CryptoRequest  *CryptoRequest
	CryptoResponse *CryptoResponse
	// Raw is the JSON line without its trailing newline. It never contains the
	// host -> Node init token because the host only decodes Node -> host frames,
	// but callers must still treat it as sensitive diagnostic data — a
	// crypto_request or model_request carries a credential, so Raw must never be logged.
	Raw []byte
}

// Known reports whether the frame type is part of protocol v1.
func (f Frame) Known() bool {
	switch f.Type {
	case TypeInit, TypeShutdown, TypeReady, TypeStopped, TypeFatal,
		TypeCryptoRequest, TypeCryptoResponse, TypeModelRequest, TypeModelPull, TypeModelCancel, TypeModelEvent:
		return true
	default:
		return false
	}
}
