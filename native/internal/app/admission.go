package app

import (
	"agentfusion/native/internal/client"
	"context"
	"errors"
)

type admissionAPI interface {
	ReserveAdmission(context.Context, string) (string, error)
	CancelAdmission(context.Context, string) (string, error)
}
type pendingAdmission struct {
	key, target, token string
	cancelRequested    bool
	api                admissionAPI
}

func withAdmission[T any](c *Controller, ctx context.Context, api API, target, scope string, send func(context.Context) (T, error)) (T, error) {
	var zero T
	a, ok := api.(admissionAPI)
	c.mu.Lock()
	if !ok || c.health == nil || c.health.Gateway.AdmissionProtocol != 1 {
		c.mu.Unlock()
		return send(ctx)
	}
	if c.admission != nil {
		c.mu.Unlock()
		return zero, errors.New("当前提交尚未完成")
	}
	p := &pendingAdmission{key: newRequestID(), target: target, api: a}
	c.admission = p
	c.mu.Unlock()
	c.postToMain(func() {
		c.mu.Lock()
		live := c.admission == p
		c.mu.Unlock()
		if live {
			c.model.AdmissionTarget.Set(target)
			c.model.AdmissionAttempt.Set(p.key)
		}
	})
	defer func() {
		c.mu.Lock()
		if c.admission == p {
			c.admission = nil
		}
		c.mu.Unlock()
		c.postToMain(func() {
			if c.model.AdmissionAttempt.Peek() == p.key {
				c.model.AdmissionAttempt.Set("")
				c.model.AdmissionTarget.Set("")
			}
		})
	}()
	id, err := a.ReserveAdmission(ctx, scope)
	if err != nil {
		return zero, err
	}
	c.mu.Lock()
	p.token = id
	stop := p.cancelRequested
	c.mu.Unlock()
	if stop {
		c.finishAdmissionCancel(p, id)
		return zero, errors.New("已取消本次提交，未发送任务")
	}
	// Cancellation may beat the POST on the wire: the server has already
	// acknowledged reserve, so either ordering acts on the same attempt.
	return send(client.WithAdmission(ctx, id))
}
func (c *Controller) cancelAdmission(key string) {
	c.mu.Lock()
	p := c.admission
	if p == nil || p.key != key || p.cancelRequested {
		c.mu.Unlock()
		return
	}
	p.cancelRequested = true
	id := p.token
	c.mu.Unlock()
	if id != "" {
		go c.finishAdmissionCancel(p, id)
	}
}
func (c *Controller) finishAdmissionCancel(p *pendingAdmission, id string) {
	ctx, cancel := c.reqCtx()
	defer cancel()
	state, err := p.api.CancelAdmission(ctx, id)
	msg := "未能确认这次提交是否已停止，请刷新核对；不会自动重发。"
	if err == nil {
		switch state {
		case "cancelled":
			msg = "已取消本次提交。"
		case "stopped":
			msg = "已停止本次提交对应的回合。"
		case "settled":
			msg = "本次提交已结束，未停止其他回合。"
		}
	}
	c.postToMain(func() {
		c.mu.Lock()
		newer := c.admission != nil && c.admission != p
		c.mu.Unlock()
		if !newer && c.model.Selected.Peek() == p.target {
			if p.target == "" {
				c.model.NewTaskError.Set(msg)
			} else {
				c.model.SessionNotice.Set(msg)
			}
		}
	})
}
