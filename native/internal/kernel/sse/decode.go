// Package sse decodes provider response frames, not reconnectable desktop events.
package sse

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"unicode/utf8"
)

type Frame struct {
	Event string `json:"event"`
	Data  string `json:"data"`
}

const DefaultMaxFrame = 8 << 20

var ErrFrameLimit = errors.New("provider SSE frame exceeds configured byte limit")

// Decode processes each received byte once, never buffering the whole response.
// Only a clean EOF can flush a pending frame. The caller owns the reader.
func Decode(r io.Reader, maxBytes int, emit func(Frame) error) error {
	if r == nil || emit == nil {
		return errors.New("nil provider SSE input or receiver")
	}
	if maxBytes == 0 {
		maxBytes = DefaultMaxFrame
	}
	if maxBytes < 0 {
		return ErrFrameLimit
	}
	var data []byte
	first := true
	buf := make([]byte, 8192)
	empty := 0
	flush := func(raw []byte) error {
		if len(raw) > maxBytes {
			return ErrFrameLimit
		}
		if first {
			raw = bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf})
			first = false
		}
		var f Frame
		var lines []string
		for len(raw) > 0 {
			line := raw
			if i := bytes.IndexAny(raw, "\r\n"); i >= 0 {
				line = raw[:i]
				j := i + 1
				if raw[i] == '\r' && j < len(raw) && raw[j] == '\n' {
					j++
				}
				raw = raw[j:]
			} else {
				raw = nil
			}
			field, value, _ := bytes.Cut(line, []byte(":"))
			if len(value) > 0 && value[0] == ' ' {
				value = value[1:]
			}
			switch string(field) {
			case "event":
				f.Event = decodeUTF8(value)
			case "data":
				lines = append(lines, decodeUTF8(value))
			}
		}
		if len(lines) == 0 && f.Event == "" {
			return nil
		}
		f.Data = strings.Join(lines, "\n")
		return emit(f)
	}
	for {
		n, err := r.Read(buf)
		if n > 0 {
			empty = 0
		} else if err == nil {
			empty++
			if empty >= 100 {
				return io.ErrNoProgress
			}
		}
		for _, b := range buf[:n] {
			data = append(data, b)
			l := len(data)
			d := 0
			if l >= 4 && data[l-4] == '\r' && data[l-3] == '\n' && data[l-2] == '\r' && b == '\n' {
				d = 4
			} else if l >= 2 && (b == '\n' || b == '\r') && data[l-2] == b {
				d = 2
			}
			if d > 0 {
				if e := flush(data[:l-d]); e != nil {
					return e
				}
				data = data[:0]
			} else if l > maxBytes && l-maxBytes > 3 {
				return ErrFrameLimit
			}
		}
		if err == io.EOF {
			return flush(data)
		}
		if err != nil {
			return err
		}
	}
}

// Match TextDecoder's maximal-subpart replacement for malformed UTF-8,
// including an incomplete final multibyte sequence.
func decodeUTF8(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	var out strings.Builder
	for len(b) > 0 {
		r, n := utf8.DecodeRune(b)
		if r == utf8.RuneError && n == 1 {
			w := 1
			lo, hi := byte(0x80), byte(0xbf)
			switch {
			case b[0] >= 0xc2 && b[0] <= 0xdf:
				w = 2
			case b[0] >= 0xe0 && b[0] <= 0xef:
				w = 3
				if b[0] == 0xe0 {
					lo = 0xa0
				}
				if b[0] == 0xed {
					hi = 0x9f
				}
			case b[0] >= 0xf0 && b[0] <= 0xf4:
				w = 4
				if b[0] == 0xf0 {
					lo = 0x90
				}
				if b[0] == 0xf4 {
					hi = 0x8f
				}
			}
			if w > 1 && len(b) > 1 && b[1] >= lo && b[1] <= hi {
				n = 2
				for n < w && n < len(b) && b[n] >= 0x80 && b[n] <= 0xbf {
					n++
				}
			}
		}
		out.WriteRune(r)
		b = b[n:]
	}
	return out.String()
}
