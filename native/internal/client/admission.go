package client

import (
	"context"
	"errors"
)

type admissionKey struct{}

func WithAdmission(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, admissionKey{}, id)
}
func (c *Client) ReserveAdmission(ctx context.Context, scope string) (string, error) {
	var out struct {
		ID string `json:"admission_id"`
	}
	if err := c.DoJSON(ctx, "POST", "/api/session-admission", map[string]string{"scope": scope}, &out); err != nil {
		return "", err
	}
	if len(out.ID) != 48 {
		return "", errors.New("服务未返回准入凭据")
	}
	return out.ID, nil
}
func (c *Client) CancelAdmission(ctx context.Context, id string) (string, error) {
	var out struct {
		State string `json:"state"`
	}
	if err := c.DoJSON(ctx, "POST", "/api/session-admission/cancel", map[string]string{"admission_id": id}, &out); err != nil {
		return "", err
	}
	return out.State, nil
}
