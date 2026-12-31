package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
)

// 产物端点（src/api/server.js ROUTES.artifacts*；docs/product-update/02-artifacts.md）。
// 浏览、切换项目、刷新、搜索与缩略图回填都是零模型调用：这里只有元数据与本地文件读取。

// Artifact 是一份成果的元数据（artManager.describeArtifact）。AvailableVersion 是
// 可用版本：当前版文件丢失时回落到上一版（Fallback=true），没有任何可用版本时为 0——
// 首页与项目页不会返回这种成果（服务端直接隐藏），只有会话视图才可能带出。
type Artifact struct {
	ArtifactID       string  `json:"artifact_id"`
	ProjectID        *string `json:"project_id"`
	ProjectName      string  `json:"project_name"`
	SessionID        string  `json:"session_id"`
	SessionTitle     string  `json:"session_title"`
	FileID           string  `json:"file_id"`
	Path             string  `json:"path"`
	Title            string  `json:"title"`
	Type             string  `json:"type"`
	Status           string  `json:"status"`
	Source           string  `json:"source"`
	Description      string  `json:"description"`
	CurrentVersion   int     `json:"current_version"`
	VersionCount     int     `json:"version_count"`
	CreatedAt        string  `json:"created_at"`
	UpdatedAt        string  `json:"updated_at"`
	LastDeliveredAt  string  `json:"last_delivered_at"`
	Available        bool    `json:"available"`
	AvailableVersion int     `json:"available_version"`
	AvailableStorage *string `json:"available_storage"`
	Fallback         bool    `json:"fallback"`
}

// ArtifactGroup 是首页一个项目的分组：项目名 + 有效成果总数 + 最近三份。
type ArtifactGroup struct {
	ProjectID   string     `json:"project_id"`
	ProjectName string     `json:"project_name"`
	Total       int        `json:"total"`
	Latest      []Artifact `json:"latest"`
}

// ArtifactsHome 是 GET /api/artifacts。Unassigned* 是留在对话里、尚未归入项目的成果计数
// （不进全局视图，只报数）。
type ArtifactsHome struct {
	Groups              []ArtifactGroup `json:"groups"`
	UnassignedCount     int             `json:"unassigned_count"`
	UnassignedAvailable int             `json:"unassigned_available"`
}

// Artifacts performs GET /api/artifacts（首页分组）。
func (c *Client) Artifacts(ctx context.Context) (*ArtifactsHome, error) {
	body, err := c.Do(ctx, "GET", "/api/artifacts", nil)
	if err != nil {
		return nil, err
	}
	var out ArtifactsHome
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, &Error{Kind: KindDecode, Op: "GET /api/artifacts", Err: err}
	}
	return &out, nil
}

// ArtifactsProjectPage 是 GET /api/artifacts/project/:id 的项目分页。
type ArtifactsProjectPage struct {
	Project   json.RawMessage `json:"project"`
	Total     int             `json:"total"`
	Offset    int             `json:"offset"`
	Limit     int             `json:"limit"`
	HasMore   bool            `json:"has_more"`
	Artifacts []Artifact      `json:"artifacts"`
}

// ProjectName 从项目分页的 project 对象里取名字；没有或解析失败返回空串。
func (p *ArtifactsProjectPage) ProjectName() string {
	if p == nil || len(p.Project) == 0 {
		return ""
	}
	var obj struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if json.Unmarshal(p.Project, &obj) != nil {
		return ""
	}
	return obj.Name
}

// ProjectArtifacts performs GET /api/artifacts/project/:id。
func (c *Client) ProjectArtifacts(ctx context.Context, projectID string, offset, limit int, q string) (*ArtifactsProjectPage, error) {
	if strings.TrimSpace(projectID) == "" {
		return nil, &Error{Kind: KindInvalidRequest, Op: "GET /api/artifacts/project", Err: errors.New("项目 id 不能为空")}
	}
	path := "/api/artifacts/project/" + url.PathEscape(projectID) +
		fmt.Sprintf("?offset=%d&limit=%d", max(offset, 0), clampInt(limit, 1, 200))
	if q = strings.TrimSpace(q); q != "" {
		path += "&q=" + url.QueryEscape(q)
	}
	body, err := c.Do(ctx, "GET", path, nil)
	if err != nil {
		return nil, err
	}
	var out ArtifactsProjectPage
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, &Error{Kind: KindDecode, Op: "GET /api/artifacts/project", Err: err}
	}
	return &out, nil
}

// ArtifactVersion 是一个不可变版本（app.store.listArtifactVersions）。
type ArtifactVersion struct {
	ArtifactID  string `json:"artifact_id"`
	Version     int    `json:"version"`
	TurnID      string `json:"turn_id"`
	Seq         int    `json:"seq"`
	MessageSeq  int    `json:"message_seq"`
	Storage     string `json:"storage"`
	StoragePath string `json:"storage_path"`
	Path        string `json:"path"`
	ContentHash string `json:"content_hash"`
	Size        int64  `json:"size"`
	Note        string `json:"note"`
	CreatedAt   string `json:"created_at"`
}

// ArtifactVersions 是 GET /api/artifacts/:id/versions。
type ArtifactVersions struct {
	Artifact Artifact          `json:"artifact"`
	Versions []ArtifactVersion `json:"versions"`
}

// ArtifactVersions performs GET /api/artifacts/:id/versions.
func (c *Client) ArtifactVersions(ctx context.Context, artifactID string) (*ArtifactVersions, error) {
	path, err := artifactPath(artifactID, "/versions")
	if err != nil {
		return nil, err
	}
	body, err := c.Do(ctx, "GET", path, nil)
	if err != nil {
		return nil, err
	}
	var out ArtifactVersions
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, &Error{Kind: KindDecode, Op: "GET " + path, Err: err}
	}
	return &out, nil
}

// ArtifactPreview 是 GET /api/artifacts/:id/preview?version= 的结果。Binary 为真时
// Content 为空（图片、压缩包等不走文本预览）；Truncated 为真表示只截取了开头。
type ArtifactPreview struct {
	Artifact         Artifact        `json:"artifact"`
	ArtifactID       string          `json:"artifact_id"`
	Title            string          `json:"title"`
	Type             string          `json:"type"`
	SessionID        string          `json:"session_id"`
	SessionTitle     string          `json:"session_title"`
	ProjectID        *string         `json:"project_id"`
	Version          ArtifactVersion `json:"version"`
	AvailableVersion int             `json:"available_version"`
	Fallback         bool            `json:"fallback"`
	Notice           string          `json:"notice"`
	Storage          string          `json:"storage"`
	Binary           bool            `json:"binary"`
	Truncated        bool            `json:"truncated"`
	Content          string          `json:"content"`
}

// ArtifactPreview performs GET /api/artifacts/:id/preview；version 为 0 时读可用版本
// （丢失时由服务端回落上一版并带 Fallback/Notice）。
func (c *Client) ArtifactPreview(ctx context.Context, artifactID string, version int) (*ArtifactPreview, error) {
	path, err := artifactPath(artifactID, "/preview")
	if err != nil {
		return nil, err
	}
	if version > 0 {
		path += "?version=" + url.QueryEscape(fmt.Sprint(version))
	}
	body, err := c.Do(ctx, "GET", path, nil)
	if err != nil {
		return nil, err
	}
	var out ArtifactPreview
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, &Error{Kind: KindDecode, Op: "GET " + path, Err: err}
	}
	return &out, nil
}

// maxRawArtifactBytes 限制一次缩略图读取：图片类成果按需解码，超过 16 MB 的不回填
// （缺省文件图标仍能打开，不阻塞页面）。client.Do 自身有 8 MB 的 JSON 上限，这里
// 单独放宽到图片范围并复用同一套鉴权与错误处理。
const maxRawArtifactBytes = 16 << 20

// ArtifactRaw performs GET /api/artifacts/:id/raw?version= 并返回原始字节
// （缩略图回填）。失败或超过大小时返回错误，调用方按「无缩略图」处理。
func (c *Client) ArtifactRaw(ctx context.Context, artifactID string, version int) ([]byte, error) {
	body, err := c.PreviewStream(ctx, "", artifactID, version)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	data, err := io.ReadAll(io.LimitReader(body, maxRawArtifactBytes+1))
	if err != nil {
		return nil, &Error{Kind: KindNetwork, Op: "GET artifact raw", Err: err}
	}
	if len(data) > maxRawArtifactBytes {
		return nil, &Error{Kind: KindDecode, Op: "GET artifact raw", Err: errors.New("成果文件过大，不生成缩略图")}
	}
	return data, nil
}

// PreviewStream keeps versioned artifacts separate from session file IDs.
// The caller owns the body, including on cancellation during decoding.
func (c *Client) PreviewStream(ctx context.Context, session, id string, version int) (io.ReadCloser, error) {
	var path string
	if session == "" {
		var err error
		path, err = artifactPath(id, "/raw")
		if err != nil {
			return nil, err
		}
		if version > 0 {
			path += "?version=" + fmt.Sprint(version)
		}
	} else {
		for _, v := range []string{session, id} {
			if v == "" || v == "." || v == ".." || strings.ContainsAny(v, "/\\") {
				return nil, &Error{Kind: KindInvalidRequest, Op: "GET session file"}
			}
		}
		path = "/api/sessions/" + url.PathEscape(session) + "/artifacts/" + url.PathEscape(id) + "/raw"
	}
	req, err := c.NewRequest(ctx, "GET", path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/octet-stream, image/*, */*")
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return nil, transportError(opName(req), req, err)
	}
	if err := errorForResponse(opName(req), resp, c.Token); err != nil {
		resp.Body.Close()
		return nil, err
	}
	return resp.Body, nil
}

// ArtifactRemove performs DELETE /api/artifacts/:id（从项目产物移除，保留会话文件与历史版本）。
func (c *Client) ArtifactRemove(ctx context.Context, artifactID string) error {
	path, err := artifactPath(artifactID, "")
	if err != nil {
		return err
	}
	_, err = c.Do(ctx, "DELETE", path, map[string]any{"reason": "user_removed"})
	return err
}

// ArtifactClaimBody 是 POST /api/artifacts/:id/claim 的请求体：归入某个项目（ProjectID
// 为 nil 表示解除归属）。
type ArtifactClaimBody struct {
	ProjectID *string `json:"project_id"`
}

// ArtifactClaim performs POST /api/artifacts/:id/claim（归入项目）。
func (c *Client) ArtifactClaim(ctx context.Context, artifactID string, body ArtifactClaimBody) (*Artifact, error) {
	path, err := artifactPath(artifactID, "/claim")
	if err != nil {
		return nil, err
	}
	raw, err := c.Do(ctx, "POST", path, body)
	if err != nil {
		return nil, err
	}
	// 服务端返回 {ok, artifact} 或直接是 artifact；两种都接受。
	var out Artifact
	if json.Unmarshal(raw, &out) != nil || out.ArtifactID == "" {
		var wrapped struct {
			Artifact *Artifact `json:"artifact"`
		}
		if err := json.Unmarshal(raw, &wrapped); err != nil {
			return nil, &Error{Kind: KindDecode, Op: "POST " + path, Err: err}
		}
		if wrapped.Artifact == nil {
			return nil, &Error{Kind: KindDecode, Op: "POST " + path, Err: errors.New("归入响应缺少 artifact")}
		}
		return wrapped.Artifact, nil
	}
	return &out, nil
}

// artifactPath 拒绝空 ID 与路径穿越片段，再拼出产物端点路径。
func artifactPath(artifactID, suffix string) (string, error) {
	id := strings.TrimSpace(artifactID)
	if id == "" || strings.ContainsAny(id, "/\\") || id == "." || id == ".." {
		return "", &Error{Kind: KindInvalidRequest, Op: "GET /api/artifacts", Err: errors.New("成果 id 不能为空")}
	}
	return "/api/artifacts/" + url.PathEscape(id) + suffix, nil
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
