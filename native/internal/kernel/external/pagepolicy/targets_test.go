package pagepolicy

import "testing"

func TestBatch(t *testing.T) {
	for _, s := range []string{"http://docs.example.org/a", "https://127.1/a", "https://localhost/a", "https://x.local./a", "https://example.org:443/a", "https://u@example.org/a", "https://example.org/a#b", "https://example.org/%5Caa", "https://example.org/x?toke%6e=opaque", "https://x.123/a", "https://x..org/a"} {
		if Batch([]string{"https://docs.example.org/ok", s}) {
			t.Errorf("accepted forbidden batch")
		}
	}
	if !Batch([]string{"https://docs.example.org/data/page?a=42", "https://other.example.net/公开"}) || Batch(nil) || Batch([]string{"https://docs.example.org/x", "https://docs.example.org/x"}) {
		t.Fatal("batch count or shape")
	}
}
