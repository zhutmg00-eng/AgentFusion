package host

import (
	"encoding/base64"
	"errors"

	"agentfusion/native/internal/protocol"
)

// Crypto is the host's optional credential protection capability
// (DESKTOP_PROTOCOL.md §8.5).
//
// Protect seals plaintext with a key only the current OS user can use (DPAPI
// CryptProtectData on Windows) and Unprotect reverses it. platform.Protect /
// platform.Unprotect satisfy this interface directly: the host depends on these
// two methods only and never imports the platform package, so the backend stays
// swappable and the host tests can inject a fake.
//
// Returning nil Crypto — or an implementation that reports ErrCryptoUnsupported
// — makes every crypto_request fail with ok:false,error:"unavailable"; the Node
// side then keeps provider credentials in memory for the session and never
// writes them to disk.
//
// Implementations must be safe for concurrent use and must never put the
// plaintext or the ciphertext into a returned error.
type Crypto interface {
	Protect(plaintext []byte) ([]byte, error)
	Unprotect(ciphertext []byte) ([]byte, error)
}

// ErrCryptoUnsupported reports that this machine/user cannot protect
// credentials at all (no DPAPI backend, unsupported OS version, ...). A Crypto
// implementation should return it, or an error wrapping it, so the host answers
// `unavailable` instead of `failed`; Node treats both as "protect nothing".
var ErrCryptoUnsupported = errors.New("host: credential protection unavailable")

// handleCryptoRequest answers one crypto_request frame (DESKTOP_PROTOCOL.md §8).
//
// The response goes out through the same write lock as the shutdown frame, so
// the control channel can never interleave two frames. The payload is never
// logged and never appears in an error: the frame is the only place it travels.
func (i *Instance) handleCryptoRequest(req *protocol.CryptoRequest) {
	if req == nil {
		return
	}
	resp := i.answerCrypto(req)
	// A write error here means the child is going away; there is nothing useful
	// to report and the error text could only leak channel state.
	_ = i.writeFrame(resp)
}

// answerCrypto maps a request onto the §8 response matrix:
//
//	bad id/op/base64/size → ok:false invalid
//	no Crypto capability  → ok:false unavailable
//	ErrCryptoUnsupported  → ok:false unavailable
//	any other error       → ok:false failed
//	success               → ok:true data=base64(result)
func (i *Instance) answerCrypto(req *protocol.CryptoRequest) protocol.CryptoResponse {
	if err := req.Validate(); err != nil {
		return protocol.NewCryptoFailure(req.ID, protocol.CryptoErrInvalid)
	}
	// Reject an oversized payload before allocating the decoded copy.
	if len(req.Data) > base64.StdEncoding.EncodedLen(protocol.MaxCryptoDataBytes) {
		return protocol.NewCryptoFailure(req.ID, protocol.CryptoErrInvalid)
	}
	payload, err := base64.StdEncoding.DecodeString(req.Data)
	if err != nil || len(payload) > protocol.MaxCryptoDataBytes {
		return protocol.NewCryptoFailure(req.ID, protocol.CryptoErrInvalid)
	}
	if i.opts.Crypto == nil {
		return protocol.NewCryptoFailure(req.ID, protocol.CryptoErrUnavailable)
	}
	var out []byte
	if req.Op == protocol.CryptoOpEncrypt {
		out, err = i.opts.Crypto.Protect(payload)
	} else {
		out, err = i.opts.Crypto.Unprotect(payload)
	}
	if err != nil {
		if errors.Is(err, ErrCryptoUnsupported) {
			return protocol.NewCryptoFailure(req.ID, protocol.CryptoErrUnavailable)
		}
		return protocol.NewCryptoFailure(req.ID, protocol.CryptoErrFailed)
	}
	return protocol.NewCryptoSuccess(req.ID, out)
}
