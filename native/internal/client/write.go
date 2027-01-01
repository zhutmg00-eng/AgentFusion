package client

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
)

// Project is one bound project from GET /api/projects.
type Project struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	RootPath    string `json:"root_path"`
	Description string `json:"description"`
	Active      bool   `json:"active"`
	Exists      *bool  `json:"exists"`
	GitBranch   string `json:"git_branch"`
}

// ProjectList is the GET /api/projects envelope.
type ProjectList struct {
	Projects        []Project `json:"projects"`
	ActiveProjectID *string   `json:"active_project_id"`
}

// Projects performs GET /api/projects.
func (c *Client) Projects(ctx context.Context) (*ProjectList, error) {
	body, err := c.Do(ctx, "GET", "/api/projects", nil)
	if err != nil {
		return nil, err
	}
	var out ProjectList
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, &Error{Kind: KindDecode, Op: "GET /api/projects", Err: err}
	}
	return &out, nil
}

// CreateProjectRequest is the POST /api/projects body when binding an existing
// local folder as a project. The service validates the folder (absolute path,
// existing directory, readable and writable), reuses an already-registered
// root_path (200 + existed) or registers a new one (201), and activates it.
type CreateProjectRequest struct {
	RootPath string `json:"root_path"`
	// Activate defaults to true server-side when omitted; send it explicitly.
	Activate bool `json:"activate"`
}

// CreateProjectResult is the POST /api/projects response: 201 for a newly
// registered project, 200 with Existed=true when the same folder was already
// a project (the existing project is returned and activated instead).
type CreateProjectResult struct {
	Project         Project `json:"project"`
	ActiveProjectID *string `json:"active_project_id"`
	Existed         bool    `json:"existed"`
}

// CreateProject performs POST /api/projects {root_path, activate} to bind an
// existing local folder as a project. The caller opens the folder picker; the
// service rejects invalid or unreadable folders with a clear message.
func (c *Client) CreateProject(ctx context.Context, rootPath string) (*CreateProjectResult, error) {
	if strings.TrimSpace(rootPath) == "" {
		return nil, &Error{Kind: KindInvalidRequest, Op: "POST /api/projects", Err: errors.New("文件夹路径不能为空")}
	}
	body, err := c.Do(ctx, "POST", "/api/projects", CreateProjectRequest{RootPath: rootPath, Activate: true})
	if err != nil {
		return nil, err
	}
	var out CreateProjectResult
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, &Error{Kind: KindDecode, Op: "POST /api/projects", Err: err}
	}
	return &out, nil
}

// AnswerAsk performs POST /api/sessions/:id/asks/:askId/answer: injects the
// user's reply into the suspended turn (06-interactive-paradigms.md §1).
func (c *Client) AnswerAsk(ctx context.Context, sessionID, askID, text string) error {
	if sessionID == "" {
		return &Error{Kind: KindInvalidRequest, Op: "POST /asks/answer", Err: errEmptySessionID}
	}
	if askID == "" {
		return &Error{Kind: KindInvalidRequest, Op: "POST /asks/answer", Err: errors.New("提问 id 不能为空")}
	}
	if strings.TrimSpace(text) == "" {
		return &Error{Kind: KindInvalidRequest, Op: "POST /asks/answer", Err: errors.New("回答不能为空")}
	}
	path := "/api/sessions/" + url.PathEscape(sessionID) + "/asks/" + url.PathEscape(askID) + "/answer"
	_, err := c.Do(ctx, "POST", path, map[string]string{"text": text})
	return err
}

// ProjectRef is the project_id field of a create request.
//
//	omitted   (nil pointer)  -> the service binds the active project
//	ProjectRef{Value: "p1"}  -> bind that project
//	ProjectRef{}             -> explicit null, i.e. unbind (DESKTOP_PROTOCOL §4)
type ProjectRef struct {
	Value string
}

// MarshalJSON writes the id, or JSON null when the value is empty.
func (p ProjectRef) MarshalJSON() ([]byte, error) {
	if p.Value == "" {
		return []byte("null"), nil
	}
	return json.Marshal(p.Value)
}

// Input is one optional input file of a create request: at most three, each a
// UTF-8 text of at most 100 KiB with a txt/md/csv/json/yaml/yml/log extension.
type Input struct {
	Name    string `json:"name"`
	Content string `json:"content"`
}

// CreateSessionRequest is the POST /api/sessions body (docs/API.md).
type CreateSessionRequest struct {
	// Prompt can be omitted for a Markdown-only task or when AllowEmpty is set.
	Prompt   string `json:"prompt,omitempty"`
	Markdown string `json:"markdown_input,omitempty"`
	// Preset is the task mode; empty omits the field so the service uses its
	// default preset.
	Preset string `json:"preset,omitempty"`
	Title  string `json:"title,omitempty"`
	// ProjectID omits the field when nil so the service keeps its active
	// project; ProjectRef{} sends an explicit null to unbind.
	ProjectID     *ProjectRef `json:"project_id,omitempty"`
	ThinkingLevel string      `json:"thinking_level,omitempty"`
	// RequestID is 32 lowercase hex characters. Repeating the same immutable
	// request with the same id returns the existing session (200).
	RequestID  string  `json:"request_id,omitempty"`
	SessionID  string  `json:"session_id,omitempty"`
	AllowEmpty bool    `json:"allow_empty,omitempty"`
	Inputs     []Input `json:"inputs,omitempty"`
	// AF01 / AF02: image attachments, text-only model policy, model override, and `@` references.
	Images       []ImageInput     `json:"images,omitempty"`
	ImagePolicy  string           `json:"image_policy,omitempty"`
	Model        string           `json:"model,omitempty"`
	References   []ReferenceInput `json:"references,omitempty"`
	ConfirmStale bool             `json:"confirm_stale,omitempty"`
	// ReadOnly 是创建时的只读范围：""（省略，保持默认）、"turn"（仅首轮只读）或
	// "session"（会话只读持久化）。服务端对 turn 仅作用于首轮，不持久化到 settings。
	ReadOnly string `json:"read_only,omitempty"`
	// Settings 是可选的会话设置对象（POST /api/sessions 原样转交 harness）。
	Settings *CreateSessionSettings `json:"settings,omitempty"`
}

// CreateSessionSettings is the optional `settings` object of a create request.
// The service normalizes read_only: "session" persists into the session
// settings and is enforced server-side for the whole conversation.
type CreateSessionSettings struct {
	PlanMode bool   `json:"plan_mode,omitempty"`
	GoalMode bool   `json:"goal_mode,omitempty"`
	ReadOnly string `json:"read_only,omitempty"`
}

// CreateSession performs POST /api/sessions. Both 201 (created) and 200 (the
// same request_id already existed) return the session snapshot.
func (c *Client) CreateSession(ctx context.Context, req CreateSessionRequest) (*Session, error) {
	body, err := c.Do(ctx, "POST", "/api/sessions", req)
	if err != nil {
		return nil, err
	}
	var out Session
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, &Error{Kind: KindDecode, Op: "POST /api/sessions", Err: err}
	}
	return &out, nil
}

// SendMessageResult is the 202 response of POST /api/sessions/:id/messages.
type SendMessageResult struct {
	Status    string          `json:"status"`
	SessionID string          `json:"session_id"`
	Message   json.RawMessage `json:"message"`
	Session   *Session        `json:"session,omitempty"`
}

// Steer targets a specific running turn. A conflict must never start a new one.
func (c *Client) Steer(ctx context.Context, sessionID, turnID, content string) error {
	if sessionID == "" || turnID == "" {
		return &Error{Kind: KindInvalidRequest, Op: "POST /steer", Err: errors.New("缺少运行中的回合")}
	}
	path := "/api/sessions/" + url.PathEscape(sessionID) + "/steer"
	_, err := c.Do(ctx, "POST", path, map[string]string{"turn_id": turnID, "content": content})
	return err
}

// SendMessage performs POST /api/sessions/:id/messages without overriding the
// session's read-only policy (read_only omitted).
func (c *Client) SendMessage(ctx context.Context, sessionID, content, markdown, thinkingLevel string) (*SendMessageResult, error) {
	return c.SendMessageScoped(ctx, sessionID, content, markdown, thinkingLevel, nil)
}

// SendMessageScoped performs POST /api/sessions/:id/messages with an optional
// read_only contract field:
//   - nil: omit read_only (preserve existing session policy)
//   - "turn" / "session": enforce read-only for this turn or whole session
//   - false / "off": explicitly disable closeable session read-only
func (c *Client) SendMessageScoped(ctx context.Context, sessionID, content, markdown, thinkingLevel string, readOnly any) (*SendMessageResult, error) {
	if sessionID == "" {
		return nil, &Error{Kind: KindInvalidRequest, Op: "POST /api/sessions", Err: errEmptySessionID}
	}
	payload := map[string]any{"content": content}
	if markdown != "" {
		payload["markdown_input"] = markdown
	}
	if thinkingLevel != "" {
		payload["thinking_level"] = thinkingLevel
	}
	if readOnly != nil {
		payload["read_only"] = readOnly
	}
	return c.postMessage(ctx, sessionID, payload)
}

// ApprovePlan binds the execution request to the plan version actually reviewed.
func (c *Client) ApprovePlan(ctx context.Context, sessionID string, binding ReviewBinding) (*SendMessageResult, error) {
	if sessionID == "" || binding.ArtifactID == "" || binding.Version < 1 {
		return nil, &Error{Kind: KindInvalidRequest, Op: "approve_plan", Err: errors.New("缺少待批准计划或版本")}
	}
	return c.postMessage(ctx, sessionID, map[string]any{
		"content":      "已批准《计划.md》，请按计划执行。",
		"approve_plan": binding,
	})
}

func (c *Client) postMessage(ctx context.Context, sessionID string, payload map[string]any) (*SendMessageResult, error) {
	path := "/api/sessions/" + url.PathEscape(sessionID) + "/messages"
	body, err := c.Do(ctx, "POST", path, payload)
	if err != nil {
		return nil, err
	}
	var out SendMessageResult
	if len(body) > 0 {
		if err := json.Unmarshal(body, &out); err != nil {
			return nil, &Error{Kind: KindDecode, Op: "POST " + path, Err: err}
		}
	}
	return &out, nil
}

// SetSessionReadOnly performs PATCH /api/sessions/:id {read_only} to toggle or
// explicitly close session-level read-only ("session" or false).
func (c *Client) SetSessionReadOnly(ctx context.Context, sessionID string, readOnly any) (*Session, error) {
	if sessionID == "" {
		return nil, &Error{Kind: KindInvalidRequest, Op: "PATCH /api/sessions", Err: errEmptySessionID}
	}
	path := "/api/sessions/" + url.PathEscape(sessionID)
	body, err := c.Do(ctx, "PATCH", path, map[string]any{"read_only": readOnly})
	if err != nil {
		return nil, err
	}
	var out Session
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, &Error{Kind: KindDecode, Op: "PATCH " + path, Err: err}
	}
	return &out, nil
}

// AbortResult is the POST /api/sessions/:id/abort response.
type AbortResult struct {
	OK        bool   `json:"ok"`
	SessionID string `json:"session_id"`
	// Aborted reports whether the request actually stopped a running turn.
	Aborted bool `json:"aborted"`
}

// Abort performs POST /api/sessions/:id/abort. turnID guards against stopping a
// turn that started after the caller read the snapshot; an empty turnID omits
// the field and aborts whatever runs now, so callers must resolve the turn
// first (MYGO_DESKTOP §4).
func (c *Client) Abort(ctx context.Context, sessionID, turnID string) (*AbortResult, error) {
	if sessionID == "" {
		return nil, &Error{Kind: KindInvalidRequest, Op: "POST /api/sessions", Err: errEmptySessionID}
	}
	payload := map[string]any{}
	if turnID != "" {
		payload["turn_id"] = turnID
	}
	path := "/api/sessions/" + url.PathEscape(sessionID) + "/abort"
	body, err := c.Do(ctx, "POST", path, payload)
	if err != nil {
		return nil, err
	}
	var out AbortResult
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, &Error{Kind: KindDecode, Op: "POST " + path, Err: err}
	}
	return &out, nil
}

// Accept performs POST /api/sessions/:id/accept and returns the accepted
// snapshot. A task that has not finished comes back as a 409 conflict.
func (c *Client) Accept(ctx context.Context, sessionID string) (*Session, error) {
	return c.AcceptVersion(ctx, sessionID, "", 0)
}

func (c *Client) AcceptVersion(ctx context.Context, sessionID, artifactID string, version int) (*Session, error) {
	if sessionID == "" {
		return nil, &Error{Kind: KindInvalidRequest, Op: "POST /api/sessions", Err: errEmptySessionID}
	}
	path := "/api/sessions/" + url.PathEscape(sessionID) + "/accept"
	payload := map[string]any{"expected_no_artifact": artifactID == "" && version == 0}
	if artifactID != "" && version > 0 {
		payload["artifact_id"] = artifactID
		payload["version"] = version
	}
	body, err := c.Do(ctx, "POST", path, payload)
	if err != nil {
		return nil, err
	}
	var out Session
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, &Error{Kind: KindDecode, Op: "POST " + path, Err: err}
	}
	return &out, nil
}

// DeleteSession performs DELETE /api/sessions/:id, removing the session, its
// messages, task file records and subagent run records on the server.
func (c *Client) DeleteSession(ctx context.Context, sessionID string) error {
	if sessionID == "" {
		return &Error{Kind: KindInvalidRequest, Op: "DELETE /api/sessions", Err: errEmptySessionID}
	}
	path := "/api/sessions/" + url.PathEscape(sessionID)
	_, err := c.Do(ctx, "DELETE", path, nil)
	return err
}

// RenameSession performs PATCH /api/sessions/:id {title} and returns the
// authoritative updated snapshot.
func (c *Client) RenameSession(ctx context.Context, sessionID, title string) (*Session, error) {
	if sessionID == "" {
		return nil, &Error{Kind: KindInvalidRequest, Op: "PATCH /api/sessions", Err: errEmptySessionID}
	}
	path := "/api/sessions/" + url.PathEscape(sessionID)
	body, err := c.Do(ctx, "PATCH", path, map[string]any{"title": title})
	if err != nil {
		return nil, err
	}
	var out Session
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, &Error{Kind: KindDecode, Op: "PATCH " + path, Err: err}
	}
	return &out, nil
}

// Approval decisions and scopes accepted by POST /api/approvals/:id
// (src/approval.js resolve()).
const (
	// DecisionAllow approves the request; DecisionDeny refuses it.
	DecisionAllow = "allow"
	DecisionDeny  = "deny"

	// ScopeOnce allows this call only, ScopeSession the rest of the session
	// and ScopeAlways every future match of the same pattern.
	ScopeOnce    = "once"
	ScopeSession = "session"
	ScopeAlways  = "always"
)

// ApprovalDecisionResult is the POST /api/approvals/:id response. A rejected
// decision (unknown id, already resolved, invalid scope) is a 409 whose body
// carries ok=false and the reason; the caller must not replay it.
type ApprovalDecisionResult struct {
	OK       bool            `json:"ok"`
	Error    string          `json:"error"`
	Status   string          `json:"status"`
	Approval json.RawMessage `json:"approval"`
}

// DecideApproval performs POST /api/approvals/:id with decision allow/deny,
// scope once/session/always and the actor ("user" when empty).
func (c *Client) DecideApproval(ctx context.Context, id, decision, scope, by string) (*ApprovalDecisionResult, error) {
	if id == "" {
		return nil, &Error{Kind: KindInvalidRequest, Op: "POST /api/approvals", Err: errors.New("审批 id 不能为空")}
	}
	if scope == "" {
		scope = ScopeOnce
	}
	if by == "" {
		by = "user"
	}
	payload := map[string]any{"decision": decision, "scope": scope, "by": by}
	path := "/api/approvals/" + url.PathEscape(id)
	body, err := c.Do(ctx, "POST", path, payload)
	if err != nil {
		return nil, err
	}
	var out ApprovalDecisionResult
	if len(body) > 0 {
		if err := json.Unmarshal(body, &out); err != nil {
			return nil, &Error{Kind: KindDecode, Op: "POST " + path, Err: err}
		}
	}
	return &out, nil
}

// ContextMember is one member of the GET /api/sessions/:id/context report.
type ContextMember struct {
	BotID               string  `json:"bot_id"`
	Model               string  `json:"model"`
	ContextWindowTokens int     `json:"context_window_tokens"`
	InputTokens         int     `json:"input_tokens"`
	OutputTokens        int     `json:"output_tokens"`
	UsagePct            float64 `json:"usage_pct"`
	Compactions         int     `json:"compactions"`
	UpdatedAt           string  `json:"updated_at"`
}

// SessionContextReport is the GET /api/sessions/:id/context response. Source is
// "unavailable" when the session has no measured request yet.
type SessionContextReport struct {
	SessionID string          `json:"session_id"`
	Source    string          `json:"source"`
	Members   []ContextMember `json:"members"`
}

// SessionContext performs GET /api/sessions/:id/context.
func (c *Client) SessionContext(ctx context.Context, sessionID string) (*SessionContextReport, error) {
	if sessionID == "" {
		return nil, &Error{Kind: KindInvalidRequest, Op: "GET /api/sessions", Err: errEmptySessionID}
	}
	path := "/api/sessions/" + url.PathEscape(sessionID) + "/context"
	body, err := c.Do(ctx, "GET", path, nil)
	if err != nil {
		return nil, err
	}
	var out SessionContextReport
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, &Error{Kind: KindDecode, Op: "GET " + path, Err: err}
	}
	return &out, nil
}

// SessionFiles performs GET /api/sessions/:id/files.
func (c *Client) SessionFiles(ctx context.Context, sessionID string) ([]File, error) {
	if sessionID == "" {
		return nil, &Error{Kind: KindInvalidRequest, Op: "GET /api/sessions", Err: errEmptySessionID}
	}
	path := "/api/sessions/" + url.PathEscape(sessionID) + "/files"
	body, err := c.Do(ctx, "GET", path, nil)
	if err != nil {
		return nil, err
	}
	var out struct {
		Files []File `json:"files"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, &Error{Kind: KindDecode, Op: "GET " + path, Err: err}
	}
	return out.Files, nil
}

// IsConflict reports whether err is a 409 from the service (a busy session, an
// unfinished task, an already resolved approval).
func IsConflict(err error) bool {
	var cerr *Error
	return errors.As(err, &cerr) && cerr.Kind == KindConflict
}

// IsUnauthorized reports whether err is the desktop gate rejecting the token.
func IsUnauthorized(err error) bool {
	var cerr *Error
	return errors.As(err, &cerr) && cerr.Kind == KindUnauthorized
}
