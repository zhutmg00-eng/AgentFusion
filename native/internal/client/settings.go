package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Settings mirrors GET / PUT /api/settings (src/api/server.js settingsView).
// The API key is write-only: the server never returns it, only
// APIKeyConfigured and CredentialPersistence ("os", "session", "none").
type Settings struct {
	Model                 string `json:"model"`
	Provider              string `json:"provider"`
	GatewayURL            string `json:"gateway_url"`
	APIKeyConfigured      bool   `json:"api_key_configured"`
	CredentialPersistence string `json:"credential_persistence"`
	WorkspaceRoot         string `json:"workspace_root"`
	DataRoot              string `json:"data_root"`
	Kernel                string `json:"kernel"`
	KernelVersion         string `json:"kernel_version"`
	Version               string `json:"version"`
	Theme                 string `json:"theme"`
	// Aux 是辅助模型配置块（aux.* 键）。Node 侧未就绪时为 nil，界面按「未配置」处理：
	// 标题回退本地短标题、回顾与复盘关闭。
	Aux *AuxSettings `json:"aux"`
}

// AuxRecapConfig 是 /api/settings 里 aux.recap 的时间参数（毫秒与小时）。
type AuxRecapConfig struct {
	IdleDelayMs          int     `json:"idleDelayMs,omitempty"`
	DisplayIntervalHours float64 `json:"displayIntervalHours,omitempty"`
}

// AuxUsageTotals 是 aux.usage.spent / reserved 的用量汇总。
type AuxUsageTotals struct {
	Input  int      `json:"input"`
	Output int      `json:"output"`
	Cost   *float64 `json:"cost"`
	Calls  int      `json:"calls"`
}

// AuxUsageSnapshot 是 /api/settings 里 aux.usage 的当日预算快照。
type AuxUsageSnapshot struct {
	Day        string         `json:"day"`
	Reserved   AuxUsageTotals `json:"reserved"`
	Spent      AuxUsageTotals `json:"spent"`
	MoneyLimit *float64       `json:"moneyLimit"`
	CostKnown  bool           `json:"costKnown"`
}

// AuxSettings 是 /api/settings 里的辅助模型配置（docs/product-update/03-aux-model.md §04），
// 与 Node 端 src/api/server.js normalizeAuxSettings 的真实 JSON 契约对齐（BUG-05），
// 同时保留对旧 snake_case 字段的解码兼容。
type AuxPricePair struct {
	Input  float64 `json:"inputPerMillion"`
	Output float64 `json:"outputPerMillion"`
}
type AuxSettings struct {
	Prices *AuxPricePair `json:"prices,omitempty"`
	// ModelID 是已验证的辅助模型 ID；空串表示未配置（零模型调用，回退本地）。
	ModelID string `json:"modelId"`
	// RecapEnabled 开启会话回顾；ReflectionEnabled 开启任务复盘（默认关）。
	RecapEnabled      bool `json:"recapEnabled"`
	ReflectionEnabled bool `json:"reflectionEnabled"`
	// Recap 携带回顾时间参数（idleDelayMs / displayIntervalHours）。
	Recap *AuxRecapConfig `json:"recap,omitempty"`
	// DailyCounts 是按用途的日预留调用次数（title / session_summary / reflection）。
	DailyCounts map[string]int `json:"dailyCounts,omitempty"`
	// MoneyLimit 为严格日金额上限（nil 表示不限制金额）。
	MoneyLimit *float64 `json:"moneyLimit"`
	// Usage 为服务端返回的当日预算使用快照（只读，PUT 时省略）。
	Usage *AuxUsageSnapshot `json:"usage,omitempty"`
}

// UnmarshalJSON 同时兼容 Node 规范 camelCase 与旧 snake_case 字段。
func (a *AuxSettings) UnmarshalJSON(data []byte) error {
	type alias AuxSettings
	var wire struct {
		alias
		LegacyModel      string `json:"model"`
		LegacyRecap      *bool  `json:"recap_enabled"`
		LegacyReflection *bool  `json:"reflection_enabled"`
		LegacyIdleMin    int    `json:"idle_delay_minutes"`
		LegacyHours      int    `json:"display_interval_hours"`
		LegacyTitles     int    `json:"daily_titles"`
		LegacySummaries  int    `json:"daily_summaries"`
		LegacyReflects   int    `json:"daily_reflections"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	*a = AuxSettings(wire.alias)
	if a.ModelID == "" && wire.LegacyModel != "" {
		a.ModelID = wire.LegacyModel
	}
	if wire.LegacyRecap != nil && !a.RecapEnabled {
		a.RecapEnabled = *wire.LegacyRecap
	}
	if wire.LegacyReflection != nil && !a.ReflectionEnabled {
		a.ReflectionEnabled = *wire.LegacyReflection
	}
	if a.Recap == nil && (wire.LegacyIdleMin > 0 || wire.LegacyHours > 0) {
		a.Recap = &AuxRecapConfig{}
	}
	if a.Recap != nil {
		if a.Recap.IdleDelayMs <= 0 && wire.LegacyIdleMin > 0 {
			a.Recap.IdleDelayMs = wire.LegacyIdleMin * 60 * 1000
		}
		if a.Recap.DisplayIntervalHours <= 0 && wire.LegacyHours > 0 {
			a.Recap.DisplayIntervalHours = float64(wire.LegacyHours)
		}
	}
	if a.DailyCounts == nil && (wire.LegacyTitles > 0 || wire.LegacySummaries > 0 || wire.LegacyReflects > 0) {
		a.DailyCounts = map[string]int{
			"title":           wire.LegacyTitles,
			"session_summary": wire.LegacySummaries,
			"reflection":      wire.LegacyReflects,
		}
	}
	return nil
}

// UpdateSettingsRequest is the PUT /api/settings body.
//
// Pointer fields distinguish omitted from empty:
//   - APIKey == nil: keep the stored key untouched
//   - *APIKey == "": clear the stored key
//   - *APIKey != "": save or replace the key (never echoed, logged or put in errors)
type UpdateSettingsRequest struct {
	Provider   *string `json:"provider,omitempty"`
	GatewayURL *string `json:"gateway_url,omitempty"`
	APIKey     *string `json:"api_key,omitempty"`
	Model      *string `json:"model,omitempty"`
	Theme      *string `json:"theme,omitempty"`
	// Aux 是辅助模型配置块（aux.* 键）；nil 表示不改。与 Node 侧约定：PUT /api/settings
	// 接受 {aux:{...}} 整块覆盖，返回完整 settings。
	Aux *AuxSettings `json:"aux,omitempty"`
}

// String redacts APIKey so %v / %+v can never leak a secret into logs.
func (r UpdateSettingsRequest) String() string {
	keyState := "<omitted>"
	if r.APIKey != nil {
		if *r.APIKey == "" {
			keyState = "<clear>"
		} else {
			keyState = "<redacted>"
		}
	}
	return fmt.Sprintf("UpdateSettingsRequest{provider:%s gateway_url:%s model:%s api_key:%s}",
		ptrPreview(r.Provider), ptrPreview(r.GatewayURL), ptrPreview(r.Model), keyState)
}

// GoString keeps APIKey out of %#v output.
func (r UpdateSettingsRequest) GoString() string { return r.String() }

func ptrPreview(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return fmt.Sprintf("%q", *p)
}

// Settings performs GET /api/settings.
func (c *Client) Settings(ctx context.Context) (*Settings, error) {
	body, err := c.Do(ctx, "GET", "/api/settings", nil)
	if err != nil {
		return nil, err
	}
	var out Settings
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, &Error{Kind: KindDecode, Op: "GET /api/settings", Err: err}
	}
	return &out, nil
}

// UpdateSettings performs PUT /api/settings and returns the authoritative
// settings snapshot from the server. Any secret in req.APIKey is scrubbed from
// error text if the request fails.
func (c *Client) UpdateSettings(ctx context.Context, req UpdateSettingsRequest) (*Settings, error) {
	secret := ""
	if req.APIKey != nil {
		secret = *req.APIKey
	}
	body, err := c.Do(ctx, "PUT", "/api/settings", req)
	if err != nil {
		return nil, scrubSecretError(err, secret)
	}
	var out Settings
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, scrubSecretError(&Error{Kind: KindDecode, Op: "PUT /api/settings", Err: err}, secret)
	}
	return &out, nil
}

// scrubSecretError ensures a write-only API key can never survive in an error
// string even if a misbehaving server or proxy echoed it back.
func scrubSecretError(err error, secret string) error {
	if err == nil || secret == "" {
		return err
	}
	var cerr *Error
	if errors.As(err, &cerr) {
		copied := *cerr
		copied.Body = strings.ReplaceAll(copied.Body, secret, "<secret>")
		copied.Op = strings.ReplaceAll(copied.Op, secret, "<secret>")
		if copied.Err != nil && strings.Contains(copied.Err.Error(), secret) {
			copied.Err = errors.New(strings.ReplaceAll(copied.Err.Error(), secret, "<secret>"))
		}
		return &copied
	}
	if strings.Contains(err.Error(), secret) {
		return errors.New(strings.ReplaceAll(err.Error(), secret, "<secret>"))
	}
	return err
}

// ModelEntry is one item in GET /api/models or POST /api/models/refresh.
type ModelEntry struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	DisplayName string   `json:"display_name,omitempty"`
	Source      string   `json:"source"`
	API         string   `json:"api"`
	Input       []string `json:"input,omitempty"`
}

// HasVision reports whether this model declares image/vision input capability.
func (m ModelEntry) HasVision() bool {
	for _, mod := range m.Input {
		s := strings.ToLower(strings.TrimSpace(mod))
		if s == "image" || s == "vision" || strings.HasPrefix(s, "image/") {
			return true
		}
	}
	return false
}

// ModelsResponse mirrors GET /api/models and POST /api/models/refresh.
type ModelsResponse struct {
	Object       string       `json:"object"`
	Data         []ModelEntry `json:"data"`
	CurrentModel string       `json:"current_model"`
	Provider     string       `json:"provider"`
	GatewayURL   string       `json:"gateway_url"`
	GatewayOK    bool         `json:"gateway_ok"`
	GatewayError string       `json:"gateway_error"`
	IsFallback   bool         `json:"is_fallback"`
}

// Models performs GET /api/models.
func (c *Client) Models(ctx context.Context) (*ModelsResponse, error) {
	body, err := c.Do(ctx, "GET", "/api/models", nil)
	if err != nil {
		return nil, err
	}
	var out ModelsResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, &Error{Kind: KindDecode, Op: "GET /api/models", Err: err}
	}
	return &out, nil
}

// RefreshModels performs POST /api/models/refresh to re-probe the configured
// gateway and return the refreshed model catalog.
func (c *Client) RefreshModels(ctx context.Context) (*ModelsResponse, error) {
	body, err := c.Do(ctx, "POST", "/api/models/refresh", map[string]any{})
	if err != nil {
		return nil, err
	}
	var out ModelsResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, &Error{Kind: KindDecode, Op: "POST /api/models/refresh", Err: err}
	}
	return &out, nil
}

// VerifyModelResult mirrors POST /api/models/verify.
type VerifyModelResult struct {
	OK      bool   `json:"ok"`
	Model   string `json:"model"`
	Message string `json:"message"`
	Error   string `json:"error"`
}

// VerifyModel performs POST /api/models/verify for a manual model ID.
// This invokes a live completion on the server and may consume quota.
func (c *Client) VerifyModel(ctx context.Context, model string) (*VerifyModelResult, error) {
	model = strings.TrimSpace(model)
	if model == "" {
		return nil, &Error{Kind: KindInvalidRequest, Op: "POST /api/models/verify", Err: errors.New("模型 ID 不能为空")}
	}
	body, err := c.Do(ctx, "POST", "/api/models/verify", map[string]any{"model": model})
	if err != nil {
		return nil, err
	}
	var out VerifyModelResult
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, &Error{Kind: KindDecode, Op: "POST /api/models/verify", Err: err}
	}
	return &out, nil
}

// ApprovalModeResult mirrors GET / PUT /api/approval/mode.
type ApprovalModeResult struct {
	ReviewUnavailable bool   `json:"review_unavailable,omitempty"`
	ReviewModel       string `json:"review_model,omitempty"`
	OK                bool   `json:"ok"`
	Mode              string `json:"mode"`
	Error             string `json:"error"`
}

// ApprovalMode performs GET /api/approval/mode.
func (c *Client) ApprovalMode(ctx context.Context) (*ApprovalModeResult, error) {
	body, err := c.Do(ctx, "GET", "/api/approval/mode", nil)
	if err != nil {
		return nil, err
	}
	var out ApprovalModeResult
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, &Error{Kind: KindDecode, Op: "GET /api/approval/mode", Err: err}
	}
	out.OK = true
	return &out, nil
}

// SetApprovalMode saves the mode and, for assist, an explicit reviewer.
func (c *Client) SetApprovalMode(ctx context.Context, mode string, reviewer ...string) (*ApprovalModeResult, error) {
	mode = strings.TrimSpace(mode)
	if mode == "" {
		return nil, &Error{Kind: KindInvalidRequest, Op: "PUT /api/approval/mode", Err: errors.New("审批模式不能为空")}
	}
	payload := map[string]any{"mode": mode, "by": "user"}
	if mode == "assist" {
		if len(reviewer) != 1 || strings.TrimSpace(reviewer[0]) == "" {
			return nil, &Error{Kind: KindInvalidRequest, Op: "PUT /api/approval/mode", Err: errors.New("请选择审批模型")}
		}
		payload["review_model"] = strings.TrimSpace(reviewer[0])
	}
	body, err := c.Do(ctx, "PUT", "/api/approval/mode", payload)
	if err != nil {
		return nil, err
	}
	var out ApprovalModeResult
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, &Error{Kind: KindDecode, Op: "PUT /api/approval/mode", Err: err}
	}
	return &out, nil
}

// ApprovalAuditEntry is one row of GET /api/approvals/audit.
type ApprovalAuditEntry struct {
	ID        string `json:"id"`
	Tool      string `json:"tool"`
	Decision  string `json:"decision"`
	Scope     string `json:"scope"`
	By        string `json:"by"`
	Reason    string `json:"reason"`
	SessionID string `json:"session_id"`
	RoomID    string `json:"room_id"`
	TS        string `json:"ts"`
}

// ApprovalsAudit performs GET /api/approvals/audit.
func (c *Client) ApprovalsAudit(ctx context.Context) ([]ApprovalAuditEntry, error) {
	body, err := c.Do(ctx, "GET", "/api/approvals/audit", nil)
	if err != nil {
		return nil, err
	}
	var out struct {
		Audit []ApprovalAuditEntry `json:"audit"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, &Error{Kind: KindDecode, Op: "GET /api/approvals/audit", Err: err}
	}
	return out.Audit, nil
}

// UpdateStatus mirrors GET /api/update/status.
type UpdateStatus struct {
	Status         string  `json:"status"`
	CurrentVersion string  `json:"current_version"`
	LatestVersion  *string `json:"latest_version"`
	ReleaseURL     string  `json:"release_url"`
	CheckedAt      *string `json:"checked_at"`
	Stale          bool    `json:"stale"`
}

// UpdateStatus performs GET /api/update/status (with ?refresh=1 when refresh is true).
func (c *Client) UpdateStatus(ctx context.Context, refresh bool) (*UpdateStatus, error) {
	path := "/api/update/status"
	if refresh {
		path += "?refresh=1"
	}
	body, err := c.Do(ctx, "GET", path, nil)
	if err != nil {
		return nil, err
	}
	var out UpdateStatus
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, &Error{Kind: KindDecode, Op: "GET " + path, Err: err}
	}
	return &out, nil
}

// Preset mirrors one entry in GET /api/presets (src/harness/presets.js).
type Preset struct {
	Key            string   `json:"key"`
	Label          string   `json:"label"`
	Tagline        string   `json:"tagline"`
	Description    string   `json:"description"`
	ReadOnly       bool     `json:"read_only"`
	AllowSubagents bool     `json:"allow_subagents"`
	Subagents      []string `json:"subagents"`
}

// PresetsResponse mirrors GET /api/presets.
type PresetsResponse struct {
	Presets       []Preset `json:"presets"`
	DefaultPreset string   `json:"default_preset"`
}

// Presets performs GET /api/presets.
func (c *Client) Presets(ctx context.Context) (*PresetsResponse, error) {
	body, err := c.Do(ctx, "GET", "/api/presets", nil)
	if err != nil {
		return nil, err
	}
	var out PresetsResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, &Error{Kind: KindDecode, Op: "GET /api/presets", Err: err}
	}
	return &out, nil
}
