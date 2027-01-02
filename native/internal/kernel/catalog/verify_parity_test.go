package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

type verifyParityResponse struct {
	Status   int             `json:"status"`
	JSON     json.RawMessage `json:"json"`
	Text     *string         `json:"text"`
	Redirect string          `json:"redirect"`
	Throw    bool            `json:"throw"`
	Hang     bool            `json:"hang"`
}

type verifyParityRequest struct {
	Method string         `json:"method"`
	URL    string         `json:"url"`
	Auth   string         `json:"auth"`
	Body   map[string]any `json:"body"`
}

type verifyParityWant struct {
	OK       bool                  `json:"ok"`
	Error    *string               `json:"error"`
	Model    string                `json:"model"`
	Requests []verifyParityRequest `json:"requests"`
}

type verifyParityCase struct {
	Name      string                `json:"name"`
	Provider  string                `json:"provider"`
	Base      string                `json:"base"`
	Key       string                `json:"key"`
	Model     string                `json:"model"`
	ModelAPI  string                `json:"modelApi"`
	TimeoutMs int                   `json:"timeoutMs"`
	PreCancel bool                  `json:"preCancel"`
	Response  *verifyParityResponse `json:"response"`
	Want      verifyParityWant      `json:"want"`
}

func TestVerifyParityFixtures(t *testing.T) {
	var doc struct {
		Cases []verifyParityCase `json:"cases"`
	}
	buf, err := os.ReadFile("testdata/verify_parity.json")
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(buf, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Cases) == 0 {
		t.Fatal("no verify parity cases")
	}
	for _, c := range doc.Cases {
		t.Run(c.Name, func(t *testing.T) {
			requests := []verifyParityRequest{}
			client := &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
				if c.Key != "" && strings.Contains(r.URL.String(), c.Key) {
					t.Fatal("credential in URL")
				}
				auth := "none"
				if got := r.Header.Get("Authorization"); got != "" {
					if c.Key == "" || got != "Bearer "+c.Key {
						t.Fatalf("unexpected Authorization header %q", got)
					}
					auth = "bearer"
				}
				raw, err := io.ReadAll(r.Body)
				if err != nil {
					t.Fatal(err)
				}
				var parsed map[string]any
				if err = json.Unmarshal(raw, &parsed); err != nil {
					t.Fatalf("invalid JSON request body: %v", err)
				}
				requests = append(requests, verifyParityRequest{
					Method: r.Method,
					URL:    r.URL.String(),
					Auth:   auth,
					Body:   parsed,
				})
				if len(requests) > 1 {
					t.Fatalf("verify must send at most 1 request, got %d", len(requests))
				}
				s := c.Response
				if s == nil {
					return nil, errors.New("unexpected request")
				}
				if s.Throw {
					return nil, errors.New("simulated transport failure " + c.Key)
				}
				if s.Hang {
					<-r.Context().Done()
					return nil, r.Context().Err()
				}
				if s.Redirect != "" {
					return &http.Response{
						StatusCode: s.Status,
						Header:     http.Header{"Location": []string{s.Redirect}},
						Body:       io.NopCloser(strings.NewReader("")),
					}, nil
				}
				bodyText := "{}"
				if s.Text != nil {
					bodyText = *s.Text
				} else if len(s.JSON) > 0 {
					bodyText = string(s.JSON)
				}
				return &http.Response{
					StatusCode: s.Status,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(bodyText)),
				}, nil
			})}

			ctx := context.Background()
			if c.PreCancel {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			opts := VerifyOptions{ModelAPI: c.ModelAPI}
			if c.TimeoutMs > 0 {
				opts.Timeout = time.Duration(c.TimeoutMs) * time.Millisecond
			}
			got := Verify(ctx, Config{Provider: c.Provider, Base: c.Base, Key: c.Key}, c.Model, opts, client)

			if got.OK != c.Want.OK {
				t.Fatalf("ok=%v want=%v (kind=%q msg=%q)", got.OK, c.Want.OK, got.ErrorKind, got.Message)
			}
			var gotKind *string
			if got.ErrorKind != "" {
				k := got.ErrorKind
				gotKind = &k
			}
			if !reflect.DeepEqual(gotKind, c.Want.Error) {
				t.Fatalf("error=%v want=%v (msg=%q)", gotKind, c.Want.Error, got.Message)
			}
			if got.Model != c.Want.Model {
				t.Fatalf("model=%q want=%q", got.Model, c.Want.Model)
			}
			if c.Key != "" && (strings.Contains(got.Message, c.Key) || strings.Contains(got.Model, c.Key)) {
				t.Fatalf("secret leaked in VerifyResult: %+v", got)
			}
			if !reflect.DeepEqual(requests, c.Want.Requests) {
				t.Fatalf("requests mismatch:\ngot:  %#v\nwant: %#v", requests, c.Want.Requests)
			}
		})
	}
}

func TestVerifyInFlightCancelAndOversizedBody(t *testing.T) {
	entered := make(chan struct{})
	client := &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		close(entered)
		<-r.Context().Done()
		return nil, r.Context().Err()
	})}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan VerifyResult, 1)
	go func() {
		done <- Verify(ctx, Config{Provider: "openai", Base: "https://api.openai.com/v1", Key: "fixture-secret"}, "gpt-4o-mini", VerifyOptions{Timeout: 5 * time.Second}, client)
	}()
	select {
	case <-entered:
		cancel()
	case <-time.After(time.Second):
		cancel()
		t.Fatal("verify request did not start")
	}
	select {
	case res := <-done:
		if res.OK || res.ErrorKind != "canceled" {
			t.Fatalf("expected canceled, got %+v", res)
		}
	case <-time.After(time.Second):
		t.Fatal("verify did not stop after cancel")
	}

	oversized := &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		big := `{"choices":[{"message":{"role":"assistant","content":"` + strings.Repeat("a", (8<<20)+64) + `"}}]}`
		return &http.Response{
			StatusCode: 200,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(big)),
		}, nil
	})}
	res := Verify(context.Background(), Config{Provider: "openai", Base: "https://api.openai.com/v1", Key: "fixture-secret"}, "gpt-4o-mini", VerifyOptions{}, oversized)
	if res.OK || res.ErrorKind != "invalid_response" {
		t.Fatalf("expected invalid_response for oversized body, got %+v", res)
	}
}
