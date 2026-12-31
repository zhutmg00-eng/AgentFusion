// artifacts_model.go 是产物页的数据模型与纯函数（分类、搜索、最近、分组、摘要），
// 不含任何视图代码：artifacts.go（首页）、artifacts_card.go（网格卡片）与
// artifacts_project.go（项目页与工作台接线）都只读这里的结果。
package views

import (
	"html"
	"path"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
)

// ArtifactItem 是产物页里的一份成果。字段是纯数据：调用方换快照（新指针）
// 而不是就地改它；DeliveredAt 已格式化，模型不做时钟读取以外的 I/O。
type ArtifactItem struct {
	FileName     string
	ID           string
	Title        string
	Type         string // image / table / document / code / text / archive / executable / file
	Version      int    // 可用版本（当前版丢失回落上一版时是回落后的版本号）
	Fallback     bool   // 当前版文件丢失，显示的是上一版
	SessionID    string
	SessionTitle string
	DeliveredAt  string
	// DeliveredUnix 是交付时间（秒）。只用于「最近」排序；0 表示未知，按原顺序排。
	DeliveredUnix int64
	// ProjectID / ProjectName 是所属项目（首页按类型分组与搜索时显示）；首页分组里的
	// 成果由 artifactPool 从所在分组补齐。
	ProjectID   string
	ProjectName string
	// Thumb 是真实缩略图位图（图片类成果按需回填）。nil 时不画任何占位图，只显示文件图标。
	Thumb *ui.Bitmap
	// Excerpt 是文档 / 网页 / 代码类成果开头的原文（按需回填，最多几 KB）。空时卡片
	// 回退为文件类型图标；摘要的提取见 artifactExcerpt。
	Excerpt string
}

// VersionLabel 是版本灰字：v3；回落时 v2（上一版）。
func (a ArtifactItem) VersionLabel() string {
	if a.Version <= 0 {
		return ""
	}
	if a.Fallback {
		return "v" + itoa(a.Version) + "（上一版）"
	}
	return "v" + itoa(a.Version)
}

// TypeLabel 是服务端类型的中文名（只描述预览方式，不猜测重要性）。
func (a ArtifactItem) TypeLabel() string {
	switch a.Type {
	case "image":
		return "图片"
	case "table":
		return "表格"
	case "document":
		return "文档"
	case "code":
		return "代码"
	case "text":
		return "文本"
	case "archive":
		return "压缩包"
	case "executable":
		return "可执行"
	default:
		return "文件"
	}
}

// MetaLabel 是一行灰字：版本 · 类型 · 交付时间（没有的字段不显示，
// 不拼出「v0」或「文件 ·」这类占位）。项目页与预览沿用。
func (a ArtifactItem) MetaLabel() string {
	parts := make([]string, 0, 3)
	if v := a.VersionLabel(); v != "" {
		parts = append(parts, v)
	}
	parts = append(parts, a.TypeLabel())
	if a.DeliveredAt != "" {
		parts = append(parts, a.DeliveredAt)
	}
	return strings.Join(parts, " · ")
}

// SessionLabel 是来源会话的显示名：有标题用标题，没有用 ID，都没有返回空。
func (a ArtifactItem) SessionLabel() string {
	if a.SessionTitle != "" {
		return a.SessionTitle
	}
	return a.SessionID
}

// ---------- 类别：按用户认得的「文件是什么」分，而不是按预览方式 ----------

// artifactKind 是产物页「类型」分组的类别。顺序就是页面上的分组顺序。
type artifactKind int

const (
	kindImage artifactKind = iota
	kindDoc
	kindWeb
	kindTable
	kindCode
	kindOther
	kindCount
)

var artifactKindLabels = [kindCount]string{"图片", "文档", "网页", "表格", "代码", "其他"}

func (k artifactKind) label() string { return artifactKindLabels[k] }

// ext 返回小写扩展名（不含点）；没有时为空。
func (a ArtifactItem) ext() string {
	name := a.FileName
	if name == "" {
		name = a.Title
	}
	e := strings.ToLower(path.Ext(strings.ReplaceAll(name, `\`, "/")))
	return strings.TrimPrefix(e, ".")
}

// Kind 先看扩展名（.html 是网页、.md 是文档），没有可认的扩展名再按服务端类型归类。
func (a ArtifactItem) kind() artifactKind {
	switch a.ext() {
	case "png", "jpg", "jpeg", "gif", "webp", "svg", "ico", "bmp", "avif":
		return kindImage
	case "html", "htm", "xhtml":
		return kindWeb
	case "md", "markdown", "txt", "pdf", "doc", "docx", "rtf", "odt", "pptx", "ppt", "key":
		return kindDoc
	case "csv", "tsv", "xlsx", "xls", "numbers", "ods":
		return kindTable
	}
	switch a.Type {
	case "image":
		return kindImage
	case "table":
		return kindTable
	case "document", "text":
		return kindDoc
	case "code":
		return kindCode
	}
	return kindOther
}

// KindLabel 是卡片元信息里的类别名（图片 / 文档 / 网页 / 表格 / 代码 / 其他）。
func (a ArtifactItem) KindLabel() string { return a.kind().label() }

// wantsThumb / wantsExcerpt 决定卡片向入口请求哪种预览：图片和 PDF 要缩略图，
// 文档 / 网页 / 代码 / 表格要开头的文字；其余只显示文件类型图标。
func (a ArtifactItem) wantsThumb() bool {
	return a.ext() == "pdf" || a.kind() == kindImage && a.ext() != "svg"
}
func (a ArtifactItem) wantsExcerpt() bool {
	switch a.kind() {
	case kindDoc, kindWeb, kindCode, kindTable:
		return a.ext() != "pdf" && a.ext() != "docx" && a.ext() != "doc" && a.ext() != "pptx" && a.ext() != "xlsx" && a.ext() != "xls"
	}
	return false
}

// cardMeta 是卡片名下的一行灰字：项目 · 类别 · 时间 · 版本。按项目分组时项目已在分组
// 标题里，省掉；按类型分组时类别已在标题里，省掉；「最近」一排省掉版本，保证一行放得下。
func (a ArtifactItem) cardMeta(omitProject, omitKind, omitVersion bool) string {
	parts := make([]string, 0, 4)
	if !omitProject && a.ProjectName != "" {
		parts = append(parts, a.ProjectName)
	}
	if !omitKind {
		parts = append(parts, a.KindLabel())
	}
	if a.DeliveredAt != "" {
		parts = append(parts, a.DeliveredAt)
	}
	if v := a.VersionLabel(); v != "" && !omitVersion {
		parts = append(parts, v)
	}
	return strings.Join(parts, " · ")
}

// ---------- 首页数据：池、搜索、最近、分组 ----------

// 分组方式（ArtifactsModel.GroupBy）。
const (
	ArtifactsByProject = 0
	ArtifactsByType    = 1
)

const (
	// artifactsRecentMax 是「最近」一排的上限；artifactsRecentMin 是成果少于它时不单列「最近」
	// （全部成果一屏就能看完，再列一遍只是重复）。
	artifactsRecentMax = 4
	artifactsRecentMin = 6
	// artifactsSectionMax 是首页每个分组最多显示的卡片数，超出的由「查看全部」进项目页。
	artifactsSectionMax = 8
)

// artifactPool 是首页可展示的全部成果：入口回填了全量列表（All）就用它，否则用各项目
// 分组里的最近几份。每份成果补齐所属项目；没有 ID 或项目的条目不展示。
func artifactPool(groups []ArtifactGroup, all []ArtifactItem) []ArtifactItem {
	names := map[string]string{}
	var out []ArtifactItem
	seen := map[string]bool{}
	for _, g := range groups {
		if g.ProjectID == "" || g.Total <= 0 {
			continue
		}
		names[g.ProjectID] = g.ProjectName
	}
	add := func(it ArtifactItem, pid string) {
		if it.ID == "" || seen[it.ID] {
			return
		}
		if it.ProjectID == "" {
			it.ProjectID = pid
		}
		if it.ProjectName == "" {
			it.ProjectName = names[it.ProjectID]
		}
		seen[it.ID] = true
		out = append(out, it)
	}
	if len(all) > 0 {
		for _, it := range all {
			if _, ok := names[it.ProjectID]; ok || it.ProjectName != "" {
				add(it, it.ProjectID)
			}
		}
		// 全量列表里还没有的分组成果（刚交付、全量尚未刷新）照样展示。
		for _, g := range groups {
			if _, ok := names[g.ProjectID]; ok {
				for _, it := range g.Latest {
					add(it, g.ProjectID)
				}
			}
		}
		return out
	}
	for _, g := range groups {
		if _, ok := names[g.ProjectID]; !ok {
			continue
		}
		for _, it := range g.Latest {
			add(it, g.ProjectID)
		}
	}
	return out
}

// filterArtifacts 按名称、项目、类别、类型与来源会话做不分大小写的包含匹配。
func filterArtifacts(pool []ArtifactItem, q string) []ArtifactItem {
	q = strings.ToLower(strings.TrimSpace(q))
	if q == "" {
		return pool
	}
	var out []ArtifactItem
	for _, it := range pool {
		hay := strings.ToLower(strings.Join([]string{it.Title, it.ProjectName, it.KindLabel(), it.TypeLabel(), it.SessionTitle}, "\x00"))
		if strings.Contains(hay, q) {
			out = append(out, it)
		}
	}
	return out
}

// recentArtifacts 返回最近交付的前 n 份：有时间戳的按时间倒序；没有时间戳时保持池里的
// 顺序（服务端按最近交付排列分组），并在项目之间轮流取，避免「最近」全是同一个项目。
func recentArtifacts(pool []ArtifactItem, n int) []ArtifactItem {
	if n <= 0 || len(pool) == 0 {
		return nil
	}
	items := append([]ArtifactItem(nil), pool...)
	hasTime := false
	for _, it := range items {
		if it.DeliveredUnix > 0 {
			hasTime = true
			break
		}
	}
	if hasTime {
		sort.SliceStable(items, func(i, j int) bool { return items[i].DeliveredUnix > items[j].DeliveredUnix })
		return items[:min(n, len(items))]
	}
	var order []string
	byProject := map[string][]ArtifactItem{}
	for _, it := range items {
		if _, ok := byProject[it.ProjectID]; !ok {
			order = append(order, it.ProjectID)
		}
		byProject[it.ProjectID] = append(byProject[it.ProjectID], it)
	}
	var out []ArtifactItem
	for len(out) < n {
		took := false
		for _, pid := range order {
			if q := byProject[pid]; len(q) > 0 {
				out = append(out, q[0])
				byProject[pid] = q[1:]
				took = true
				if len(out) == n {
					break
				}
			}
		}
		if !took {
			break
		}
	}
	return out
}

// artifactSection 是首页的一个分组：标题 + 灰字计数 + 卡片；More 是没显示出来的份数。
type artifactSection struct {
	Key       string
	Title     string
	ProjectID string // 按项目分组时的项目 ID（「查看全部」用）
	Count     int
	Items     []ArtifactItem
	More      int
}

// artifactSections 把成果分成项目组或类别组。项目组按分组快照的顺序（最近交付在前），
// 计数用项目的有效总数（搜索时用命中数）；类别组按 图片 → 文档 → 网页 → 表格 → 代码 → 其他。
func artifactSections(pool []ArtifactItem, groups []ArtifactGroup, by int, searching bool) []artifactSection {
	var out []artifactSection
	if by == ArtifactsByType {
		var buckets [kindCount][]ArtifactItem
		for _, it := range pool {
			k := it.kind()
			buckets[k] = append(buckets[k], it)
		}
		for k, items := range buckets {
			if len(items) == 0 {
				continue
			}
			shown := items[:min(len(items), artifactsSectionMax)]
			out = append(out, artifactSection{Key: "kind:" + itoa(k), Title: artifactKind(k).label(), Count: len(items), Items: shown, More: len(items) - len(shown)})
		}
		return out
	}
	byProject := map[string][]ArtifactItem{}
	for _, it := range pool {
		byProject[it.ProjectID] = append(byProject[it.ProjectID], it)
	}
	for _, g := range groups {
		items := byProject[g.ProjectID]
		if g.ProjectID == "" || len(items) == 0 {
			continue
		}
		count := g.Total
		if searching || count < len(items) {
			count = len(items)
		}
		shown := items[:min(len(items), artifactsSectionMax)]
		out = append(out, artifactSection{Key: "project:" + g.ProjectID, Title: g.ProjectName, ProjectID: g.ProjectID, Count: count, Items: shown, More: count - len(shown)})
	}
	return out
}

// ---------- 摘要：文档 / 网页 / 代码开头的几行，给卡片当「首屏」 ----------

// artifactPreviewText 是卡片预览区的文字：Head 是标题行（网页 <title>、Markdown 第一个标题、
// 表格表头），Body 是正文开头；Mono 表示按代码原样排版。
type artifactPreviewText struct {
	Head, Body string
	Mono       bool
}

var (
	reHTMLTitle  = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
	reHTMLH1     = regexp.MustCompile(`(?is)<h1[^>]*>(.*?)</h1>`)
	reHTMLDrop   = regexp.MustCompile(`(?is)<(script|style|head|noscript|svg)[^>]*>.*?</(script|style|head|noscript|svg)>`)
	reHTMLTag    = regexp.MustCompile(`(?s)<[^>]*>`)
	reSpaces     = regexp.MustCompile(`\s+`)
	reMDDecor    = regexp.MustCompile("(?m)^\\s{0,3}(#{1,6}\\s+|>\\s?|[-*+]\\s+|\\d+\\.\\s+)|[*_`~|]+")
	reMDLink     = regexp.MustCompile(`!?\[([^\]]*)\]\([^)]*\)`)
	reMDHeading  = regexp.MustCompile(`(?m)^\s{0,3}#{1,6}\s+(.+?)\s*#*\s*$`)
	reMDFenceRow = regexp.MustCompile("(?m)^\\s*(```|~~~).*$")
)

const (
	excerptHeadMax = 40
	excerptBodyMax = 160
	excerptCodeMax = 8 // 代码预览最多几行
)

// artifactExcerpt 从成果开头的原文里取预览文字。HTML 去掉脚本、样式与标签，取 <title>（或第一个
// <h1>）作标题、可见文字作正文；Markdown 取第一个标题并去掉标记；CSV 取表头；代码保留前几行原样。
// 原文为空时返回零值（卡片回退为文件类型图标）。
func artifactExcerpt(item ArtifactItem) artifactPreviewText {
	raw := strings.TrimSpace(strings.ReplaceAll(item.Excerpt, "\r\n", "\n"))
	if raw == "" {
		return artifactPreviewText{}
	}
	clip := func(s string, n int) string {
		s = strings.TrimSpace(s)
		if utf8.RuneCountInString(s) <= n {
			return s
		}
		r := []rune(s)
		return strings.TrimSpace(string(r[:n])) + "…"
	}
	flat := func(s string) string { return strings.TrimSpace(reSpaces.ReplaceAllString(s, " ")) }
	switch {
	case item.kind() == kindWeb || strings.HasPrefix(strings.ToLower(raw), "<!doctype html") || strings.HasPrefix(strings.ToLower(raw), "<html"):
		head := ""
		if m := reHTMLTitle.FindStringSubmatch(raw); m != nil {
			head = m[1]
		} else if m := reHTMLH1.FindStringSubmatch(raw); m != nil {
			head = m[1]
		}
		head = flat(html.UnescapeString(reHTMLTag.ReplaceAllString(head, "")))
		body := reHTMLDrop.ReplaceAllString(raw, " ")
		body = flat(html.UnescapeString(reHTMLTag.ReplaceAllString(body, " ")))
		body = strings.TrimSpace(strings.TrimPrefix(body, head))
		return artifactPreviewText{Head: clip(head, excerptHeadMax), Body: clip(body, excerptBodyMax)}
	case item.kind() == kindTable:
		lines := strings.Split(raw, "\n")
		sep := ","
		if strings.Count(lines[0], "\t") > strings.Count(lines[0], ",") {
			sep = "\t"
		}
		row := func(l string) string {
			// 空单元格不进预览，避免「通过 ·」这种悬空的分隔点。
			var cells []string
			for _, c := range strings.Split(l, sep) {
				if c = strings.Trim(strings.TrimSpace(c), `"`); c != "" {
					cells = append(cells, c)
				}
			}
			return strings.Join(cells, " · ")
		}
		var body []string
		for _, l := range lines[1:min(len(lines), 5)] {
			if strings.TrimSpace(l) != "" {
				body = append(body, row(l))
			}
		}
		return artifactPreviewText{Head: clip(row(lines[0]), excerptHeadMax), Body: clip(strings.Join(body, "\n"), excerptBodyMax)}
	case item.kind() == kindCode:
		lines := strings.Split(raw, "\n")
		var keep []string
		for _, l := range lines {
			if len(keep) == 0 && strings.TrimSpace(l) == "" {
				continue
			}
			keep = append(keep, strings.TrimRight(l, " \t"))
			if len(keep) == excerptCodeMax {
				break
			}
		}
		return artifactPreviewText{Body: strings.Join(keep, "\n"), Mono: true}
	}
	text := reMDFenceRow.ReplaceAllString(raw, "")
	head := ""
	if m := reMDHeading.FindStringSubmatchIndex(text); m != nil {
		head = text[m[2]:m[3]]
		text = text[:m[0]] + text[m[1]:]
	}
	text = reMDLink.ReplaceAllString(text, "$1")
	body := flat(reMDDecor.ReplaceAllString(text, " "))
	head = flat(reMDDecor.ReplaceAllString(reMDLink.ReplaceAllString(head, "$1"), ""))
	return artifactPreviewText{Head: clip(head, excerptHeadMax), Body: clip(body, excerptBodyMax)}
}

// ---------- 模型 ----------

// ArtifactGroup 是首页一个项目的分组：项目名 + 有效成果总数 + 最近三份。
type ArtifactGroup struct {
	ProjectID   string
	ProjectName string
	Total       int
	Latest      []ArtifactItem
}

// ArtifactProject 是项目页数据：某个项目的全部有效成果（支持分页加载）。
type ArtifactProject struct {
	ProjectID   string
	ProjectName string
	Total       int
	HasMore     bool
	Items       []ArtifactItem
}

// ArtifactsModel 是产物页的模型（信号属于主线程，Set 方法由装配代码调用）。
type ArtifactsModel struct {
	// Groups 是首页分组（按最近正式交付排序）。
	Groups *ui.Signal[[]ArtifactGroup]
	// All 是入口可选回填的全量成果（跨项目，每份带项目）：有它时首页的「类型」分组与搜索
	// 覆盖全部成果；没有时只覆盖各项目最近几份，页面照常可用。
	All *ui.Signal[[]ArtifactItem]
	// Query 是首页搜索词；GroupBy 是首页分组方式（ArtifactsByProject / ArtifactsByType），
	// 都留在模型里，进出项目页后保持。
	Query   *ui.Signal[string]
	GroupBy *ui.Signal[int]
	// Project 是项目页数据；nil 时项目页显示空态。
	Project *ui.Signal[*ArtifactProject]
	// Filter 是项目页的名称筛选（本地过滤已加载数据，零模型调用）。
	Filter *ui.Signal[string]
	// projectID 是项目页当前请求的项目 ID（"" = 首页）。入口按它决定拉首页还是项目分页。
	projectID *ui.Signal[string]
	// Loading 为真表示正在拉取产物数据（首页或项目页）；错误只显示一句灰字。
	Loading *ui.Signal[bool]
	Error   *ui.Signal[string]
	// thumbRequested / excerptRequested 记录已经发起过回填的成果 ID，避免同一条反复请求；
	// shown 记录已经播过入场动画的卡片。
	thumbRequested   map[string]bool
	excerptRequested map[string]bool
	shown            map[string]bool
}

// NewArtifactsModel 创建空产物模型。
func NewArtifactsModel() *ArtifactsModel {
	return &ArtifactsModel{
		Groups:           ui.NewSignalFunc[[]ArtifactGroup](nil, artifactsGroupsEqual),
		All:              ui.NewSignalFunc[[]ArtifactItem](nil, artifactItemsEqual),
		Query:            ui.NewSignal(""),
		GroupBy:          ui.NewSignal(ArtifactsByProject),
		Project:          ui.NewSignal[*ArtifactProject](nil),
		Filter:           ui.NewSignal(""),
		projectID:        ui.NewSignal(""),
		Loading:          ui.NewSignal(false),
		Error:            ui.NewSignal(""),
		thumbRequested:   map[string]bool{},
		excerptRequested: map[string]bool{},
		shown:            map[string]bool{},
	}
}

// ProjectID 返回项目页当前的项目 ID（"" = 还没选项目）。
func (m *ArtifactsModel) ProjectID() string { return m.projectID.Peek() }

// SetGroups 换一份首页快照（保留已回填的缩略图与摘要）。
func (m *ArtifactsModel) SetGroups(gs []ArtifactGroup) {
	next := cloneGroups(gs)
	for i := range next {
		m.carryPreviews(next[i].Latest)
	}
	m.Groups.Set(next)
}

// SetAll 换一份全量成果快照（保留已回填的缩略图与摘要）。
func (m *ArtifactsModel) SetAll(items []ArtifactItem) {
	next := append([]ArtifactItem(nil), items...)
	m.carryPreviews(next)
	m.All.Set(next)
}

// SetProject 换一份项目页快照（保留已回填的缩略图与摘要）。
func (m *ArtifactsModel) SetProject(p *ArtifactProject) {
	if p != nil {
		next := *p
		next.Items = append([]ArtifactItem(nil), p.Items...)
		m.carryPreviews(next.Items)
		p = &next
	}
	m.Project.Set(p)
}

// carryPreviews 把旧快照里同一份成果（同 ID 同版本）已回填的缩略图与摘要带到新快照，
// 刷新列表时卡片不闪回文件图标。
func (m *ArtifactsModel) carryPreviews(items []ArtifactItem) {
	if len(items) == 0 {
		return
	}
	known := map[string]ArtifactItem{}
	collect := func(list []ArtifactItem) {
		for _, it := range list {
			if it.Thumb != nil || it.Excerpt != "" {
				known[it.ID] = it
			}
		}
	}
	for _, g := range m.Groups.Peek() {
		collect(g.Latest)
	}
	collect(m.All.Peek())
	if p := m.Project.Peek(); p != nil {
		collect(p.Items)
	}
	for i := range items {
		old, ok := known[items[i].ID]
		if !ok || old.Version != items[i].Version {
			continue
		}
		if items[i].Thumb == nil {
			items[i].Thumb = old.Thumb
		}
		if items[i].Excerpt == "" {
			items[i].Excerpt = old.Excerpt
		}
	}
}

// SetThumb 回填一份成果的缩略图（首页分组、全量列表与项目页里的同一份成果一起更新）。
func (m *ArtifactsModel) SetThumb(id string, version int, thumb *ui.Bitmap) {
	m.updateItem(id, func(it *ArtifactItem) bool {
		if it.Version != version || it.Thumb == thumb {
			return false
		}
		it.Thumb = thumb
		return true
	})
}

// SetExcerpt 回填一份成果开头的原文（卡片据此画文字预览）。
func (m *ArtifactsModel) SetExcerpt(id, text string) {
	m.updateItem(id, func(it *ArtifactItem) bool {
		if it.Excerpt == text {
			return false
		}
		it.Excerpt = text
		return true
	})
}

// updateItem 只换快照里 ID 匹配的那几条，其余条目保持原值：网格按稳定键只重建这几张卡。
func (m *ArtifactsModel) updateItem(id string, fn func(*ArtifactItem) bool) {
	if gs := m.Groups.Peek(); len(gs) > 0 {
		next := cloneGroups(gs)
		changed := false
		for i := range next {
			for j := range next[i].Latest {
				if next[i].Latest[j].ID == id && fn(&next[i].Latest[j]) {
					changed = true
				}
			}
		}
		if changed {
			m.Groups.Set(next)
		}
	}
	if all := m.All.Peek(); len(all) > 0 {
		next := append([]ArtifactItem(nil), all...)
		changed := false
		for i := range next {
			if next[i].ID == id && fn(&next[i]) {
				changed = true
			}
		}
		if changed {
			m.All.Set(next)
		}
	}
	if p := m.Project.Peek(); p != nil {
		next := *p
		next.Items = append([]ArtifactItem(nil), p.Items...)
		changed := false
		for i := range next.Items {
			if next.Items[i].ID == id && fn(&next.Items[i]) {
				changed = true
			}
		}
		if changed {
			m.Project.Set(&next)
		}
	}
}

// thumbPending 报告这份成果的缩略图是否还没请求过（每份成果每个版本只发起一次）。
func (m *ArtifactsModel) thumbPending(id string) bool {
	if m.thumbRequested == nil {
		m.thumbRequested = map[string]bool{}
	}
	if m.thumbRequested[id] {
		return false
	}
	m.thumbRequested[id] = true
	return true
}

// excerptPending 报告这份成果的摘要是否还没请求过（每份成果每个版本只发起一次）。
func (m *ArtifactsModel) excerptPending(id string) bool {
	if m.excerptRequested == nil {
		m.excerptRequested = map[string]bool{}
	}
	if m.excerptRequested[id] {
		return false
	}
	m.excerptRequested[id] = true
	return true
}

func cloneGroups(gs []ArtifactGroup) []ArtifactGroup {
	out := make([]ArtifactGroup, len(gs))
	for i, g := range gs {
		out[i] = g
		out[i].Latest = append([]ArtifactItem(nil), g.Latest...)
	}
	return out
}

func artifactItemsEqual(a, b []ArtifactItem) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func artifactsGroupsEqual(a, b []ArtifactGroup) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].ProjectID != b[i].ProjectID || a[i].ProjectName != b[i].ProjectName || a[i].Total != b[i].Total {
			return false
		}
		if !artifactItemsEqual(a[i].Latest, b[i].Latest) {
			return false
		}
	}
	return true
}

func artifactSectionsEqual(a, b []artifactSection) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Key != b[i].Key || a[i].Title != b[i].Title || a[i].Count != b[i].Count || a[i].More != b[i].More || !artifactItemsEqual(a[i].Items, b[i].Items) {
			return false
		}
	}
	return true
}
