package catalog

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"unicode/utf8"
)

type idRuleCase struct {
	Name              string `json:"name"`
	ID                string `json:"id"`
	Runes             int    `json:"runes"`
	Catalog           bool   `json:"catalog"`
	Manual            bool   `json:"manual"`
	TrimmedByDiscover bool   `json:"trimmedByDiscover"`
}

func TestIDRulesParityFixtures(t *testing.T) {
	var doc struct {
		Cases []idRuleCase `json:"cases"`
	}
	buf, err := os.ReadFile("testdata/id_rules_parity.json")
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(buf, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Cases) == 0 {
		t.Fatal("no id rule cases")
	}

	cfg := Config{Provider: "openai", Base: "https://api.openai.com/v1", Key: "fixture-secret"}
	localCfg := Config{Provider: "custom", Base: "http://127.0.0.1:3425/v1"}

	for _, c := range doc.Cases {
		t.Run(c.Name, func(t *testing.T) {
			if got := utf8.RuneCountInString(c.ID); got != c.Runes {
				t.Fatalf("fixture rune count=%d want=%d", got, c.Runes)
			}
			if got := ValidID(c.ID); got != c.Catalog {
				t.Fatalf("ValidID=%v want=%v", got, c.Catalog)
			}
			if got := ValidManualID(c.ID); got != c.Manual {
				t.Fatalf("ValidManualID=%v want=%v", got, c.Manual)
			}
			_, manualErr := Manual(cfg, c.ID)
			if (manualErr == nil) != c.Manual {
				t.Fatalf("Manual err=%v wantOk=%v", manualErr, c.Manual)
			}

			// Verify honors the catalog ID tier: 0 requests when invalid, 1 POST when valid.
			verifyHits := 0
			verifyClient := &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
				verifyHits++
				return &http.Response{
					StatusCode: 200,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"choices":[{"message":{"role":"assistant","content":"OK"}}]}`)),
				}, nil
			})}
			res := Verify(context.Background(), cfg, c.ID, VerifyOptions{}, verifyClient)
			if res.OK != c.Catalog {
				t.Fatalf("Verify ok=%v want=%v (kind=%q)", res.OK, c.Catalog, res.ErrorKind)
			}
			wantHits := 0
			if c.Catalog {
				wantHits = 1
			}
			if verifyHits != wantHits {
				t.Fatalf("Verify requests=%d want=%d", verifyHits, wantHits)
			}

			// Discover trims leading/trailing whitespace before checking ValidID.
			if !c.TrimmedByDiscover {
				payload, err := json.Marshal([]string{c.ID})
				if err != nil {
					t.Fatal(err)
				}
				discClient := &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
					return &http.Response{
						StatusCode: 200,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(string(payload))),
					}, nil
				})}
				rows, err := Discover(context.Background(), localCfg, discClient)
				if c.Catalog {
					if err != nil || len(rows) != 1 || rows[0]["id"] != c.ID {
						t.Fatalf("Discover want accept, got rows=%v err=%v", rows, err)
					}
				} else if err == nil {
					t.Fatalf("Discover want reject, got rows=%v", rows)
				}
			}
		})
	}
}

func TestInvalidUTF8Rejected(t *testing.T) {
	bad := string([]byte{0xff, 0xfe, 'a'})
	if ValidID(bad) || ValidManualID(bad) {
		t.Fatal("invalid UTF-8 must be rejected")
	}
	if _, err := Manual(Config{Provider: "openai", Base: "https://api.openai.com/v1", Key: "fixture-secret"}, bad); err == nil {
		t.Fatal("Manual must reject invalid UTF-8")
	}
	hits := 0
	client := &http.Client{Transport: transport(func(*http.Request) (*http.Response, error) {
		hits++
		return nil, nil
	})}
	res := Verify(context.Background(), Config{Provider: "openai", Base: "https://api.openai.com/v1", Key: "fixture-secret"}, bad, VerifyOptions{}, client)
	if res.OK || res.ErrorKind != "invalid_model" || hits != 0 {
		t.Fatalf("Verify invalid UTF-8: res=%+v hits=%d", res, hits)
	}
}
