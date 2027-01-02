// 视图模型 · AF01（图片草稿与视觉模型选择）、AF02（@引用草稿与变更确认）、
// AF03（本轮项目改动与逐行对比）、AF04（Goal 验收清单与证据）。

package views

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"path/filepath"
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"
)

/* ----------------------------------------------------------- AF01: Images */

const (
	MaxDraftImages           = 4
	MaxDraftImageBytes       = 4 << 20    // 4 MiB per image
	MaxDraftImagesTotalBytes = 6 << 20    // 6 MiB total per message
	MaxImageSide             = 8192       // max width or height
	MaxImagePixels           = 25_000_000 // 25 megapixels max decoded pixels
	draftThumbMaxSide        = 160
)

// DraftImage is one validated PNG/JPEG screenshot or dropped image staged in a
// session or new-task draft before sending.
type DraftImage struct {
	ID       string
	Name     string
	MimeType string
	Bytes    int
	Width    int
	Height   int
	SHA256   string
	Data     []byte
	Thumb    *ui.Bitmap
}

// MessageImage is one persisted user image attachment rendered in chat_timeline.
type MessageImage struct {
	FileID      string
	Name        string
	MimeType    string
	Bytes       int
	Width       int
	Height      int
	SentToModel bool
}

// ImageLightbox shows an enlarged preview of a draft or persisted user image.
type ImageLightbox struct {
	Name      string
	Subtitle  string
	Bitmap    *ui.Bitmap
	SessionID string
	FileID    string
}

// VisionChoiceState prompts the user explicitly before sending images to a
// text-only model: switch to a vision model, send text only, or cancel keeping draft.
type VisionChoiceState struct {
	TargetModel  string
	VisionModels []ModelOption
	HasText      bool
	IsNewTask    bool
	NewTaskReq   NewTaskSubmit
	SubmitReq    MessageSubmit
}

// ValidateDraftImage checks PNG/JPEG magic bytes, byte limits, and header
// dimensions (preventing decompression bombs) purely in memory (no disk I/O),
// then decodes a scaled thumbnail bitmap for composer preview.
func ValidateDraftImage(name string, data []byte) (DraftImage, error) {
	if len(data) == 0 {
		return DraftImage{}, errors.New("图片内容为空")
	}
	if len(data) > MaxDraftImageBytes {
		return DraftImage{}, fmt.Errorf("单张图片超过 4 MB 限制（当前 %.1f MB）", float64(len(data))/(1024*1024))
	}
	var mimeType string
	switch {
	case len(data) >= 8 && bytes.Equal(data[:8], []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a}):
		mimeType = "image/png"
	case len(data) >= 3 && data[0] == 0xff && data[1] == 0xd8:
		mimeType = "image/jpeg"
	default:
		return DraftImage{}, errors.New("仅支持 PNG 或 JPEG 格式图片")
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return DraftImage{}, errors.New("无法解析图片尺寸，请检查图片是否损坏")
	}
	if cfg.Width > MaxImageSide || cfg.Height > MaxImageSide || int64(cfg.Width)*int64(cfg.Height) > MaxImagePixels {
		return DraftImage{}, fmt.Errorf("图片像素尺寸过大（%d×%d），超过 2500 万像素上限", cfg.Width, cfg.Height)
	}
	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	cleanName := strings.TrimSpace(filepath.Base(name))
	if cleanName == "" || cleanName == "." || cleanName == ".." {
		if mimeType == "image/jpeg" {
			cleanName = "screenshot.jpg"
		} else {
			cleanName = "screenshot.png"
		}
	}
	bmp, _ := ui.DecodeBitmapScaled(data, draftThumbMaxSide)
	copied := append([]byte(nil), data...)
	return DraftImage{
		ID:       digest[:12],
		Name:     cleanName,
		MimeType: mimeType,
		Bytes:    len(copied),
		Width:    cfg.Width,
		Height:   cfg.Height,
		SHA256:   digest,
		Data:     copied,
		Thumb:    bmp,
	}, nil
}

func draftImagesEqual(a, b []DraftImage) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].ID != b[i].ID || a[i].Name != b[i].Name || a[i].Bytes != b[i].Bytes || a[i].Width != b[i].Width || a[i].Height != b[i].Height {
			return false
		}
	}
	return true
}

/* ------------------------------------------------------- AF02: References */

// ReferenceCandidate is one searchable item in the `@` autocomplete menu.
type ReferenceCandidate struct {
	ID             string
	Kind           string // project_file | session_file | artifact
	Name           string
	Dir            string
	Path           string
	DisplayPath    string
	DuplicateName  bool
	Size           int
	FileID         string
	ArtifactID     string
	Version        int
	CurrentVersion int
	IsLatest       bool
	Title          string
	Format         string
	ContentHash    string
	IsText         bool
}

// DraftReference is one resolved `@` material reference staged in a draft.
type DraftReference struct {
	ID          string
	Kind        string // project_file | session_file | artifact
	Label       string
	Path        string
	DisplayPath string
	Name        string
	Dir         string
	FileID      string
	ArtifactID  string
	Version     int
	StartLine   int
	EndLine     int
	LineCount   int
	TotalLines  int
	ContentHash string
	FileHash    string
	Bytes       int
	Stale       bool
	StaleReason string
}

// MessageReference is one persisted reference shown on a sent user message.
type MessageReference struct {
	ID          string
	Kind        string
	Label       string
	Path        string
	DisplayPath string
	ArtifactID  string
	Version     int
	FileID      string
	StartLine   int
	EndLine     int
	LineCount   int
	ContentHash string
}

// StaleRefItem describes one modified/deleted reference returned by 409 REFERENCE_STALE.
type StaleRefItem struct {
	Path               string
	StartLine          int
	EndLine            int
	Reason             string
	Message            string
	CurrentContentHash string
	CurrentFileHash    string
}

// StaleRefNotice prompts the user to review & confirm changed files before sending.
type StaleRefNotice struct {
	Message    string
	Items      []StaleRefItem
	IsNewTask  bool
	NewTaskReq NewTaskSubmit
	SubmitReq  MessageSubmit
}

// MessageSubmit is the full follow-up submission payload (AF01 + AF02).
type MessageSubmit struct {
	Text         string
	Markdown     string
	Images       []DraftImage
	ImagePolicy  string // "" | "require_vision" | "strip_images" | "force_images"
	Model        string
	References   []DraftReference
	ConfirmStale bool
}

/* ----------------------------------------------------- AF03: Turn Changes */

type DiffLineView struct {
	Type    string // context | add | del
	OldLine int
	NewLine int
	Text    string
}

type DiffHunkView struct {
	Header string
	Lines  []DiffLineView
}

type TurnChangeItem struct {
	ID               string
	Path             string
	OutsideRoot      bool
	ChangeType       string // added | modified | deleted
	Attribution      string // controlled | unattributed
	AttributionLabel string
	Tools            []string
	MixedAttribution bool
	Binary           bool
	TooLarge         bool
	Incomplete       bool
	DiffStatus       string // ok | binary | too_large | baseline_unavailable | incomplete
	StatusNote       string
	Reason           string
	OldSize          int
	NewSize          int
	Additions        int
	Deletions        int
	HunkCount        int
}

type TurnChangeGroup struct {
	TurnID            string
	IsGit             bool
	TurnStatus        string
	CaptureStatus     string // complete | partial | unavailable
	SummaryState      string // has_changes | no_changes | incomplete
	ControlledCount   int
	UnattributedCount int
	Warnings          []string
	Entries           []TurnChangeItem
}

type DiffPreviewState struct {
	Open          bool
	Loading       bool
	Error         string
	SessionID     string
	TurnID        string
	Entry         TurnChangeItem
	Hunks         []DiffHunkView
	CaptureStatus string
	Warnings      []string
}

/* -------------------------------------------------- AF04: Goal Checklist */

type GoalEvidenceView struct {
	ID            string
	Kind          string // test_result | artifact_version | source
	Summary       string
	Command       string
	ExitCode      int
	HasExitCode   bool
	OutputExcerpt string
	ArtifactID    string
	Version       int
	Title         string
	Path          string
	URL           string
	LineRange     string
	Stale         bool
	StaleReason   string
	ValidForPass  bool
}

type GoalCriterionView struct {
	ID                 string
	Description        string
	Source             string
	Status             string // pending | passed | failed | blocked
	Stale              bool
	Reason             string
	Evidence           []GoalEvidenceView
	ValidEvidenceCount int
}

type GoalChecklistView struct {
	ContractStatus string
	PlanDraftOnly  bool
	PlanArtifactID string
	PlanVersion    int
	Total          int
	Passed         int
	Failed         int
	Blocked        int
	Pending        int
	Stale          int
	Label          string
	AllPassed      bool
	Items          []GoalCriterionView
}

/* ----------------------------------------- Model helpers for AF01–AF04 */

func (m *Model) setDraftError(msg string) {
	if m.Selected.Peek() == "" {
		m.NewTaskError.Set(msg)
	} else {
		m.SessionError.Set(msg)
	}
}

// AddDraftImage validates capacity/total size and appends an image to the
// active draft (new-task or current session), preserving it across session switches.
func (m *Model) AddDraftImage(img DraftImage) error {
	key := draftKey(m.Selected.Peek())
	cur := slices.Clone(m.DraftImages.Peek())
	if len(cur) >= MaxDraftImages {
		err := fmt.Errorf("单条消息最多附加 %d 张图片", MaxDraftImages)
		m.setDraftError(err.Error())
		return err
	}
	total := img.Bytes
	for _, existing := range cur {
		total += existing.Bytes
	}
	if total > MaxDraftImagesTotalBytes {
		err := errors.New("图片总大小超过 6 MB 限制，请先移除部分图片")
		m.setDraftError(err.Error())
		return err
	}
	// Make ID unique within draft if user pastes same image twice
	baseID := img.ID
	for suffix := 2; slices.ContainsFunc(cur, func(x DraftImage) bool { return x.ID == img.ID }); suffix++ {
		img.ID = fmt.Sprintf("%s-%d", baseID, suffix)
	}
	next := append(cur, img)
	m.draftImages[key] = next
	m.DraftImages.Set(next)
	m.setDraftError("")
	return nil
}

// RemoveDraftImage removes one staged image from the active draft.
func (m *Model) RemoveDraftImage(id string) {
	key := draftKey(m.Selected.Peek())
	cur := m.DraftImages.Peek()
	next := make([]DraftImage, 0, len(cur))
	for _, img := range cur {
		if img.ID != id {
			next = append(next, img)
		}
	}
	if len(next) == 0 {
		delete(m.draftImages, key)
		m.DraftImages.Set(nil)
		return
	}
	m.draftImages[key] = next
	m.DraftImages.Set(next)
}

// AddDraftRef appends or replaces a staged `@` reference on the active draft.
func (m *Model) AddDraftRef(ref DraftReference) error {
	key := draftKey(m.Selected.Peek())
	cur := slices.Clone(m.DraftRefs.Peek())
	if idx := slices.IndexFunc(cur, func(r DraftReference) bool { return r.ID == ref.ID }); idx >= 0 {
		cur[idx] = ref
		m.draftRefs[key] = cur
		m.DraftRefs.Set(cur)
		return nil
	}
	if len(cur) >= 8 {
		err := errors.New("单条消息最多引用 8 份材料")
		m.setDraftError(err.Error())
		return err
	}
	next := append(cur, ref)
	m.draftRefs[key] = next
	m.DraftRefs.Set(next)
	m.setDraftError("")
	return nil
}

// RemoveDraftRef removes one staged `@` reference from the active draft.
func (m *Model) RemoveDraftRef(id string) {
	key := draftKey(m.Selected.Peek())
	cur := m.DraftRefs.Peek()
	next := make([]DraftReference, 0, len(cur))
	for _, r := range cur {
		if r.ID != id {
			next = append(next, r)
		}
	}
	if len(next) == 0 {
		delete(m.draftRefs, key)
		m.DraftRefs.Set(nil)
		return
	}
	m.draftRefs[key] = next
	m.DraftRefs.Set(next)
}

// VisionModels lists available catalog models that declare vision support.
func (m *Model) VisionModels() []ModelOption {
	st := m.Settings.Peek()
	var out []ModelOption
	for _, opt := range st.Models {
		if opt.Vision {
			out = append(out, opt)
		}
	}
	return out
}

// TargetModelID returns the effective model ID for the active composer.
func (m *Model) TargetModelID(isNewTask bool) string {
	if !isNewTask {
		if d := m.Detail.Peek(); d != nil && strings.TrimSpace(d.Model) != "" {
			return strings.TrimSpace(d.Model)
		}
	}
	return strings.TrimSpace(m.Settings.Peek().Model)
}

// ModelKnownTextOnly reports true when the target model is present in the
// catalog and explicitly lacks vision capability.
func (m *Model) ModelKnownTextOnly(modelID string) bool {
	if modelID == "" {
		return false
	}
	for _, opt := range m.Settings.Peek().Models {
		if opt.ID == modelID {
			return !opt.Vision
		}
	}
	return false
}
