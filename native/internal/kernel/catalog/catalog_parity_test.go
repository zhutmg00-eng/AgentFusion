package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
)

// M07a：模型目录离线对照。与 tests/migration_catalog.test.mjs 读取同一份样本。
// want 为两端共同预期；contract-* 样本读取 want_go，锁定 Go 当前行为，
// 差异说明见样本的 contract 字段和 docs/go-migration/M07a.md。

type parityResponse struct {
	Status   int             `json:"status"`
	JSON     json.RawMessage `json:"json"`
	Text     *string         `json:"text"`
	Redirect string          `json:"redirect"`
	Throw    bool            `json:"throw"`
	Hang     bool            `json:"hang"`
}

type parityRequest struct {
	URL  string `json:"url"`
	Auth string `json:"auth"`
}

type parityWant struct {
	Error    *string          `json:"error"`
	Requests []parityRequest  `json:"requests"`
	Models   []map[string]any `json:"models"`
}

type parityCase struct {
	Name      string           `json:"name"`
	Provider  string           `json:"provider"`
	Base      string           `json:"base"`
	Key       string           `json:"key"`
	TimeoutMs int              `json:"timeoutMs"`
	Responses []parityResponse `json:"responses"`
	Want      *parityWant      `json:"want"`
	WantGo    *parityWant      `json:"want_go"`
}

var parityFields = []string{"id", "name", "provider", "api", "baseUrl", "reasoning", "tool_call", "contextWindow", "maxTokens", "context_length", "max_output_tokens", "input", "family", "family_label", "display_name", "owned_by", "index", "source", "compat", "thinkingLevelMap"}

var parityKinds = []struct {
	re   *regexp.Regexp
	kind string
}{
	{regexp.MustCompile(`(?i)API key is required`), "key_required"},
	{regexp.MustCompile(`(?i)paginat|page limit`), "pagination"},
	{regexp.MustCompile(`(?i)empty catalog`), "empty"},
	{regexp.MustCompile(`(?i)timeout|deadline`), "timeout"},
	{regexp.MustCompile(`(?i)canceled|aborted`), "canceled"},
	{regexp.MustCompile(`(?i)invalid model catalog JSON`), "request_failed"}, // C1：文案不入契约，同属请求失败
	{regexp.MustCompile(`(?i)request failed`), "request_failed"},
}
var httpKind = regexp.MustCompile(`^HTTP (\d+)`)

func parityErrorKind(e error) *string {
	if e == nil {
		return nil
	}
	k := "invalid_config"
	if m := httpKind.FindStringSubmatch(e.Error()); m != nil {
		k = "http_" + m[1]
	} else {
		for _, p := range parityKinds {
			if p.re.MatchString(e.Error()) {
				k = p.kind
				break
			}
		}
	}
	return &k
}

// normalize round-trips a value through JSON so Go maps compare with fixture data.
func normalize(t *testing.T, v any) any {
	t.Helper()
	b, e := json.Marshal(v)
	if e != nil {
		t.Fatal(e)
	}
	var out any
	if e = json.Unmarshal(b, &out); e != nil {
		t.Fatal(e)
	}
	return out
}

func TestCatalogParityFixtures(t *testing.T) {
	var doc struct {
		Cases []parityCase `json:"cases"`
	}
	buf, e := os.ReadFile("testdata/catalog_parity.json")
	if e != nil {
		t.Fatal(e)
	}
	if e = json.Unmarshal(buf, &doc); e != nil {
		t.Fatal(e)
	}
	if len(doc.Cases) == 0 {
		t.Fatal("no parity cases")
	}
	for _, c := range doc.Cases {
		t.Run(c.Name, func(t *testing.T) {
			want := c.Want
			if want == nil {
				want = c.WantGo
			}
			if want == nil {
				t.Fatal("case has neither want nor want_go")
			}
			requests := []parityRequest{}
			client := &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
				u := r.URL.String()
				if c.Key != "" {
					if strings.Contains(u, c.Key) {
						t.Error("credential in URL")
					}
					u = strings.ReplaceAll(u, c.Key, "<KEY>")
				}
				auth := "none"
				if r.Header.Get("Authorization") != "" {
					auth = "bearer"
				} else if r.Header.Get("x-goog-api-key") != "" {
					auth = "goog"
				}
				requests = append(requests, parityRequest{u, auth})
				if len(requests) > len(c.Responses) {
					return nil, errors.New("unexpected request")
				}
				s := c.Responses[len(requests)-1]
				switch {
				case s.Throw:
					return nil, errors.New("fetch failed")
				case s.Redirect != "":
					return &http.Response{StatusCode: 302, Header: http.Header{"Location": {s.Redirect}}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
				case s.Hang:
					<-r.Context().Done()
					return nil, r.Context().Err()
				}
				body := "{}"
				if s.Text != nil {
					body = *s.Text
				} else if len(s.JSON) > 0 && string(s.JSON) != "null" {
					body = string(s.JSON)
				}
				status := s.Status
				if status == 0 {
					status = 200
				}
				return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{"Content-Type": {"application/json"}}, Request: r}, nil
			})}
			ctx := context.Background()
			if c.TimeoutMs > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, time.Duration(c.TimeoutMs)*time.Millisecond)
				defer cancel()
			}
			rows, e := Discover(ctx, Config{c.Provider, c.Base, c.Key}, client)
			if got := parityErrorKind(e); !reflect.DeepEqual(got, want.Error) {
				t.Fatalf("error kind: got %v (%v), want %v", deref(got), e, deref(want.Error))
			}
			if !reflect.DeepEqual(requests, want.Requests) {
				t.Fatalf("requests:\n got  %v\n want %v", requests, want.Requests)
			}
			var models []map[string]any
			if e == nil {
				for _, m := range rows {
					o := map[string]any{}
					for _, k := range parityFields {
						if v, ok := m[k]; ok && v != nil {
							o[k] = v
						}
					}
					models = append(models, o)
				}
			}
			got, exp := normalize(t, models), normalize(t, want.Models)
			if !reflect.DeepEqual(got, exp) {
				gm, _ := got.([]any)
				em, _ := exp.([]any)
				if len(gm) != len(em) {
					t.Fatalf("model count: got %d, want %d", len(gm), len(em))
				}
				for i := range gm {
					g, w := gm[i].(map[string]any), em[i].(map[string]any)
					for _, k := range parityFields {
						if !reflect.DeepEqual(g[k], w[k]) {
							t.Errorf("model %d (%v) field %s: got %v, want %v", i, w["id"], k, g[k], w[k])
						}
					}
				}
			}
		})
	}
}

func deref(s *string) string {
	if s == nil {
		return "<nil>"
	}
	return *s
}

// Node 的 fetchGatewayModels 不接受外部取消信号（见 M07a.md 差异 G1），
// 以下两项只约束 Go：调用方取消要立即传到请求，响应体超过 8 MiB 要拒绝。
func TestDiscoverCancelPropagates(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	requests := 0
	client := &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		requests++
		close(started)
		<-r.Context().Done()
		return nil, r.Context().Err()
	})}
	go func() { <-started; cancel() }()
	begin := time.Now()
	_, e := Discover(ctx, Config{"custom", "http://127.0.0.1:3425/v1", ""}, client)
	if !errors.Is(e, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", e)
	}
	if requests != 1 || time.Since(begin) > 2*time.Second {
		t.Fatalf("requests=%d elapsed=%v", requests, time.Since(begin))
	}
}

func TestDiscoverRejectsOversizedBody(t *testing.T) {
	big := `{"data":[{"id":"m","pad":"` + strings.Repeat("x", 8<<20) + `"}]}`
	client := &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(big)), Header: http.Header{}, Request: r}, nil
	})}
	if _, e := Discover(context.Background(), Config{"custom", "http://127.0.0.1:3425/v1", ""}, client); e == nil || !strings.Contains(e.Error(), "over limit") {
		t.Fatalf("oversized body admitted: %v", e)
	}
}
