// Model · 页面导航（对话 / 审阅 / 产物）与会话回顾、复盘候选。

package views

import (
	"slices"
	"strings"
)

// Page 是中栏显示的页面。审阅队列沿用 review.go 自己的 open 信号（Lane C 的结构）；
// 产物页由 Page 表达，两者互斥。
type Page int

const (
	// PageConversation 是会话 / 新对话（默认）。
	PageConversation Page = iota
	// PageArtifacts 是产物首页（按项目分组）。
	PageArtifacts
	// PageArtifactsProject 是某个项目的全部成果。
	PageArtifactsProject
)

// OpenArtifacts 打开产物首页；ProjectID 清空、筛选清空。
func (m *Model) OpenArtifacts() {
	m.Artifacts.Filter.Set("")
	m.Artifacts.SetProject(nil)
	m.Page.Set(PageArtifacts)
}

// OpenArtifactsProject 打开某个项目的产物页（ProjectID 是项目 ID）。
func (m *Model) OpenArtifactsProject(projectID string) {
	m.Artifacts.Filter.Set("")
	m.Artifacts.projectID.Set(projectID)
	m.Page.Set(PageArtifactsProject)
}

// CloseArtifacts 回到对话（产物首页空态与项目页「返回产物」共用）。
func (m *Model) CloseArtifacts() { m.Page.Set(PageConversation) }

// OpenArtifactPreview 打开产物预览对话框并装入初始状态（BUG-04）。
func (m *Model) OpenArtifactPreview(st *ArtifactPreviewState) {
	m.ArtifactPreview.Set(st)
	m.ArtifactPreviewOpen.Set(st != nil)
}

// SetArtifactPreview 更新产物预览对话框内容（不改变开关状态，除非 st==nil）。
func (m *Model) SetArtifactPreview(st *ArtifactPreviewState) {
	m.ArtifactPreview.Set(st)
}

// CloseArtifactPreview 关闭产物预览对话框。
func (m *Model) CloseArtifactPreview() {
	m.ArtifactPreviewOpen.Set(false)
}

// ArtifactsOpen 报告当前是否在产物页（首页或项目页）。用 Get 而非 Peek：
// 它在 ui.Show 的条件里被读取，需要建立依赖追踪，Page 变化时中栏才会切换。
func (m *Model) ArtifactsOpen() bool {
	return m.Page.Get() != PageConversation
}

// JumpToMessage 定位回顾的真实来源，不在当前消息范围时返回 false。
func (m *Model) JumpToMessage(seq int) bool { return m.jumpToMessage != nil && m.jumpToMessage(seq) }

// SetRecap 安装当前会话的回顾（nil 表示没有）。切回同一会话时已收起过的回顾不再展开。
func (m *Model) SetRecap(r *Recap) {
	if r != nil && m.recapDismissed[r.ID] {
		r = nil
	}
	m.Recap.Set(r)
}

// DismissRecap 收起当前回顾并记住 ID：同一份回顾切回会话时不重复展开，
// 新的一份回顾（ID 不同）仍可展示。
func (m *Model) DismissRecap() {
	if r := m.Recap.Peek(); r != nil {
		m.recapDismissed[r.ID] = true
	}
	m.Recap.Set(nil)
}

// FillDraft 把回顾的「下一步」填入输入框：没有草稿时直接写入；已有草稿时
// 返回 false，由界面提供「追加 / 取消」，绝不自动发送。
func (m *Model) FillDraft(text string) bool {
	text = strings.TrimSpace(text)
	if text == "" {
		return false
	}
	if strings.TrimSpace(m.Draft.Peek()) != "" {
		return false
	}
	m.SetDraft(text)
	return true
}

// AppendDraft 把回顾的「下一步」追加到已有草稿后面（用户在「追加 / 取消」里选了追加）。
func (m *Model) AppendDraft(text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	cur := m.Draft.Peek()
	if strings.TrimSpace(cur) == "" {
		m.SetDraft(text)
		return
	}
	sep := "\n\n"
	if strings.HasSuffix(cur, "\n") {
		sep = ""
	}
	m.SetDraft(cur + sep + text)
}

// SetReflectionCandidates 换入待确认的复盘候选快照。
func (m *Model) SetReflectionCandidates(cs []ReflectionCandidate) {
	m.ReflectionCandidates.Set(slices.Clone(cs))
}

// ResolveReflectionCandidate 把一条候选从待确认列表里移除（确认或驳回后）。
func (m *Model) ResolveReflectionCandidate(id string) {
	cur := m.ReflectionCandidates.Peek()
	out := make([]ReflectionCandidate, 0, len(cur))
	for _, c := range cur {
		if c.ID != id {
			out = append(out, c)
		}
	}
	m.ReflectionCandidates.Set(out)
}

// DismissProjectUnavailable 收起「项目目录不可用」横幅：只记住当前这条路径，
// 路径变化（用户重新选择目录或切到别的项目）后横幅再次出现。
func (m *Model) DismissProjectUnavailable() {
	m.projectUnavailableDismissed.Set(strings.TrimSpace(field(m.Detail.Peek(), func(d *SessionDetail) string { return d.ProjectUnavailable })))
}
