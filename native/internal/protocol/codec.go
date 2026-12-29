package protocol

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
)

// Codec errors. Callers match them with errors.Is.
var (
	ErrFrameTooLarge      = errors.New("protocol: frame exceeds size limit")
	ErrInvalidFrame       = errors.New("protocol: invalid frame")
	ErrUnsupportedVersion = errors.New("protocol: unsupported protocol version")
	ErrInvalidToken       = errors.New("protocol: invalid token")
	ErrInvalidPort        = errors.New("protocol: invalid port")
	ErrMissingInstanceID  = errors.New("protocol: missing instanceId")
	ErrUnterminatedFrame  = errors.New("protocol: unterminated frame at EOF")
	ErrFrameMissingType   = errors.New("protocol: frame has no type")
	ErrFrameNotJSON       = errors.New("protocol: frame is not a JSON object")
	// ErrInvalidCryptoID / ErrInvalidCryptoOp are the request-shape failures the
	// host answers with ok:false,error:"invalid" (DESKTOP_PROTOCOL.md §8).
	ErrInvalidCryptoID = errors.New("protocol: crypto id must be positive")
	ErrInvalidCryptoOp = errors.New("protocol: unknown crypto op")
)

// Decoder reads NDJSON control frames from r.
//
// It tolerates frames split across reads and several frames glued into one
// write, and it reports oversized lines as ErrFrameTooLarge. After an oversized
// line the decoder keeps working: the remainder of that line is drained so the
// next ReadFrame starts at the next frame boundary.
//
// Lines must be newline terminated. A trailing unterminated line at EOF is
// reported as ErrUnterminatedFrame (wrapping io.ErrUnexpectedEOF); a clean EOF
// at a frame boundary returns io.EOF.
type Decoder struct {
	br      *bufio.Reader
	maxLine int
	broken  error
}

// NewDecoder returns a Decoder with a per-line limit of maxLine bytes (the
// trailing newline is not counted). A non-positive maxLine selects
// MaxOutFrameBytes.
func NewDecoder(r io.Reader, maxLine int) *Decoder {
	if maxLine <= 0 {
		maxLine = MaxOutFrameBytes
	}
	return &Decoder{br: bufio.NewReaderSize(r, 8*1024), maxLine: maxLine}
}

// ReadFrame returns the next complete frame.
func (d *Decoder) ReadFrame() (Frame, error) {
	if d.broken != nil {
		return Frame{}, d.broken
	}
	line, err := d.readLine()
	if err != nil {
		return Frame{}, err
	}
	return DecodeFrame(line)
}

// readLine returns one line without its terminator.
func (d *Decoder) readLine() ([]byte, error) {
	var buf []byte
	for {
		chunk, err := d.br.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			// Long line: accumulate and keep reading.
			if len(buf)+len(chunk) > d.maxLine {
				return nil, d.tooLarge()
			}
			buf = append(buf, chunk...)
			continue
		}
		switch {
		case err == nil:
			// Trailing '\n' found: the line is complete, so it must not be
			// drained (that would eat the next frame).
			if len(buf)+len(chunk)-1 > d.maxLine {
				return nil, ErrFrameTooLarge
			}
			buf = append(buf, chunk[:len(chunk)-1]...)
			return trimCR(buf), nil
		case errors.Is(err, io.EOF):
			if len(buf)+len(chunk) > 0 {
				return nil, fmt.Errorf("%w: %d trailing bytes", ErrUnterminatedFrame, len(buf)+len(chunk))
			}
			return nil, io.EOF
		default:
			return nil, err
		}
	}
}

// tooLarge drains the rest of the offending line so the stream stays in sync
// and returns ErrFrameTooLarge.
func (d *Decoder) tooLarge() error {
	for {
		_, err := d.br.ReadSlice('\n')
		if err == nil || errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if errors.Is(err, io.EOF) {
			d.broken = io.EOF
		}
		return ErrFrameTooLarge
	}
}

func trimCR(line []byte) []byte {
	if n := len(line); n > 0 && line[n-1] == '\r' {
		return line[:n-1]
	}
	return line
}

// DecodeFrame parses one NDJSON line (without its newline). Unknown frame
// types are not an error: the returned Frame carries Type and Raw only, and
// the caller decides to ignore it (DESKTOP_PROTOCOL.md §2).
//
// Error messages never echo the frame body, so an init frame can never leak its
// token through a decode error.
func DecodeFrame(line []byte) (Frame, error) {
	if len(trimSpace(line)) == 0 {
		return Frame{}, ErrFrameNotJSON
	}
	var head struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(line, &head); err != nil {
		return Frame{}, fmt.Errorf("%w: %v", ErrFrameNotJSON, decodeErrReason(err))
	}
	if head.Type == "" {
		return Frame{}, ErrFrameMissingType
	}
	f := Frame{Type: head.Type, Raw: append([]byte(nil), line...)}
	var err error
	switch head.Type {
	case TypeInit:
		v := new(Init)
		err = json.Unmarshal(line, v)
		f.Init = v
	case TypeShutdown:
		v := new(Shutdown)
		err = json.Unmarshal(line, v)
		f.Shutdown = v
	case TypeReady:
		v := new(Ready)
		err = json.Unmarshal(line, v)
		f.Ready = v
	case TypeStopped:
		v := new(Stopped)
		err = json.Unmarshal(line, v)
		f.Stopped = v
	case TypeFatal:
		v := new(Fatal)
		err = json.Unmarshal(line, v)
		f.Fatal = v
	case TypeCryptoRequest:
		v := new(CryptoRequest)
		err = json.Unmarshal(line, v)
		f.CryptoRequest = v
	case TypeCryptoResponse:
		v := new(CryptoResponse)
		err = json.Unmarshal(line, v)
		f.CryptoResponse = v
	default:
		// Unknown type: ignore at this layer, keep Type and Raw for callers.
		return f, nil
	}
	if err != nil {
		return Frame{}, fmt.Errorf("%w: %s frame: %v", ErrInvalidFrame, head.Type, decodeErrReason(err))
	}
	return f, nil
}

// decodeErrReason renders a JSON error without echoing frame content. Go's
// json errors may include a number or a string length for some type
// mismatches, so only the error class and the field path are kept.
func decodeErrReason(err error) error {
	var syntax *json.SyntaxError
	if errors.As(err, &syntax) {
		return fmt.Errorf("syntax error at offset %d", syntax.Offset)
	}
	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &typeErr) {
		return fmt.Errorf("field %q has wrong type (offset %d)", typeErr.Field, typeErr.Offset)
	}
	if errors.Is(err, io.ErrUnexpectedEOF) {
		return io.ErrUnexpectedEOF
	}
	return errors.New("malformed JSON")
}

func trimSpace(b []byte) []byte {
	i, j := 0, len(b)
	for i < j && (b[i] == ' ' || b[i] == '\t' || b[i] == '\r' || b[i] == '\n') {
		i++
	}
	for j > i && (b[j-1] == ' ' || b[j-1] == '\t' || b[j-1] == '\r' || b[j-1] == '\n') {
		j--
	}
	return b[i:j]
}

// Encoder writes NDJSON control frames. It is safe for concurrent use.
type Encoder struct {
	mu      sync.Mutex
	w       io.Writer
	maxLine int
}

// NewEncoder returns an Encoder whose frames must encode to at most maxLine
// bytes (the trailing newline is not counted). A non-positive maxLine selects
// MaxInFrameBytes.
func NewEncoder(w io.Writer, maxLine int) *Encoder {
	if maxLine <= 0 {
		maxLine = MaxInFrameBytes
	}
	return &Encoder{w: w, maxLine: maxLine}
}

// Encode writes one frame followed by '\n' in a single Write call.
func (e *Encoder) Encode(v any) error {
	line, err := EncodeLine(v, e.maxLine)
	if err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, err := e.w.Write(line); err != nil {
		return err
	}
	return nil
}

// EncodeLine marshals v into one newline terminated NDJSON line and enforces
// the size limit.
func EncodeLine(v any, maxLine int) ([]byte, error) {
	if maxLine <= 0 {
		maxLine = MaxInFrameBytes
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidFrame, decodeErrReason(err))
	}
	if len(b) > maxLine {
		return nil, fmt.Errorf("%w: %d bytes > %d", ErrFrameTooLarge, len(b), maxLine)
	}
	return append(b, '\n'), nil
}
