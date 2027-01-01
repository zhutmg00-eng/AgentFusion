package sse

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
)

type chunked struct {
	raw  []byte
	step int
	end  error
}

func (r *chunked) Read(p []byte) (int, error) {
	if len(r.raw) == 0 {
		return 0, r.end
	}
	n := min(len(r.raw), r.step, len(p))
	copy(p, r.raw[:n])
	r.raw = r.raw[n:]
	return n, nil
}
func TestCommonFrames(t *testing.T) {
	var cs []struct {
		Name, Wire string
		Want       []Frame
		Fault      bool
	}
	b, e := os.ReadFile("testdata/frames.json")
	if e != nil {
		t.Fatal(e)
	}
	if e = json.Unmarshal(b, &cs); e != nil {
		t.Fatal(e)
	}
	for _, c := range cs {
		t.Run(c.Name, func(t *testing.T) {
			for _, step := range []int{1, 2, 3, 4, 7, 19, 8192} {
				end := error(io.EOF)
				if c.Fault {
					end = io.ErrUnexpectedEOF
				}
				var got []Frame
				e := Decode(&chunked{[]byte(c.Wire), step, end}, 1024, func(f Frame) error { got = append(got, f); return nil })
				if (c.Fault && !errors.Is(e, end)) || (!c.Fault && e != nil) || !slices.Equal(got, c.Want) {
					t.Fatalf("step=%d got %#v err %v", step, got, e)
				}
			}
		})
	}
}
func TestBoundPerFrame(t *testing.T) {
	count := 0
	recv := func(Frame) error { count++; return nil }
	for _, sep := range []string{"\r\n\r\n", "\r\r", "\n\n", ""} {
		count = 0
		if e := Decode(strings.NewReader("data: x"+sep), 7, recv); e != nil || count != 1 {
			t.Fatal(e, count)
		}
		count = 0
		if e := Decode(strings.NewReader("data: xx"+sep), 7, recv); !errors.Is(e, ErrFrameLimit) || count != 0 {
			t.Fatal(e, count)
		}
	}
	count = 0
	if e := Decode(strings.NewReader(strings.Repeat("data: x\n\n", 10000)), 7, recv); e != nil || count != 10000 {
		t.Fatal(e, count)
	}
}
func TestInvalidUTF8AndCallbackStop(t *testing.T) {
	wire := append([]byte("data: "), 0xe1, 0x80, 'x', 0xf0, 0x90)
	n := 0
	stop := errors.New("consumer closed")
	e := Decode(bytes.NewReader(wire), 0, func(f Frame) error {
		n++
		if f.Data != "�x�" {
			t.Fatalf("%q", f.Data)
		}
		return stop
	})
	if !errors.Is(e, stop) || n != 1 {
		t.Fatal(e, n)
	}
}
func BenchmarkDecode(b *testing.B) {
	wire := []byte(strings.Repeat("data: {\"content\":\"文🙂\"}\r\n\r\n", 100))
	b.SetBytes(int64(len(wire)))
	for i := 0; i < b.N; i++ {
		if e := Decode(bytes.NewReader(wire), 0, func(Frame) error { return nil }); e != nil {
			b.Fatal(e)
		}
	}
}
