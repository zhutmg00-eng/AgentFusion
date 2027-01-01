package catalog

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestDiscoveryFixtures(t *testing.T) {
	var cs []struct {
		Name, Provider, Base, Key, Err string
		Pages                          []any
		Want                           [][]any
	}
	buf, e := os.ReadFile("testdata/discovery.json")
	if e != nil {
		t.Fatal(e)
	}
	if e = json.Unmarshal(buf, &cs); e != nil {
		t.Fatal(e)
	}
	for _, c := range cs {
		t.Run(c.Name, func(t *testing.T) {
			i := 0
			client := &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
				if c.Key != "" && strings.Contains(r.URL.String(), c.Key) {
					t.Fatal("credential in URL")
				}
				if i > 0 && c.Provider == "gemini" {
					if r.Header.Get("x-goog-api-key") != c.Key || r.Header.Get("Authorization") != "" {
						t.Fatal("native credential")
					}
				} else if c.Key != "" && r.Header.Get("Authorization") != "Bearer "+c.Key {
					t.Fatal("bearer missing")
				}
				if i >= len(c.Pages) {
					t.Fatal("unexpected request")
				}
				b, _ := json.Marshal(c.Pages[i])
				i++
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(b))), Header: http.Header{"Content-Type": []string{"application/json"}}}, nil
			})}
			rows, e := Discover(context.Background(), Config{c.Provider, c.Base, c.Key}, client)
			if c.Err != "" && (e == nil || !strings.Contains(e.Error(), c.Err)) || c.Err == "" && e != nil {
				t.Fatal(e)
			}
			got := [][]any{}
			for _, m := range rows {
				got = append(got, []any{m["id"], m["api"], m["reasoning"], m["tool_call"], m["contextWindow"]})
			}
			if !reflect.DeepEqual(got, c.Want) || i != len(c.Pages) {
				t.Fatal(got, i)
			}
		})
	}
}
func TestRejectInvalidEndpoints(t *testing.T) {
	for _, c := range []Config{{"deepseek", "https://wrong.invalid/v1", "fake-key"}, {"custom", "http://not-local.invalid", ""}, {"custom", "https://user@host.invalid", ""}, {"opencode-go", "https://opencode.ai/inference/openai/v1", ""}, {"custom", "https://api.invalid/v1?key=a", ""}, {"custom", "https://api.invalid/%2Fa", ""}} {
		if _, e := Normalize(c); e == nil {
			t.Fatal("endpoint admitted")
		}
	}
}
