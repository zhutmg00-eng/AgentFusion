package client

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strconv"
)

/* ----------------------------------------------------------- AF01: Images */

// ImageInput is one PNG/JPEG image attachment sent on POST /api/sessions or
// POST /api/sessions/:id/messages.
type ImageInput struct {
	Name       string `json:"name"`
	MimeType   string `json:"mime_type,omitempty"`
	DataBase64 string `json:"data_base64"`
}

// MessageImage is one persisted user image attachment stored in Message.Meta.
type MessageImage struct {
	FileID      string `json:"file_id"`
	Name        string `json:"name"`
	Path        string `json:"path"`
	MimeType    string `json:"mime_type"`
	Bytes       int    `json:"bytes"`
	Width       int    `json:"width"`
	Height      int    `json:"height"`
	SHA256      string `json:"sha256"`
	SentToModel bool   `json:"sent_to_model"`
}

// VisionRequiredConflict is the typed 409 payload when images are sent to a text-only model.
type VisionRequiredConflict struct {
	Error        string       `json:"error"`
	Code         string       `json:"code"`
	Model        string       `json:"model"`
	VisionModels []ModelEntry `json:"vision_models"`
}

// ParseVisionConflict extracts a VISION_MODEL_REQUIRED conflict from a client error.
func ParseVisionConflict(err error) (*VisionRequiredConflict, bool) {
	var ce *Error
	if !errors.As(err, &ce) || ce.Status != 409 || len(ce.RawBody) == 0 {
		return nil, false
	}
	var out VisionRequiredConflict
	if json.Unmarshal(ce.RawBody, &out) != nil || out.Code != "VISION_MODEL_REQUIRED" {
		return nil, false
	}
	return &out, true
}

/* ------------------------------------------------------- AF02: References */

// ReferenceCandidate is one item returned by GET /api/references/search.
type ReferenceCandidate struct {
	ID             string `json:"id"`
	Kind           string `json:"kind"` // project_file | session_file | artifact
	Name           string `json:"name"`
	Dir            string `json:"dir"`
	Path           string `json:"path"`
	DisplayPath    string `json:"display_path"`
	DuplicateName  bool   `json:"duplicate_name"`
	Size           int    `json:"size"`
	FileID         string `json:"file_id,omitempty"`
	ArtifactID     string `json:"artifact_id,omitempty"`
	Version        int    `json:"version,omitempty"`
	CurrentVersion int    `json:"current_version,omitempty"`
	IsLatest       bool   `json:"is_latest,omitempty"`
	Title          string `json:"title,omitempty"`
	Format         string `json:"format,omitempty"`
	ContentHash    string `json:"content_hash,omitempty"`
	IsText         bool   `json:"is_text,omitempty"`
}

type ReferenceSearchResponse struct {
	Query string               `json:"query"`
	Items []ReferenceCandidate `json:"items"`
}

// ReferenceInput is one `@` material reference sent on create/message/resolve.
type ReferenceInput struct {
	Kind                string `json:"kind"`
	Path                string `json:"path,omitempty"`
	FileID              string `json:"file_id,omitempty"`
	ArtifactID          string `json:"artifact_id,omitempty"`
	Version             int    `json:"version,omitempty"`
	StartLine           int    `json:"start_line,omitempty"`
	EndLine             int    `json:"end_line,omitempty"`
	ExpectedContentHash string `json:"expected_content_hash,omitempty"`
	ExpectedFileHash    string `json:"expected_file_hash,omitempty"`
}

// ResolvedReference is both the POST /api/references/resolve result and the
// persisted reference metadata stored inside user Message.Meta.
type ResolvedReference struct {
	ID               string `json:"id"`
	Kind             string `json:"kind"`
	Label            string `json:"label"`
	Path             string `json:"path"`
	DisplayPath      string `json:"display_path"`
	Name             string `json:"name"`
	Dir              string `json:"dir"`
	FileID           string `json:"file_id,omitempty"`
	ArtifactID       string `json:"artifact_id,omitempty"`
	Version          int    `json:"version,omitempty"`
	CurrentVersion   int    `json:"current_version,omitempty"`
	Title            string `json:"title,omitempty"`
	StartLine        int    `json:"start_line,omitempty"`
	EndLine          int    `json:"end_line,omitempty"`
	LineCount        int    `json:"line_count,omitempty"`
	TotalLines       int    `json:"total_lines,omitempty"`
	ContentHash      string `json:"content_hash"`
	FileHash         string `json:"file_hash"`
	Bytes            int    `json:"bytes"`
	ExcerptTruncated bool   `json:"excerpt_truncated"`
	Preview          string `json:"preview,omitempty"`
	Stale            bool   `json:"stale,omitempty"`
}

type ReferenceResolveResponse struct {
	References []ResolvedReference `json:"references"`
}

type StaleReferenceInfo struct {
	Index               int    `json:"index"`
	Kind                string `json:"kind"`
	Path                string `json:"path"`
	StartLine           int    `json:"start_line,omitempty"`
	EndLine             int    `json:"end_line,omitempty"`
	Reason              string `json:"reason"`
	Message             string `json:"message"`
	ExpectedContentHash string `json:"expected_content_hash"`
	CurrentContentHash  string `json:"current_content_hash"`
	CurrentFileHash     string `json:"current_file_hash"`
	CurrentTotalLines   int    `json:"current_total_lines"`
	CurrentPreview      string `json:"current_preview"`
}

type StaleReferenceConflict struct {
	Error           string               `json:"error"`
	Code            string               `json:"code"`
	StaleReferences []StaleReferenceInfo `json:"stale_references"`
}

// ParseStaleReferenceConflict extracts a REFERENCE_STALE conflict from a client error.
func ParseStaleReferenceConflict(err error) (*StaleReferenceConflict, bool) {
	var ce *Error
	if !errors.As(err, &ce) || ce.Status != 409 || len(ce.RawBody) == 0 {
		return nil, false
	}
	var out StaleReferenceConflict
	if json.Unmarshal(ce.RawBody, &out) != nil || out.Code != "REFERENCE_STALE" {
		return nil, false
	}
	return &out, true
}

// SearchReferences performs GET /api/references/search.
func (c *Client) SearchReferences(ctx context.Context, projectID, sessionID, query string, limit int) (*ReferenceSearchResponse, error) {
	q := url.Values{}
	if projectID != "" {
		q.Set("project_id", projectID)
	}
	if sessionID != "" {
		q.Set("session_id", sessionID)
	}
	if query != "" {
		q.Set("q", query)
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	path := "/api/references/search"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	var out ReferenceSearchResponse
	if err := c.DoJSON(ctx, "GET", path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ResolveReferences performs POST /api/references/resolve.
func (c *Client) ResolveReferences(ctx context.Context, projectID, sessionID string, refs []ReferenceInput) (*ReferenceResolveResponse, error) {
	payload := map[string]any{"references": refs}
	if projectID != "" {
		payload["project_id"] = projectID
	}
	if sessionID != "" {
		payload["session_id"] = sessionID
	}
	var out ReferenceResolveResponse
	if err := c.DoJSON(ctx, "POST", "/api/references/resolve", payload, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SendMessageOptions carries optional AF01/AF02 fields for POST /api/sessions/:id/messages.
type SendMessageOptions struct {
	Content       string
	Markdown      string
	ThinkingLevel string
	ReadOnly      any
	Images        []ImageInput
	ImagePolicy   string
	Model         string
	References    []ReferenceInput
	ConfirmStale  bool
}

// SendMessageFull performs POST /api/sessions/:id/messages with optional images,
// model override, image policy, and `@` references.
func (c *Client) SendMessageFull(ctx context.Context, sessionID string, opts SendMessageOptions) (*SendMessageResult, error) {
	if sessionID == "" {
		return nil, &Error{Kind: KindInvalidRequest, Op: "POST /api/sessions", Err: errEmptySessionID}
	}
	payload := map[string]any{"content": opts.Content}
	if opts.Markdown != "" {
		payload["markdown_input"] = opts.Markdown
	}
	if opts.ThinkingLevel != "" {
		payload["thinking_level"] = opts.ThinkingLevel
	}
	if opts.ReadOnly != nil {
		payload["read_only"] = opts.ReadOnly
	}
	if len(opts.Images) > 0 {
		payload["images"] = opts.Images
	}
	if opts.ImagePolicy != "" {
		payload["image_policy"] = opts.ImagePolicy
	}
	if opts.Model != "" {
		payload["model"] = opts.Model
	}
	if len(opts.References) > 0 {
		payload["references"] = opts.References
	}
	if opts.ConfirmStale {
		payload["confirm_stale"] = true
	}
	return c.postMessage(ctx, sessionID, payload)
}

/* ----------------------------------------------------- AF03: Turn Changes */

type DiffLine struct {
	Type    string `json:"type"` // context | add | del
	OldLine *int   `json:"old_line"`
	NewLine *int   `json:"new_line"`
	Text    string `json:"text"`
}

type DiffHunk struct {
	OldStart int        `json:"old_start"`
	OldCount int        `json:"old_count"`
	NewStart int        `json:"new_start"`
	NewCount int        `json:"new_count"`
	Header   string     `json:"header"`
	Lines    []DiffLine `json:"lines"`
}

type TurnChangeEntry struct {
	ID               string     `json:"id"`
	Path             string     `json:"path"`
	OutsideRoot      bool       `json:"outside_root"`
	ChangeType       string     `json:"change_type"` // added | modified | deleted
	Attribution      string     `json:"attribution"` // controlled | unattributed
	AttributionLabel string     `json:"attribution_label"`
	Tools            []string   `json:"tools"`
	MixedAttribution bool       `json:"mixed_attribution"`
	Binary           bool       `json:"binary"`
	TooLarge         bool       `json:"too_large"`
	Incomplete       bool       `json:"incomplete"`
	DiffStatus       string     `json:"diff_status"` // ok | binary | too_large | baseline_unavailable | incomplete
	StatusNote       string     `json:"status_note"`
	Reason           string     `json:"reason"`
	OldSize          int        `json:"old_size"`
	NewSize          int        `json:"new_size"`
	Additions        int        `json:"additions"`
	Deletions        int        `json:"deletions"`
	HunkCount        int        `json:"hunk_count"`
	Hunks            []DiffHunk `json:"hunks,omitempty"`
}

type TurnChangeSummary struct {
	TurnID            string   `json:"turn_id"`
	CaptureStatus     string   `json:"capture_status"` // complete | partial | unavailable
	SummaryState      string   `json:"summary_state"`  // has_changes | no_changes | incomplete
	ControlledCount   int      `json:"controlled_count"`
	UnattributedCount int      `json:"unattributed_count"`
	Warnings          []string `json:"warnings"`
	TurnStatus        string   `json:"turn_status"`
	IsGit             bool     `json:"is_git"`
}

type TurnChangeRecord struct {
	ID                string            `json:"id"`
	SessionID         string            `json:"session_id"`
	TurnID            string            `json:"turn_id"`
	MessageSeq        *int              `json:"message_seq"`
	IsGit             bool              `json:"is_git"`
	TurnStatus        string            `json:"turn_status"`
	CaptureStatus     string            `json:"capture_status"`
	SummaryState      string            `json:"summary_state"`
	ControlledCount   int               `json:"controlled_count"`
	UnattributedCount int               `json:"unattributed_count"`
	Warnings          []string          `json:"warnings"`
	CreatedAt         int64             `json:"created_at"`
	Entries           []TurnChangeEntry `json:"entries"`
}

type SessionChangesResponse struct {
	SessionID string             `json:"session_id"`
	Latest    *TurnChangeRecord  `json:"latest"`
	Turns     []TurnChangeRecord `json:"turns"`
}

type TurnChangeDiffResponse struct {
	SessionID     string          `json:"session_id"`
	TurnID        string          `json:"turn_id"`
	CaptureStatus string          `json:"capture_status"`
	SummaryState  string          `json:"summary_state"`
	Warnings      []string        `json:"warnings"`
	Entry         TurnChangeEntry `json:"entry"`
}

// SessionChanges performs GET /api/sessions/:id/changes.
func (c *Client) SessionChanges(ctx context.Context, sessionID string, limit int) (*SessionChangesResponse, error) {
	if sessionID == "" {
		return nil, &Error{Kind: KindInvalidRequest, Op: "GET /changes", Err: errEmptySessionID}
	}
	path := "/api/sessions/" + url.PathEscape(sessionID) + "/changes"
	if limit > 0 {
		path += "?limit=" + strconv.Itoa(limit)
	}
	var out SessionChangesResponse
	if err := c.DoJSON(ctx, "GET", path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// TurnChangeDiff performs GET /api/sessions/:id/changes/:turnId/diff.
func (c *Client) TurnChangeDiff(ctx context.Context, sessionID, turnID, entryID, relPath string) (*TurnChangeDiffResponse, error) {
	if sessionID == "" || turnID == "" {
		return nil, &Error{Kind: KindInvalidRequest, Op: "GET /changes/diff", Err: errEmptySessionID}
	}
	q := url.Values{}
	if entryID != "" {
		q.Set("entry_id", entryID)
	}
	if relPath != "" {
		q.Set("path", relPath)
	}
	path := "/api/sessions/" + url.PathEscape(sessionID) + "/changes/" + url.PathEscape(turnID) + "/diff"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	var out TurnChangeDiffResponse
	if err := c.DoJSON(ctx, "GET", path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

/* -------------------------------------------------- AF04: Goal Checklist */

type GoalEvidence struct {
	ID            string `json:"id"`
	Kind          string `json:"kind"` // test_result | artifact_version | source
	Summary       string `json:"summary"`
	Command       string `json:"command,omitempty"`
	ExitCode      *int   `json:"exit_code,omitempty"`
	OutputExcerpt string `json:"output_excerpt,omitempty"`
	ArtifactID    string `json:"artifact_id,omitempty"`
	Version       int    `json:"version,omitempty"`
	Title         string `json:"title,omitempty"`
	Path          string `json:"path,omitempty"`
	URL           string `json:"url,omitempty"`
	LineRange     string `json:"line_range,omitempty"`
	Stale         bool   `json:"stale"`
	StaleReason   string `json:"stale_reason"`
	ValidForPass  bool   `json:"valid_for_pass"`
}

type GoalCriterion struct {
	ID                 string         `json:"id"`
	Description        string         `json:"description"`
	Source             string         `json:"source"`
	Status             string         `json:"status"` // pending | passed | failed | blocked
	Stale              bool           `json:"stale"`
	Reason             string         `json:"reason"`
	Evidence           []GoalEvidence `json:"evidence"`
	ValidEvidenceCount int            `json:"valid_evidence_count"`
}

type GoalProgress struct {
	ContractStatus string `json:"contract_status"`
	PlanDraftOnly  bool   `json:"plan_draft_only"`
	Total          int    `json:"total"`
	Passed         int    `json:"passed"`
	Failed         int    `json:"failed"`
	Blocked        int    `json:"blocked"`
	Pending        int    `json:"pending"`
	Stale          int    `json:"stale"`
	Label          string `json:"label"`
	AllPassed      bool   `json:"all_passed"`
}

type GoalChecklist struct {
	ContractStatus string          `json:"contract_status"`
	PlanDraftOnly  bool            `json:"plan_draft_only"`
	PlanArtifactID string          `json:"plan_artifact_id,omitempty"`
	PlanVersion    int             `json:"plan_version,omitempty"`
	Total          int             `json:"total"`
	Passed         int             `json:"passed"`
	Failed         int             `json:"failed"`
	Blocked        int             `json:"blocked"`
	Pending        int             `json:"pending"`
	Stale          int             `json:"stale"`
	Label          string          `json:"label"`
	AllPassed      bool            `json:"all_passed"`
	Items          []GoalCriterion `json:"items"`
}

type SessionGoalResponse struct {
	SessionID string         `json:"session_id"`
	GoalMode  bool           `json:"goal_mode"`
	PlanMode  bool           `json:"plan_mode"`
	Checklist *GoalChecklist `json:"checklist"`
}

// SessionGoal performs GET /api/sessions/:id/goal.
func (c *Client) SessionGoal(ctx context.Context, sessionID string) (*SessionGoalResponse, error) {
	if sessionID == "" {
		return nil, &Error{Kind: KindInvalidRequest, Op: "GET /goal", Err: errEmptySessionID}
	}
	var out SessionGoalResponse
	if err := c.DoJSON(ctx, "GET", "/api/sessions/"+url.PathEscape(sessionID)+"/goal", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RevalidateGoalCriterion performs POST /api/sessions/:id/goal/criteria/:criterionId/revalidate.
func (c *Client) RevalidateGoalCriterion(ctx context.Context, sessionID, criterionID, reason string) (*GoalChecklist, error) {
	if sessionID == "" || criterionID == "" {
		return nil, &Error{Kind: KindInvalidRequest, Op: "POST /goal/revalidate", Err: errEmptySessionID}
	}
	path := "/api/sessions/" + url.PathEscape(sessionID) + "/goal/criteria/" + url.PathEscape(criterionID) + "/revalidate"
	var resp struct {
		Checklist *GoalChecklist `json:"checklist"`
	}
	if err := c.DoJSON(ctx, "POST", path, map[string]string{"reason": reason}, &resp); err != nil {
		return nil, err
	}
	return resp.Checklist, nil
}
