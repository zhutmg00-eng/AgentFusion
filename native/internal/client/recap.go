package client

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
)

// 会话回顾与任务复盘端点（docs/product-update/03-aux-model.md §03；Wave 2 契约）。

// RecapItem 是回顾里的一个区块条目（src/auxmodel/recap.js normalizeItem）：
// Text 是正文；Ref 是依据的消息序号（0 = 没有）；Artifact 是引用的产物（ID 可空）；
// Source 为 "user"（用户明确安排）或 "suggested"（建议）。
type RecapItem struct {
	Text     string          `json:"text"`
	Ref      int             `json:"ref"`
	Source   string          `json:"source"`
	Artifact json.RawMessage `json:"artifact"`
}

// ArtifactRef 是条目引用的产物：ID、名称与版本（版本 0 = 未指定）。
type ArtifactRef struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Version int    `json:"version"`
}

// ArtifactOf 解析条目的产物引用；没有引用时返回 nil。
func (it RecapItem) ArtifactOf() *ArtifactRef {
	if len(it.Artifact) == 0 || string(it.Artifact) == "null" {
		return nil
	}
	var ref ArtifactRef
	if json.Unmarshal(it.Artifact, &ref) != nil {
		return nil
	}
	if ref.ID == "" && ref.Name == "" {
		return nil
	}
	return &ref
}

// RecapSections 是三个区块：已完成（必有证据）、待确认（可省略）、下一步（区分用户安排与建议）。
type RecapSections struct {
	Done    []RecapItem `json:"done"`
	Pending []RecapItem `json:"pending"`
	Next    []RecapItem `json:"next"`
}

// Recap 是一份已生成的回顾记录。
type Recap struct {
	ID           string        `json:"id"`
	Sections     RecapSections `json:"sections"`
	GeneratedAt  string        `json:"generatedAt"`
	GeneratedAtB string        `json:"generated_at"`
	CoveredSeq   int           `json:"coveredSeq"`
	CoveredSeqB  int           `json:"covered_seq"`
}

// Generated reports the generation timestamp, accepting either camelCase or
// snake_case from the server.
func (r Recap) Generated() string {
	if r.GeneratedAt != "" {
		return r.GeneratedAt
	}
	return r.GeneratedAtB
}

// Covered reports the last message seq the recap honestly covers.
func (r Recap) Covered() int {
	if r.CoveredSeq != 0 {
		return r.CoveredSeq
	}
	return r.CoveredSeqB
}

// SessionRecap 是 GET /api/sessions/:id/recap 的响应（契约见任务说明）：
// show=false 时 recap 为 null，fallback="last_reply" 表示提供「查看上次回复」入口。
type SessionRecap struct {
	Show           bool   `json:"show"`
	Reason         string `json:"reason"`
	Recap          *Recap `json:"recap"`
	Stale          bool   `json:"stale"`
	Fallback       string `json:"fallback"`
	NextStepDraft  string `json:"nextStepDraft"`
	NextStepDraftB string `json:"next_step_draft"`
}

// NextStep 返回「填入下一步」的草稿文本（兼容两种键名）。
func (r SessionRecap) NextStep() string {
	if r.NextStepDraft != "" {
		return r.NextStepDraft
	}
	return r.NextStepDraftB
}

// SessionRecap performs GET /api/sessions/:id/recap。这就是「真实打开」事件：
// 只在用户进入会话时调用，刷新、后台事件与标题更新都不得触发它。
func (c *Client) SessionRecap(ctx context.Context, sessionID string) (*SessionRecap, error) {
	if strings.TrimSpace(sessionID) == "" {
		return nil, &Error{Kind: KindInvalidRequest, Op: "GET /api/sessions/:id/recap", Err: errEmptySessionID}
	}
	path := "/api/sessions/" + url.PathEscape(sessionID) + "/recap"
	body, err := c.Do(ctx, "GET", path, nil)
	if err != nil {
		return nil, err
	}
	var out SessionRecap
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, &Error{Kind: KindDecode, Op: "GET " + path, Err: err}
	}
	return &out, nil
}

// ReflectionCandidate 是一条待确认的复盘候选（通知式提示 + 确认/驳回）。
type ReflectionCandidate struct {
	ID        string   `json:"id"`
	SessionID string   `json:"session_id"`
	TaskID    string   `json:"task_id"`
	Title     string   `json:"title"`
	Problem   string   `json:"problem"`
	Evidence  []string `json:"evidence"`
	Advice    string   `json:"advice"`
	Status    string   `json:"status"`
	CreatedAt string   `json:"created_at"`
}

// ReflectionConfirm performs POST /api/reflection/:id/confirm（候选成为长期记忆或技能提案）。
func (c *Client) ReflectionConfirm(ctx context.Context, id string) (*ReflectionCandidate, error) {
	return c.reflectionDecide(ctx, id, "confirm")
}

// ReflectionDismiss performs POST /api/reflection/:id/dismiss（驳回候选）。
func (c *Client) ReflectionDismiss(ctx context.Context, id string) (*ReflectionCandidate, error) {
	return c.reflectionDecide(ctx, id, "dismiss")
}

func (c *Client) reflectionDecide(ctx context.Context, id, action string) (*ReflectionCandidate, error) {
	if strings.TrimSpace(id) == "" {
		return nil, &Error{Kind: KindInvalidRequest, Op: "POST /api/reflection", Err: errors.New("复盘候选 id 不能为空")}
	}
	path := "/api/reflection/" + url.PathEscape(id) + "/" + action
	body, err := c.Do(ctx, "POST", path, map[string]any{})
	if err != nil {
		return nil, err
	}
	var out ReflectionCandidate
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, &Error{Kind: KindDecode, Op: "POST " + path, Err: err}
	}
	return &out, nil
}
