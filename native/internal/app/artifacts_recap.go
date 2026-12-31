package app

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/client"
	"agentfusion/native/internal/views"
)

const artifactsPageSize = 50

// ---------- 产物页与产物预览（BUG-04，零模型调用） ----------

func (c *Controller) cancelArtifactsLocked() {
	c.artifactsGen.Next()
	if c.artifactsCancel != nil {
		c.artifactsCancel()
		c.artifactsCancel = nil
	}
}

func (c *Controller) cancelArtPreviewLocked() {
	c.artPreviewGen.Next()
	if c.artPreviewCancel != nil {
		c.artPreviewCancel()
		c.artPreviewCancel = nil
	}
}

func (c *Controller) cancelRecapLocked() {
	c.recapGen.Next()
	if c.recapCancel != nil {
		c.recapCancel()
		c.recapCancel = nil
	}
}

// actionOpenArtifacts 拉取 GET /api/artifacts 首页按项目分组。
func (c *Controller) actionOpenArtifacts() {
	// 视图可能先于本调用挂载并已处于「类型」分组 / 搜索中：用 Peek 读一次当前选择，作为本代的初始请求。
	needAll := c.model.Artifacts.GroupBy.Peek() == views.ArtifactsByType || strings.TrimSpace(c.model.Artifacts.Query.Peek()) != ""
	c.mu.Lock()
	api, offline := c.api, c.conn.Offline()
	base := c.runCtx
	if base == nil {
		base = context.Background()
	}
	c.cancelArtifactsLocked()
	gen := c.artifactsGen.Current()
	var ctx context.Context
	var cancel context.CancelFunc
	if api != nil && !offline {
		ctx, cancel = context.WithTimeout(base, c.opts.RequestTimeout)
		c.artifactsCancel = cancel
	}
	// 新一代首页：全量懒加载状态清零；视图若仍在「类型」分组或搜索中，挂载时会再请求一次。
	c.artHome, c.artHomeBase, c.artNeedAll, c.artAllStarted = nil, base, needAll, false
	c.mu.Unlock()

	if api == nil || offline {
		c.postToMain(func() {
			if c.model.Page.Peek() != views.PageArtifacts {
				c.model.OpenArtifacts()
			}
			c.model.Artifacts.Loading.Set(false)
			c.model.Artifacts.Error.Set("服务未连接，无法读取产物。")
		})
		return
	}

	c.postToMain(func() {
		if c.model.Page.Peek() != views.PageArtifacts {
			c.model.OpenArtifacts()
		}
		c.model.Artifacts.Loading.Set(true)
		c.model.Artifacts.Error.Set("")
	})

	go func() {
		defer cancel()
		home, err := api.Artifacts(ctx)
		c.mu.Lock()
		stale := c.artifactsGen.Stale(gen)
		c.mu.Unlock()
		if stale {
			return
		}
		if err != nil {
			msg := friendlyError(err)
			if msg == "" {
				msg = "读取产物列表失败，请重试。"
			}
			c.postToMain(func() {
				c.model.Artifacts.Loading.Set(false)
				c.model.Artifacts.Error.Set(msg)
			})
			return
		}
		groups := mapArtifactGroups(home)
		c.postToMain(func() {
			c.model.Artifacts.Error.Set("")
			c.model.Artifacts.Loading.Set(false)
			c.model.Artifacts.SetGroups(groups)
		})
		c.mu.Lock()
		if c.artifactsGen.Stale(gen) {
			c.mu.Unlock()
			return
		}
		c.artHome = groups
		start := c.artNeedAll && !c.artAllStarted
		c.artAllStarted = c.artAllStarted || start
		c.mu.Unlock()
		if start {
			c.loadAllArtifacts(api, base, gen, groups)
		}
	}()
}

// actionNeedAllArtifacts 是视图的懒加载请求：首页切到「类型」分组或开始搜索时调用。首页分组已到
// 就立刻逐项目补读全量；还没到就记下请求，等分组到达后再读。同一代次只读一次。
func (c *Controller) actionNeedAllArtifacts() {
	c.mu.Lock()
	api, offline := c.api, c.conn.Offline()
	c.artNeedAll = true
	gen := c.artifactsGen.Current()
	groups, base := c.artHome, c.artHomeBase
	start := groups != nil && !c.artAllStarted && api != nil && !offline
	if start {
		c.artAllStarted = true
	}
	c.mu.Unlock()
	if !start {
		return
	}
	if base == nil {
		base = context.Background()
	}
	go c.loadAllArtifacts(api, base, gen, groups)
}

// artifactsAllPerProject 是首页全量回填时每个项目读取的上限（一页）；artifactsAllProjects
// 是最多回填的项目数，超出的项目在首页仍显示最近几份。
const (
	artifactsAllPerProject = 120
	artifactsAllProjects   = 12
	artifactsAllWorkers    = 3
)

// loadAllArtifacts 在首页分组到达且视图请求全量后（切到「类型」分组或搜索），按项目各读一页成果（现有 GET /api/artifacts/project/:id，
// 零模型调用），合并成全量列表回填 Artifacts.All：首页的「类型」分组与搜索因此覆盖全部成果。
// 任何一个项目失败都只是少了那个项目的全量（首页照常用它的最近几份）；用户离开首页或首页
// 重新加载（代次变化）时丢弃结果。
func (c *Controller) loadAllArtifacts(api API, base context.Context, gen uint64, groups []views.ArtifactGroup) {
	var pids []string
	for _, g := range groups {
		if g.ProjectID != "" && g.Total > len(g.Latest) {
			pids = append(pids, g.ProjectID)
		}
		if len(pids) == artifactsAllProjects {
			break
		}
	}
	if len(pids) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(base, 2*c.opts.RequestTimeout)
	defer cancel()
	results := make([][]views.ArtifactItem, len(pids))
	jobs := make(chan int)
	var wg sync.WaitGroup
	for w := 0; w < artifactsAllWorkers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				page, err := api.ProjectArtifacts(ctx, pids[i], 0, artifactsAllPerProject, "")
				if err != nil || page == nil {
					continue
				}
				proj := mapArtifactProject(pids[i], page, nil)
				for j := range proj.Items {
					if proj.Items[j].ProjectID == "" {
						proj.Items[j].ProjectID = pids[i]
					}
					if proj.Items[j].ProjectName == "" {
						proj.Items[j].ProjectName = proj.ProjectName
					}
				}
				results[i] = proj.Items
			}
		}()
	}
	for i := range pids {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	var all []views.ArtifactItem
	for _, items := range results {
		all = append(all, items...)
	}
	c.mu.Lock()
	stale := c.artifactsGen.Stale(gen)
	c.mu.Unlock()
	if stale || len(all) == 0 {
		return
	}
	c.postToMain(func() {
		if c.model.Page.Peek() == views.PageArtifacts {
			c.model.Artifacts.SetAll(all)
		}
	})
}

// artifactThumbMaxSide 是图片缩略图解码后的最长边与 PDF 首页的渲染宽度（DIP×2，够 4:3 卡片在 200% 缩放下清晰）。
const artifactThumbMaxSide = 480

var thumbSlots = make(chan struct{}, 2)

// loadArtifactThumb 读取图片或 PDF 首页（GET /api/artifacts/:id/raw）并缩放解码为位图；
// 读不到、不是可解码的图片或过大时返回 nil（卡片保持文件类型图标）。在后台 goroutine 调用。
func (c *Controller) loadArtifactThumb(id string, version int) *ui.Bitmap {
	c.mu.Lock()
	api, offline := c.api, c.conn.Offline()
	c.mu.Unlock()
	if api == nil || offline {
		return nil
	}
	select {
	case thumbSlots <- struct{}{}:
		defer func() { <-thumbSlots }()
	case <-c.previewCtx.Done():
		return nil
	}
	ctx, cancel := c.reqCtx()
	defer cancel()
	data, err := api.ArtifactRaw(ctx, id, version)
	if err != nil || len(data) == 0 {
		return nil
	}
	if bytes.Contains(data[:min(len(data), 1024)], []byte("%PDF-")) {
		doc, err := c.openPDF(ctx, data)
		if err != nil {
			return nil
		}
		defer doc.Close()
		img, err := doc.Render(ctx, 0, artifactThumbMaxSide)
		if err != nil {
			return nil
		}
		return ui.NewBitmap(img)
	}
	bmp, err := ui.DecodeBitmapScaled(data, artifactThumbMaxSide)
	if err != nil {
		return nil
	}
	return bmp
}

// artifactExcerptMax 是卡片首屏预览读取的原文上限（字节）。
const artifactExcerptMax = 4096

// loadArtifactExcerpt 读取一份文本类成果的可用版本预览（GET /api/artifacts/:id/preview），
// 只取开头一段原文给卡片画首屏；二进制或失败时返回空串。在后台 goroutine 调用。
func (c *Controller) loadArtifactExcerpt(id string) string {
	c.mu.Lock()
	api, offline := c.api, c.conn.Offline()
	c.mu.Unlock()
	if api == nil || offline {
		return ""
	}
	ctx, cancel := c.reqCtx()
	defer cancel()
	p, err := api.ArtifactPreview(ctx, id, 0)
	if err != nil || p == nil || p.Binary {
		return ""
	}
	text := p.Content
	if len(text) > artifactExcerptMax {
		text = text[:artifactExcerptMax]
		for len(text) > 0 && !utf8.ValidString(text) {
			text = text[:len(text)-1]
		}
	}
	return text
}

// actionOpenArtifactsProject 拉取 GET /api/artifacts/project/:id 首屏分页。
func (c *Controller) actionOpenArtifactsProject(projectID string) {
	pid := strings.TrimSpace(projectID)
	if pid == "" {
		c.actionOpenArtifacts()
		return
	}
	c.mu.Lock()
	api, offline := c.api, c.conn.Offline()
	base := c.runCtx
	if base == nil {
		base = context.Background()
	}
	c.cancelArtifactsLocked()
	gen := c.artifactsGen.Current()
	c.artProjectID = pid
	c.artProjectItems = nil
	c.artProjectTotal = 0
	c.artProjectHasMore = false
	var ctx context.Context
	var cancel context.CancelFunc
	if api != nil && !offline {
		ctx, cancel = context.WithTimeout(base, c.opts.RequestTimeout)
		c.artifactsCancel = cancel
	}
	c.mu.Unlock()

	if api == nil || offline {
		c.postToMain(func() {
			if c.model.Page.Peek() != views.PageArtifactsProject || c.model.Artifacts.ProjectID() != pid {
				c.model.OpenArtifactsProject(pid)
			}
			c.model.Artifacts.Loading.Set(false)
			c.model.Artifacts.Error.Set("服务未连接，无法读取项目产物。")
		})
		return
	}

	c.postToMain(func() {
		if c.model.Page.Peek() != views.PageArtifactsProject || c.model.Artifacts.ProjectID() != pid {
			c.model.OpenArtifactsProject(pid)
		}
		c.model.Artifacts.Loading.Set(true)
		c.model.Artifacts.Error.Set("")
	})

	go func() {
		defer cancel()
		page, err := api.ProjectArtifacts(ctx, pid, 0, artifactsPageSize, "")
		c.mu.Lock()
		stale := c.artifactsGen.Stale(gen)
		c.mu.Unlock()
		if stale {
			return
		}
		if err != nil {
			msg := friendlyError(err)
			if msg == "" {
				msg = "读取项目产物失败，请重试。"
			}
			c.postToMain(func() {
				c.model.Artifacts.Loading.Set(false)
				c.model.Artifacts.Error.Set(msg)
			})
			return
		}
		proj := mapArtifactProject(pid, page, nil)
		c.mu.Lock()
		if !c.artifactsGen.Stale(gen) {
			c.artProjectID = proj.ProjectID
			c.artProjectName = proj.ProjectName
			c.artProjectTotal = proj.Total
			c.artProjectHasMore = proj.HasMore
			c.artProjectItems = append([]views.ArtifactItem(nil), proj.Items...)
		}
		c.mu.Unlock()
		c.postToMain(func() {
			c.model.Artifacts.Error.Set("")
			c.model.Artifacts.Loading.Set(false)
			c.model.Artifacts.SetProject(proj)
		})
	}()
}

// actionLoadMoreArtifacts 加载项目产物下一页并追加到现有项目快照。
func (c *Controller) actionLoadMoreArtifacts(projectID string) {
	pid := strings.TrimSpace(projectID)
	if pid == "" {
		return
	}
	c.mu.Lock()
	api, offline := c.api, c.conn.Offline()
	if api == nil || offline || c.artProjectID != pid || !c.artProjectHasMore {
		c.mu.Unlock()
		return
	}
	offset := len(c.artProjectItems)
	prevItems := append([]views.ArtifactItem(nil), c.artProjectItems...)
	base := c.runCtx
	if base == nil {
		base = context.Background()
	}
	c.cancelArtifactsLocked()
	gen := c.artifactsGen.Current()
	ctx, cancel := context.WithTimeout(base, c.opts.RequestTimeout)
	c.artifactsCancel = cancel
	c.mu.Unlock()

	c.postToMain(func() {
		c.model.Artifacts.Loading.Set(true)
		c.model.Artifacts.Error.Set("")
	})

	go func() {
		defer cancel()
		page, err := api.ProjectArtifacts(ctx, pid, offset, artifactsPageSize, "")
		c.mu.Lock()
		stale := c.artifactsGen.Stale(gen)
		c.mu.Unlock()
		if stale {
			return
		}
		if err != nil {
			msg := friendlyError(err)
			if msg == "" {
				msg = "加载更多产物失败，请重试。"
			}
			c.postToMain(func() {
				c.model.Artifacts.Loading.Set(false)
				c.model.Artifacts.Error.Set(msg)
			})
			return
		}
		proj := mapArtifactProject(pid, page, prevItems)
		c.mu.Lock()
		if !c.artifactsGen.Stale(gen) {
			c.artProjectID = proj.ProjectID
			c.artProjectName = proj.ProjectName
			c.artProjectTotal = proj.Total
			c.artProjectHasMore = proj.HasMore
			c.artProjectItems = append([]views.ArtifactItem(nil), proj.Items...)
		}
		c.mu.Unlock()
		c.postToMain(func() {
			c.model.Artifacts.Error.Set("")
			c.model.Artifacts.Loading.Set(false)
			c.model.Artifacts.SetProject(proj)
		})
	}()
}

// actionOpenArtifact 打开产物预览对话框并拉取版本列表与可用版本预览（零模型调用）。
func (c *Controller) actionOpenArtifact(artifactID string) {
	c.loadArtifactPreview(artifactID, 0, true)
}

// actionSelectArtifactVersion 在产物预览对话框中切换到指定历史版本（GET /api/artifacts/:id/preview?version=N）。
func (c *Controller) actionSelectArtifactVersion(artifactID string, version int) {
	if version <= 0 {
		c.loadArtifactPreview(artifactID, 0, true)
		return
	}
	c.loadArtifactPreview(artifactID, version, false)
}

func (c *Controller) loadArtifactPreview(artifactID string, version int, fetchVersions bool) {
	id := strings.TrimSpace(artifactID)
	if id == "" {
		return
	}
	c.mu.Lock()
	api, offline := c.api, c.conn.Offline()
	base := c.runCtx
	if base == nil {
		base = context.Background()
	}
	c.cancelArtPreviewLocked()
	gen := c.artPreviewGen.Current()
	cachedVersions := append([]views.ArtifactVersionItem(nil), c.artPreviewVersions[id]...)
	if len(cachedVersions) == 0 {
		fetchVersions = true
	}
	var ctx context.Context
	var cancel context.CancelFunc
	if api != nil && !offline {
		ctx, cancel = context.WithTimeout(base, c.opts.RequestTimeout)
		c.artPreviewCancel = cancel
	}
	c.mu.Unlock()

	if api == nil || offline {
		c.postToMain(func() {
			c.model.OpenArtifactPreview(&views.ArtifactPreviewState{
				ArtifactID:      id,
				SelectedVersion: version,
				Versions:        cachedVersions,
				Error:           "服务未连接，暂时无法预览产物。",
			})
		})
		return
	}

	c.postToMain(func() {
		prev := c.model.ArtifactPreview.Peek()
		next := &views.ArtifactPreviewState{
			ArtifactID:      id,
			SelectedVersion: version,
			Versions:        cachedVersions,
			Loading:         true,
		}
		if prev != nil && prev.ArtifactID == id {
			next.Title = prev.Title
			next.Type = prev.Type
			next.SessionID = prev.SessionID
			next.SessionTitle = prev.SessionTitle
			next.CurrentVersion = prev.CurrentVersion
			if len(next.Versions) == 0 {
				next.Versions = prev.Versions
			}
		}
		c.model.OpenArtifactPreview(next)
	})

	go func() {
		defer cancel()
		var (
			wg      sync.WaitGroup
			prev    *client.ArtifactPreview
			prevErr error
			vers    *client.ArtifactVersions
			versErr error
		)
		wg.Add(1)
		go func() {
			defer wg.Done()
			prev, prevErr = api.ArtifactPreview(ctx, id, version)
		}()
		if fetchVersions {
			wg.Add(1)
			go func() {
				defer wg.Done()
				vers, versErr = api.ArtifactVersions(ctx, id)
			}()
		}
		wg.Wait()

		c.mu.Lock()
		stale := c.artPreviewGen.Stale(gen)
		c.mu.Unlock()
		if stale {
			return
		}

		versions := cachedVersions
		if versErr == nil && vers != nil {
			versions = mapArtifactVersions(vers.Versions)
			c.mu.Lock()
			if c.artPreviewVersions == nil {
				c.artPreviewVersions = map[string][]views.ArtifactVersionItem{}
			}
			c.artPreviewVersions[id] = append([]views.ArtifactVersionItem(nil), versions...)
			c.mu.Unlock()
		}

		st := &views.ArtifactPreviewState{
			ArtifactID:      id,
			SelectedVersion: version,
			Versions:        versions,
			Loading:         false,
		}
		if versErr == nil && vers != nil {
			st.Title = vers.Artifact.Title
			st.Type = vers.Artifact.Type
			st.SessionID = vers.Artifact.SessionID
			st.SessionTitle = vers.Artifact.SessionTitle
			st.CurrentVersion = vers.Artifact.CurrentVersion
		}
		if prevErr != nil || prev == nil {
			switch {
			case errors.Is(prevErr, client.ErrNotFound):
				st.Error = "产物不存在或已被移除。"
			default:
				msg := friendlyError(prevErr)
				if msg == "" {
					msg = "读取产物内容失败。"
				}
				st.Error = msg
			}
		} else {
			if prev.Title != "" {
				st.Title = prev.Title
			}
			if prev.Type != "" {
				st.Type = prev.Type
			}
			if prev.SessionID != "" {
				st.SessionID = prev.SessionID
			}
			if prev.SessionTitle != "" {
				st.SessionTitle = prev.SessionTitle
			}
			if prev.Version.Version > 0 {
				st.SelectedVersion = prev.Version.Version
			} else if prev.AvailableVersion > 0 {
				st.SelectedVersion = prev.AvailableVersion
			}
			st.Fallback = prev.Fallback
			st.Binary = prev.Binary
			if prev.Binary {
				name := prev.Version.Path
				for _, v := range versions {
					if v.Version == st.SelectedVersion && v.Name != "" {
						name = v.Name
						break
					}
				}
				if name == "" {
					name = prev.Artifact.Path
				}
				if name == "" {
					name = st.Title
				}
				st.File = &views.DocumentFile{ID: id, Version: st.SelectedVersion, Name: filepath.Base(name), Size: prev.Version.Size, Hash: prev.Version.ContentHash}
			}
			st.Truncated = prev.Truncated
			st.Text = prev.Content
			st.Notice = strings.TrimSpace(prev.Notice)
			switch {
			case prev.Truncated && st.Notice == "":
				st.Notice = "文件较大，仅显示部分内容。"
			case !prev.Binary && st.Text == "" && st.Notice == "":
				st.Notice = "文件内容为空。"
			}
		}

		c.postToMain(func() {
			c.mu.Lock()
			stale := c.artPreviewGen.Stale(gen)
			c.mu.Unlock()
			if stale || !c.model.ArtifactPreviewOpen.Peek() {
				return
			}
			if old := c.model.ArtifactPreview.Peek(); old != nil && old.ArtifactID == id {
				if st.Title == "" {
					st.Title = old.Title
				}
				if st.SessionID == "" {
					st.SessionID = old.SessionID
				}
				if st.CurrentVersion == 0 {
					st.CurrentVersion = old.CurrentVersion
				}
			}
			c.model.SetArtifactPreview(st)
		})
	}()
}

// actionRemoveArtifact 从项目产物移除（保留会话文件与历史版本）。
func (c *Controller) actionRemoveArtifact(artifactID string) {
	id := strings.TrimSpace(artifactID)
	if id == "" {
		return
	}
	c.mu.Lock()
	api, offline := c.api, c.conn.Offline()
	c.mu.Unlock()
	if api == nil || offline {
		c.postToMain(func() {
			c.model.Artifacts.Error.Set("服务未连接，无法移除产物。")
		})
		return
	}
	go func() {
		ctx, cancel := c.reqCtx()
		defer cancel()
		if err := api.ArtifactRemove(ctx, id); err != nil {
			msg := friendlyError(err)
			if msg == "" {
				msg = "移除产物失败，请重试。"
			}
			c.postToMain(func() { c.model.Artifacts.Error.Set(msg) })
			return
		}
		c.refreshActiveArtifacts()
		c.markDirty()
	}()
}

// refreshActiveArtifacts 在收到 harness.artifacts.updated 或移除产物后，
// 仅在当前正停留在产物首页或项目页时静默刷新。
func (c *Controller) refreshActiveArtifacts() {
	c.postToMain(func() {
		switch c.model.Page.Peek() {
		case views.PageArtifacts:
			c.actionOpenArtifacts()
		case views.PageArtifactsProject:
			if pid := c.model.Artifacts.ProjectID(); pid != "" {
				c.actionOpenArtifactsProject(pid)
			}
		}
	})
}

func mapArtifactGroups(home *client.ArtifactsHome) []views.ArtifactGroup {
	if home == nil || len(home.Groups) == 0 {
		return nil
	}
	out := make([]views.ArtifactGroup, 0, len(home.Groups))
	for _, g := range home.Groups {
		latest := make([]views.ArtifactItem, 0, len(g.Latest))
		for _, a := range g.Latest {
			latest = append(latest, mapArtifactItem(a))
		}
		out = append(out, views.ArtifactGroup{
			ProjectID:   g.ProjectID,
			ProjectName: g.ProjectName,
			Total:       g.Total,
			Latest:      latest,
		})
	}
	return out
}

func mapArtifactProject(projectID string, page *client.ArtifactsProjectPage, prev []views.ArtifactItem) *views.ArtifactProject {
	items := make([]views.ArtifactItem, 0, len(prev)+len(page.Artifacts))
	seen := make(map[string]bool, len(prev)+len(page.Artifacts))
	for _, it := range prev {
		items = append(items, it)
		seen[it.ID] = true
	}
	if page != nil {
		for _, a := range page.Artifacts {
			it := mapArtifactItem(a)
			if seen[it.ID] {
				continue
			}
			seen[it.ID] = true
			items = append(items, it)
		}
	}
	name := ""
	total := len(items)
	hasMore := false
	if page != nil {
		name = page.ProjectName()
		if page.Total > 0 || len(items) == 0 {
			total = page.Total
		}
		hasMore = page.HasMore
	}
	if name == "" {
		name = projectID
	}
	return &views.ArtifactProject{
		ProjectID:   projectID,
		ProjectName: name,
		Total:       total,
		HasMore:     hasMore,
		Items:       items,
	}
}

func mapArtifactItem(a client.Artifact) views.ArtifactItem {
	ver := a.AvailableVersion
	if ver <= 0 {
		ver = a.CurrentVersion
	}
	title := strings.TrimSpace(a.Title)
	if title == "" {
		title = strings.TrimSpace(a.Path)
	}
	delivered := firstNonEmptyStr(a.LastDeliveredAt, a.UpdatedAt, a.CreatedAt)
	pid := ""
	if a.ProjectID != nil {
		pid = *a.ProjectID
	}
	return views.ArtifactItem{
		ID:            a.ArtifactID,
		Title:         title,
		FileName:      a.Path,
		Type:          a.Type,
		Version:       ver,
		Fallback:      a.Fallback,
		SessionID:     a.SessionID,
		SessionTitle:  a.SessionTitle,
		DeliveredAt:   formatShortTimestamp(delivered),
		DeliveredUnix: parseUnixTimestamp(delivered),
		ProjectID:     pid,
		ProjectName:   a.ProjectName,
	}
}

// parseUnixTimestamp 把 RFC 3339 时间戳转成秒（产物页「最近」排序用）；解析不了返回 0。
func parseUnixTimestamp(raw string) int64 {
	s := strings.TrimSpace(raw)
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.Unix()
		}
	}
	return 0
}

func mapArtifactVersions(vers []client.ArtifactVersion) []views.ArtifactVersionItem {
	if len(vers) == 0 {
		return nil
	}
	out := make([]views.ArtifactVersionItem, 0, len(vers))
	for _, v := range vers {
		out = append(out, views.ArtifactVersionItem{
			Version:   v.Version,
			Name:      v.Path,
			Note:      v.Note,
			CreatedAt: formatShortTimestamp(v.CreatedAt),
			Size:      v.Size,
		})
	}
	return out
}

func firstNonEmptyStr(vs ...string) string {
	for _, v := range vs {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func formatShortTimestamp(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.Local().Format("01-02 15:04")
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.Local().Format("01-02 15:04")
	}
	if len(s) >= 16 {
		return s[:16]
	}
	return s
}

// ---------- 会话回顾与任务复盘（BUG-05，延迟 ack 门禁） ----------

// loadSessionRecap 仅在用户真实打开会话（actionSelectSession）时调用，绝不在后台刷新路径触发。
// 使用 defer_ack=1 获取回顾；只有请求成功解码、且切回主线程时仍停留在该会话与代次并完成 SetRecap 后，
// 才通过 AckRecapShown 幂等确认展示状态。任何失败、解码错误或快速切走都不会提前消耗自动展示资格。
func (c *Controller) loadSessionRecap(ctx context.Context, cancel context.CancelFunc, api API, sessionID string, openGen uint64) {
	defer cancel()
	if api == nil || sessionID == "" {
		return
	}
	res, err := api.SessionRecap(ctx, sessionID)
	if err != nil || res == nil {
		c.mu.Lock()
		still := !c.dead && c.selected == sessionID && !c.recapGen.Stale(openGen)
		c.mu.Unlock()
		if still {
			c.postToMain(func() {
				c.model.RecapLoading.Set(false)
			})
		}
		return
	}

	c.mu.Lock()
	still := !c.dead && c.selected == sessionID && !c.recapGen.Stale(openGen)
	c.mu.Unlock()
	if !still {
		// 响应到达前用户已经切去别的会话：绝不 ack，保留原会话的自动展示资格。
		return
	}

	viewRecap := mapClientRecap(res)
	recapID := ""
	if res.Recap != nil {
		recapID = res.Recap.ID
	}
	shown := viewRecap != nil && viewRecap.Visible()

	c.postToMain(func() {
		c.mu.Lock()
		ok := !c.dead && c.selected == sessionID && !c.recapGen.Stale(openGen)
		curAPI := c.api
		c.mu.Unlock()
		if !ok {
			return
		}
		c.model.RecapLoading.Set(false)
		c.model.SetRecap(viewRecap)
		if curAPI != nil {
			go func() {
				ackCtx, ackCancel := c.reqCtx()
				defer ackCancel()
				_ = curAPI.AckRecapShown(ackCtx, sessionID, recapID, shown)
			}()
		}
	})
}

func mapClientRecap(res *client.SessionRecap) *views.Recap {
	if res == nil || !res.Show {
		return nil
	}
	out := &views.Recap{
		Stale:         res.Stale,
		Fallback:      res.Fallback,
		NextStepDraft: res.NextStep(),
	}
	if res.Recap != nil {
		out.ID = res.Recap.ID
		out.GeneratedAt = formatShortTimestamp(res.Recap.Generated())
		out.CoveredSeq = res.Recap.Covered()
		out.Sections[views.RecapDone] = mapRecapItems(res.Recap.Sections.Done)
		out.Sections[views.RecapPending] = mapRecapItems(res.Recap.Sections.Pending)
		out.Sections[views.RecapNext] = mapRecapItems(res.Recap.Sections.Next)
	}
	if out.ID == "" && out.Fallback == "last_reply" {
		out.ID = "fallback_last_reply"
	}
	if !out.Visible() {
		return nil
	}
	return out
}

func mapRecapItems(src []client.RecapItem) []views.RecapItem {
	if len(src) == 0 {
		return nil
	}
	out := make([]views.RecapItem, 0, len(src))
	for _, it := range src {
		vi := views.RecapItem{
			Text: it.Text,
			Ref:  it.Ref,
			User: it.Source == "user",
		}
		if ref := it.ArtifactOf(); ref != nil {
			vi.ArtifactID = ref.ID
			vi.ArtifactName = ref.Name
		}
		out = append(out, vi)
	}
	return out
}

func (c *Controller) actionRecapJump(seq int) {
	c.postToMain(func() {
		c.model.CloseArtifacts()
		if !c.model.JumpToMessage(seq) {
			c.model.SessionNotice.Set("当前会话中未找到这条依据。")
			return
		}
		if seq <= 0 {
			c.model.Recap.Set(nil)
		}
	})
}

func (c *Controller) actionRecapJumpArtifact(artifactID string) {
	c.actionOpenArtifact(artifactID)
}

func (c *Controller) actionReflectionConfirm(id string) {
	c.decideReflection(id, true)
}

func (c *Controller) actionReflectionDismiss(id string) {
	c.decideReflection(id, false)
}

func (c *Controller) decideReflection(id string, confirm bool) {
	id = strings.TrimSpace(id)
	if id == "" {
		return
	}
	c.mu.Lock()
	api, offline := c.api, c.conn.Offline()
	c.mu.Unlock()
	if api == nil || offline {
		c.postToMain(func() { c.model.SessionError.Set("服务未连接，无法提交复盘决定。") })
		return
	}
	go func() {
		ctx, cancel := c.reqCtx()
		defer cancel()
		var err error
		if confirm {
			_, err = api.ReflectionConfirm(ctx, id)
		} else {
			_, err = api.ReflectionDismiss(ctx, id)
		}
		if err != nil {
			c.postToMain(func() { c.model.SessionError.Set("复盘处理失败：" + friendlyError(err)) })
			return
		}
		notice := "已驳回该复盘候选。"
		if confirm {
			notice = "已确认该复盘候选。"
		}
		c.postToMain(func() {
			c.model.ResolveReflectionCandidate(id)
			c.model.SessionNotice.Set(notice)
		})
		c.markDirty()
	}()
}
