package gateway

import (
	"context"
	"strings"
)

type OnceResult struct {
	OK                           bool
	Text, Reason, Model, Message string
	Usage                        Obj
	Retryable                    bool
	Code                         any
}

func (g *Gateway) GenerateOnce(ctx context.Context, request Obj) (OnceResult, error) {
	var r OnceResult
	var b strings.Builder
	err := g.Stream(ctx, request, func(e Obj) error {
		switch e["type"] {
		case "start":
			r.Model, _ = e["model"].(string)
		case "text_delta":
			s, _ := e["delta"].(string)
			b.WriteString(s)
		case "usage":
			r.Usage, _ = e["usage"].(Obj)
		case "error":
			r.Message, _ = e["message"].(string)
			r.Retryable, _ = e["retryable"].(bool)
			r.Code = e["code"]
		case "finish":
			r.OK = true
			m, _ := e["message"].(Obj)
			if u, ok := m["usage"].(Obj); ok {
				r.Usage = u
			}
			r.Reason, _ = m["stopReason"].(string)
			if r.Reason == "" {
				r.Reason, _ = e["reason"].(string)
			}
			if strings.TrimSpace(b.String()) == "" {
				b.Reset()
				switch content := m["content"].(type) {
				case string:
					b.WriteString(content)
				case []any:
					for _, v := range content {
						if o, ok := v.(Obj); ok && o["type"] == "text" {
							s, _ := o["text"].(string)
							b.WriteString(s)
						}
					}
				case []Obj:
					for _, o := range content {
						if o["type"] == "text" {
							s, _ := o["text"].(string)
							b.WriteString(s)
						}
					}
				}
			}
			r.Text = strings.TrimSpace(b.String())
		}
		return nil
	})
	return r, err
}
