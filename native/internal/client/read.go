package client

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
)

// Health mirrors GET /api/health (docs/API.md). The fields the native shell
// needs are typed; Wiring and Errors keep the raw nested blocks the About
// panel parses lazily.
type Health struct {
	Status        string          `json:"status"`
	Service       string          `json:"service"`
	Version       string          `json:"version"`
	Model         string          `json:"model"`
	DefaultModel  string          `json:"default_model"`
	DataRoot      string          `json:"data_root"`
	WorkspaceRoot string          `json:"workspace_root"`
	Kernel        string          `json:"kernel"`
	KernelVersion string          `json:"kernel_version"`
	Gateway       GatewayHealth   `json:"gateway"`
	Sessions      int             `json:"sessions"`
	Agents        int             `json:"agents"`
	Presets       int             `json:"presets"`
	SSEClients    int             `json:"sse_clients"`
	Requests      int             `json:"requests"`
	UptimeMS      int64           `json:"uptime_ms"`
	Wiring        json.RawMessage `json:"wiring"`
	Errors        json.RawMessage `json:"errors"`
}

// GatewayHealth is the nested gateway block of /api/health.
type GatewayHealth struct {
	AdmissionProtocol  int                       `json:"admission_protocol"`
	SessionCompute     string                    `json:"session_compute"`
	SessionOps         []string                  `json:"session_compute_ops"`
	ComputeLanes       map[string]map[string]int `json:"session_compute_lanes"`
	ComputeCalls       map[string]int            `json:"session_compute_calls"`
	FailedComputeCalls map[string]int            `json:"session_compute_failed"`
	ModelTransport     string                    `json:"model_transport"`
	CatalogTransport   string                    `json:"catalog_transport"`
	OK                 bool                      `json:"ok"`
	URL                string                    `json:"url"`
	Models             int                       `json:"models"`
	Error              string                    `json:"error"`
}

// Health performs GET /api/health. A 200 only proves the HTTP service is up:
// the caller must look at Gateway.OK, Wiring and Errors to know more.
func (c *Client) Health(ctx context.Context) (*Health, error) {
	body, err := c.Do(ctx, "GET", "/api/health", nil)
	if err != nil {
		return nil, err
	}
	var out Health
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, &Error{Kind: KindDecode, Op: "GET /api/health", Err: err}
	}
	return &out, nil
}

// Approval is one approval record from GET /api/approvals. The service spreads
// the row, so informational fields are typed and Input keeps the raw request
// payload the approval card summarizes.
type Approval struct {
	ID         string `json:"id"`
	Tool       string `json:"tool"`
	RoomID     string `json:"room_id"`
	SessionID  string `json:"session_id"`
	BotID      string `json:"bot_id"`
	Status     string `json:"status"`
	Decision   string `json:"decision"`
	Reason     string `json:"reason"`
	PatternKey string `json:"pattern_key"`
	TTLMS      int64  `json:"ttl_ms"`
	// ExpiresAt is the ISO timestamp after which the request lapses.
	ExpiresAt string          `json:"expires_at"`
	OnceOnly  bool            `json:"once_only"`
	Input     json.RawMessage `json:"input"`
}

// Approvals is the GET /api/approvals response envelope.
type Approvals struct {
	Approvals []Approval      `json:"approvals"`
	Mode      string          `json:"mode"`
	Stats     json.RawMessage `json:"stats"`
}

// Approvals performs GET /api/approvals (pending approvals by default).
func (c *Client) Approvals(ctx context.Context) (*Approvals, error) {
	body, err := c.Do(ctx, "GET", "/api/approvals", nil)
	if err != nil {
		return nil, err
	}
	var out Approvals
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, &Error{Kind: KindDecode, Op: "GET /api/approvals", Err: err}
	}
	return &out, nil
}

// Message is one persisted timeline message of a session snapshot.
type Message struct {
	SessionID string          `json:"session_id"`
	Seq       int             `json:"seq"`
	Speaker   string          `json:"speaker"`
	Kind      string          `json:"kind"`
	Content   string          `json:"content"`
	TS        string          `json:"ts"`
	Meta      json.RawMessage `json:"meta"`
}

// File is one task file record from a session snapshot.
type File struct {
	FileID      string   `json:"file_id"`
	Path        string   `json:"path"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Tags        []string `json:"tags"`
	UpdatedAt   string   `json:"updated_at"`
}

// Session is a session summary, also embedded in the full snapshot.
type ReviewBinding struct {
	ArtifactID string `json:"artifact_id"`
	Version    int    `json:"version"`
}
type Session struct {
	PendingReview *ReviewBinding `json:"pending_review"`
	PlanMode      bool           `json:"plan_mode"`
	GoalMode      bool           `json:"goal_mode"`
	PlanPending   bool           `json:"plan_pending"`
	SessionID     string         `json:"session_id"`
	ID            string         `json:"id"`
	Title         string         `json:"title"`
	Preset        string         `json:"preset"`
	PresetLabel   string         `json:"preset_label"`
	ProjectID     *string        `json:"project_id"`
	State         string         `json:"state"`
	Error         *string        `json:"error"`
	Busy          bool           `json:"busy"`
	ActiveTurnID  *string        `json:"active"`
	Model         *string        `json:"model"`
	CreatedAt     string         `json:"created_at"`
	UpdatedAt     string         `json:"updated_at"`
	LastMessageAt string         `json:"last_message_at"`
	MessageCount  int            `json:"message_count"`
	FileCount     int            `json:"file_count"`
	SubrunCount   int            `json:"subrun_count"`
	LastPreview   string         `json:"last_preview"`
	LastSpeaker   *string        `json:"last_speaker"`
	// ReadOnly 是随 summary 广播的当前只读范围：wire 形态是 false / null 或
	// "turn" / "session" / "preset"（src/harness/session.js summary()），布尔与
	// 字符串混用，所以用 RawMessage 接收，由 app/mapping.go 归一成范围字符串。
	ReadOnly json.RawMessage `json:"read_only"`
	// ProjectUnavailable 是已绑定但不可用的项目目录路径（null → 空串）。
	ProjectUnavailable string `json:"project_unavailable"`
	// PendingAsks 是模型 ask_user 挂起中的提问（06-interactive-paradigms.md §1）。
	PendingAsks []Ask `json:"pending_asks"`
	// AF03 / AF04: turn changes summary/list and Goal acceptance checklist.
	LatestTurnChanges *TurnChangeSummary `json:"latest_turn_changes,omitempty"`
	TurnChanges       []TurnChangeRecord `json:"turn_changes,omitempty"`
	GoalProgress      *GoalProgress      `json:"goal_progress,omitempty"`
	GoalChecklist     *GoalChecklist     `json:"goal_checklist,omitempty"`
	Swarm             *Swarm             `json:"swarm,omitempty"`
	Usage             json.RawMessage    `json:"usage"`
	Settings          json.RawMessage    `json:"settings"`
	Subagents         json.RawMessage    `json:"subagents"`
	Messages          []Message          `json:"messages"`
	Files             []File             `json:"files"`
	Subruns           json.RawMessage    `json:"subruns"`
}

// Ask 是一条挂起中的 ask_user 提问。
type Ask struct {
	ID        string   `json:"id"`
	Question  string   `json:"question"`
	Options   []string `json:"options"`
	CreatedAt string   `json:"created_at"`
}

// SessionList is the GET /api/sessions response envelope.
type SessionList struct {
	Sessions        []Session `json:"sessions"`
	ActiveProjectID *string   `json:"active_project_id"`
}

// Sessions performs GET /api/sessions, optionally filtered by project.
func (c *Client) Sessions(ctx context.Context, projectID string) (*SessionList, error) {
	path := "/api/sessions"
	if projectID != "" {
		path += "?project_id=" + url.QueryEscape(projectID)
	}
	body, err := c.Do(ctx, "GET", path, nil)
	if err != nil {
		return nil, err
	}
	var out SessionList
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, &Error{Kind: KindDecode, Op: "GET " + path, Err: err}
	}
	return &out, nil
}

// Session performs GET /api/sessions/:id and returns the full snapshot.
func (c *Client) Session(ctx context.Context, id string) (*Session, error) {
	if id == "" {
		return nil, &Error{Kind: KindInvalidRequest, Op: "GET /api/sessions", Err: errEmptySessionID}
	}
	path := "/api/sessions/" + url.PathEscape(id)
	body, err := c.Do(ctx, "GET", path, nil)
	if err != nil {
		return nil, err
	}
	var out Session
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, &Error{Kind: KindDecode, Op: "GET " + path, Err: err}
	}
	return &out, nil
}

// FilePreview reports file metadata and bounded text. Binary data uses the authenticated raw endpoint.
type FilePreview struct {
	Name      string `json:"name"`
	Size      int64  `json:"size"`
	SessionID string `json:"session_id"`
	FileID    string `json:"file_id"`
	Content   string `json:"content"`
	Binary    bool   `json:"binary"`
	Truncated bool   `json:"truncated"`
}

func (c *Client) FilePreview(ctx context.Context, sessionID, fileID string) (*FilePreview, error) {
	for _, id := range []string{sessionID, fileID} {
		if id == "" || id == "." || id == ".." {
			return nil, &Error{Kind: KindInvalidRequest, Op: "GET file preview"}
		}
	}
	path := "/api/sessions/" + url.PathEscape(sessionID) + "/files/" + url.PathEscape(fileID)
	body, err := c.Do(ctx, "GET", path, nil)
	if err != nil {
		return nil, err
	}
	var out FilePreview
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, &Error{Kind: KindDecode, Op: "GET " + path, Err: err}
	}
	if out.SessionID != sessionID || out.FileID != fileID {
		return nil, &Error{Kind: KindDecode, Op: "GET " + path, Err: errors.New("预览文件标识不匹配")}
	}
	return &out, nil
}

var errEmptySessionID = errors.New("会话 id 不能为空")
