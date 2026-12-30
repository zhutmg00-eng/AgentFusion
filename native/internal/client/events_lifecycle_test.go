package client

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestStreamCloseCancelsPendingHeaders(t *testing.T) {
	started := make(chan struct{})
	c := sseServer(t, func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stream, err := c.Events(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := stream.Next(); done <- err }()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("no request")
	}
	if err := stream.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected canceled, got %v", err)
		}
	case <-ctx.Done():
		t.Fatal("Close did not interrupt request")
	}
	if _, err := stream.Next(); !errors.Is(err, context.Canceled) {
		t.Fatalf("closed stream reused: %v", err)
	}
}

func TestStreamCloseReleasesBlockedReader(t *testing.T) {
	c := sseServer(t, func(http.ResponseWriter, *http.Request) {})
	stream, err := c.Events(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	queue := make(chan readItem, 1)
	done := make(chan struct{})
	go func() {
		stream.readLoop(stream.ctx, io.NopCloser(strings.NewReader(strings.Repeat("data: x\n\n", 64))), queue)
		close(done)
	}()
	<-queue
	stream.Close()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("reader stuck on full queue")
	}
}

func TestStreamMultipleDataLinesAcrossBuffer(t *testing.T) {
	head := strings.Repeat("先", 1900)
	tail := strings.Repeat("后", 4100)
	wire := "id: 7\r\ndata: " + head + "\r\ndata:\r\ndata: " + tail + "\r\n\r\n"
	s := &EventStream{maxFrame: DefaultMaxEventFrame}
	queue := make(chan readItem, 3)
	s.readLoop(context.Background(), io.NopCloser(strings.NewReader(wire)), queue)
	got := <-queue
	if got.err != nil || got.event.ID != "7" || got.event.Data != head+"\n\n"+tail {
		t.Fatalf("corrupt multiline event: %v, %d bytes", got.err, len(got.event.Data))
	}
}
