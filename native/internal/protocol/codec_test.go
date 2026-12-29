package protocol

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
)

// chunkedReader hands out at most n bytes per Read to simulate a pipe that
// splits frames arbitrarily.
type chunkedReader struct {
	data []byte
	n    int
}

func (c *chunkedReader) Read(p []byte) (int, error) {
	if len(c.data) == 0 {
		return 0, io.EOF
	}
	n := c.n
	if n > len(c.data) {
		n = len(c.data)
	}
	if n > len(p) {
		n = len(p)
	}
	copy(p[:n], c.data[:n])
	c.data = c.data[n:]
	return n, nil
}

func TestDecodeFrameKnownTypes(t *testing.T) {
	cases := []struct {
		name  string
		line  string
		check func(t *testing.T, f Frame)
	}{
		{
			name: "init",
			line: `{"type":"init","protocol":1,"token":"` + strings.Repeat("a", 64) + `"}`,
			check: func(t *testing.T, f Frame) {
				if f.Init == nil || f.Init.Protocol != 1 || f.Init.Token != strings.Repeat("a", 64) {
					t.Fatalf("bad init: %+v", f.Init)
				}
			},
		},
		{
			name: "shutdown",
			line: `{"type":"shutdown"}`,
			check: func(t *testing.T, f Frame) {
				if f.Shutdown == nil {
					t.Fatal("missing shutdown payload")
				}
			},
		},
		{
			name: "ready",
			line: `{"type":"ready","protocol":1,"port":53211,"instanceId":"8b0a1e52-1b1f-4a2e-9d0e-6f6a1a4e2c11","version":"0.4.0","pid":4242}`,
			check: func(t *testing.T, f Frame) {
				r := f.Ready
				if r == nil {
					t.Fatal("missing ready payload")
				}
				if r.Port != 53211 || r.Protocol != 1 || r.Version != "0.4.0" || r.PID != 4242 {
					t.Fatalf("bad ready: %+v", r)
				}
				if r.InstanceID != "8b0a1e52-1b1f-4a2e-9d0e-6f6a1a4e2c11" {
					t.Fatalf("bad instanceId: %q", r.InstanceID)
				}
				if err := r.Validate(); err != nil {
					t.Fatalf("validate: %v", err)
				}
			},
		},
		{
			name: "stopped",
			line: `{"type":"stopped","code":0}`,
			check: func(t *testing.T, f Frame) {
				if f.Stopped == nil || f.Stopped.Code != 0 {
					t.Fatalf("bad stopped: %+v", f.Stopped)
				}
			},
		},
		{
			name: "fatal",
			line: `{"type":"fatal","code":"listen_failed","message":"port busy"}`,
			check: func(t *testing.T, f Frame) {
				if f.Fatal == nil || f.Fatal.Code != FatalListenFailed || f.Fatal.Message != "port busy" {
					t.Fatalf("bad fatal: %+v", f.Fatal)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, err := DecodeFrame([]byte(tc.line))
			if err != nil {
				t.Fatalf("decode: %v", err)
			}
			if f.Type == "" || !f.Known() {
				t.Fatalf("unexpected frame type %q", f.Type)
			}
			if string(f.Raw) != tc.line {
				t.Fatalf("raw mismatch: %q", f.Raw)
			}
			tc.check(t, f)
		})
	}
}

func TestDecodeFrameUnknownTypeIsNotAnError(t *testing.T) {
	line := `{"type":"metrics","payload":{"x":1}}`
	f, err := DecodeFrame([]byte(line))
	if err != nil {
		t.Fatalf("unknown type must not error: %v", err)
	}
	if f.Type != "metrics" || f.Known() {
		t.Fatalf("unexpected frame: %+v", f)
	}
	if f.Init != nil || f.Ready != nil || f.Stopped != nil || f.Fatal != nil || f.Shutdown != nil {
		t.Fatal("unknown frame must not populate known payloads")
	}
	if string(f.Raw) != line {
		t.Fatalf("raw not preserved: %q", f.Raw)
	}
}

func TestDecodeFrameRejectsGarbage(t *testing.T) {
	bad := []string{
		``,
		`   `,
		`not json`,
		`{"token":"x"}`, // missing type
		`{"type":""}`,   // empty type
		`[]`,            // not an object
		`{"type":"ready","port":}`,
	}
	for _, line := range bad {
		if _, err := DecodeFrame([]byte(line)); err == nil {
			t.Fatalf("expected error for %q", line)
		}
	}
}

func TestDecodeErrorNeverEchoesFrameBody(t *testing.T) {
	token := strings.Repeat("f", 64)
	// Wrong value type on a field after the token: the decode error must not
	// repeat any part of the frame.
	line := `{"type":"init","token":"` + token + `","protocol":"abc"}`
	_, err := DecodeFrame([]byte(line))
	if err == nil {
		t.Fatal("expected a decode error")
	}
	if strings.Contains(err.Error(), token) || strings.Contains(err.Error(), token[:8]) {
		t.Fatalf("error echoes token: %v", err)
	}
}

func TestDecoderHandlesSplitAndGluedFrames(t *testing.T) {
	stream := `{"type":"ready","protocol":1,"port":1,"instanceId":"a","version":"1","pid":7}` + "\n" +
		`{"type":"fatal","code":"internal_error","message":"糟糕"}` + "\n" +
		`{"type":"stopped","code":0}` + "\n"
	for _, chunk := range []int{1, 3, 7, len(stream)} {
		t.Run("chunk", func(t *testing.T) {
			dec := NewDecoder(&chunkedReader{data: []byte(stream), n: chunk}, MaxOutFrameBytes)
			var types []string
			for {
				f, err := dec.ReadFrame()
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					t.Fatalf("read: %v", err)
				}
				types = append(types, f.Type)
			}
			want := "ready,fatal,stopped"
			if strings.Join(types, ",") != want {
				t.Fatalf("got %q want %q", strings.Join(types, ","), want)
			}
		})
	}
}

func TestDecoderRejectsOversizedLineAndKeepsStreamInSync(t *testing.T) {
	const limit = 64
	big := `{"type":"fatal","message":"` + strings.Repeat("x", 200) + `"}`
	stream := big + "\n" + `{"type":"stopped","code":0}` + "\n"
	dec := NewDecoder(strings.NewReader(stream), limit)
	if _, err := dec.ReadFrame(); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("want ErrFrameTooLarge, got %v", err)
	}
	f, err := dec.ReadFrame()
	if err != nil {
		t.Fatalf("stream not resynced: %v", err)
	}
	if f.Type != TypeStopped {
		t.Fatalf("got %q", f.Type)
	}
}

func TestDecoderAcceptsFrameAtExactLimit(t *testing.T) {
	line := `{"type":"stopped","code":0}`
	dec := NewDecoder(strings.NewReader(line+"\n"), len(line))
	if _, err := dec.ReadFrame(); err != nil {
		t.Fatalf("frame at exact limit must pass: %v", err)
	}
	dec = NewDecoder(strings.NewReader(line+"\n"), len(line)-1)
	if _, err := dec.ReadFrame(); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("want ErrFrameTooLarge, got %v", err)
	}
}

func TestDecoderRejectsUnterminatedTrailingFrame(t *testing.T) {
	dec := NewDecoder(strings.NewReader(`{"type":"stopped","code":0}`), MaxOutFrameBytes)
	if _, err := dec.ReadFrame(); !errors.Is(err, ErrUnterminatedFrame) {
		t.Fatalf("want ErrUnterminatedFrame, got %v", err)
	}
	dec = NewDecoder(strings.NewReader(""), MaxOutFrameBytes)
	if _, err := dec.ReadFrame(); !errors.Is(err, io.EOF) {
		t.Fatalf("want io.EOF, got %v", err)
	}
}

func TestDecoderAcceptsCRLF(t *testing.T) {
	dec := NewDecoder(strings.NewReader("{\"type\":\"shutdown\"}\r\n"), MaxOutFrameBytes)
	f, err := dec.ReadFrame()
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if f.Type != TypeShutdown {
		t.Fatalf("got %q", f.Type)
	}
}

func TestEncoderRoundTripAndLimit(t *testing.T) {
	var buf bytes.Buffer
	enc := NewEncoder(&buf, 512)
	token := strings.Repeat("b", 64)
	if err := enc.Encode(Init{Type: TypeInit, Protocol: Version, Token: token}); err != nil {
		t.Fatalf("encode: %v", err)
	}
	if err := enc.Encode(Shutdown{Type: TypeShutdown}); err != nil {
		t.Fatalf("encode: %v", err)
	}
	if bytes.Count(buf.Bytes(), []byte("\n")) != 2 {
		t.Fatalf("want one newline per frame, got %q", buf.String())
	}
	// Every line must be independently decodable.
	dec := NewDecoder(bytes.NewReader(buf.Bytes()), MaxOutFrameBytes)
	f, err := dec.ReadFrame()
	if err != nil || f.Init == nil || f.Init.Token != token {
		t.Fatalf("round trip failed: %+v %v", f, err)
	}
	f, err = dec.ReadFrame()
	if err != nil || f.Shutdown == nil {
		t.Fatalf("round trip failed: %+v %v", f, err)
	}

	var small bytes.Buffer
	if err := NewEncoder(&small, 8).Encode(Stopped{Type: TypeStopped}); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("want ErrFrameTooLarge, got %v", err)
	}
	if small.Len() != 0 {
		t.Fatalf("oversized frame must not be written: %q", small.String())
	}
}

func TestEncodeLineDefaultsToInFrameLimit(t *testing.T) {
	shutdown, err := EncodeLine(Shutdown{Type: TypeShutdown}, 0)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	if string(shutdown) != "{\"type\":\"shutdown\"}\n" {
		t.Fatalf("unexpected bytes %q", shutdown)
	}
	big := Fatal{Type: TypeFatal, Code: FatalInternalError, Message: strings.Repeat("y", MaxInFrameBytes)}
	if _, err := EncodeLine(big, 0); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("want ErrFrameTooLarge, got %v", err)
	}
	js, err := json.Marshal(big)
	if err != nil {
		t.Fatal(err)
	}
	if len(js) <= MaxInFrameBytes {
		t.Fatal("test vector too small")
	}
}

func TestValidToken(t *testing.T) {
	good := strings.Repeat("0123456789abcdef", 4)
	if len(good) != 64 || !ValidToken(good) {
		t.Fatal("valid token rejected")
	}
	bad := []string{
		"",
		strings.Repeat("a", 63),
		strings.Repeat("a", 65),
		strings.Repeat("A", 64),
		strings.Repeat("g", 64),
		" " + strings.Repeat("a", 63),
		strings.Repeat("a", 63) + "\n",
	}
	for _, tok := range bad {
		if ValidToken(tok) {
			t.Fatalf("invalid token accepted: %q", tok)
		}
	}
}

func TestInitStringAndValidate(t *testing.T) {
	token := strings.Repeat("c", 64)
	init := Init{Type: TypeInit, Protocol: Version, Token: token}
	if err := init.Validate(); err != nil {
		t.Fatalf("valid init rejected: %v", err)
	}
	for _, s := range []string{init.String(), init.GoString()} {
		if strings.Contains(s, token) {
			t.Fatalf("token leaked: %s", s)
		}
	}
	if err := (Init{Protocol: 2, Token: token}).Validate(); !errors.Is(err, ErrUnsupportedVersion) {
		t.Fatalf("want ErrUnsupportedVersion, got %v", err)
	}
	if err := (Init{Protocol: Version, Token: "short"}).Validate(); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("want ErrInvalidToken, got %v", err)
	}
}

func TestReadyValidate(t *testing.T) {
	for _, r := range []Ready{
		{Protocol: 2, Port: 1234, InstanceID: "x"},
		{Protocol: 1, Port: 0, InstanceID: "x"},
		{Protocol: 1, Port: 70000, InstanceID: "x"},
		{Protocol: 1, Port: 1234},
	} {
		if err := r.Validate(); err == nil {
			t.Fatalf("expected validation error for %+v", r)
		}
	}
}
