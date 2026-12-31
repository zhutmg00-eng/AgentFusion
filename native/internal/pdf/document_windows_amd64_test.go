package pdf

import (
	"bytes"
	"context"

	"fmt"
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == WorkerFlag {
		os.Exit(Worker())
	}
	os.Exit(m.Run())
}
func samplePDF() []byte {
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
	offsets := []int{}
	for i, s := range []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R 4 0 R] /Count 2 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 300] /Resources << >> /Contents 5 0 R >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 300 200] /Resources << >> >>",
		"<< /Length 26 >>\nstream\n1 0 0 rg 0 0 200 300 re f\nendstream",
	} {
		offsets = append(offsets, b.Len())
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, s)
	}
	x := b.Len()
	fmt.Fprintf(&b, "xref\n0 6\n0000000000 65535 f \n")
	for _, off := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size 6 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", x)
	return b.Bytes()
}

// Optional packaging check: Windows GUI executables must preserve the inherited pipes.
func TestPackagedWorker(t *testing.T) {
	exe := os.Getenv("AF_TEST_DESKTOP_EXE")
	if exe == "" {
		t.Skip("set AF_TEST_DESKTOP_EXE after build:native")
	}
	d, err := startWorker(t.TempDir(), exe)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	err = d.load(t.Context(), samplePDF())
	if err != nil || d.Pages != 2 {
		t.Fatalf("packaged worker: %v pages=%d", err, d.Pages)
	}
	for _, width := range []int{480, 1100, 2800} {
		img, err := d.Render(t.Context(), 0, width)
		if err != nil || img.RGBAAt(100, 100).G > 20 {
			t.Fatalf("width %d: %v", width, err)
		}
	}
}

func TestWorker(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	d, err := Open(ctx, root, samplePDF())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if d.Pages != 2 {
		t.Fatal(d.Pages)
	}
	for i, h := range []int{450, 200} {
		img, err := d.Render(ctx, i, 300)
		if err != nil {
			t.Fatal(err)
		}
		t.Log(img.Rect)
		if img.Rect.Dx() < 296 || img.Rect.Dx() > 304 || img.Rect.Dy() < h-4 || img.Rect.Dy() > h+4 {
			t.Fatal(img.Rect)
		}
		if i == 0 && img.RGBAAt(100, 100).G > 20 {
			t.Fatal("expected red page")
		}
	}
	d.Close()
	if doc, err := Open(ctx, root, []byte("broken")); err == nil {
		doc.Close()
		t.Fatal("invalid PDF accepted")
	}
}
