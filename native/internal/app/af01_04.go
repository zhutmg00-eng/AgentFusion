package app

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/client"
	"agentfusion/native/internal/views"
)

/* ----------------------------------------------------- DTO conversions */

func toClientImages(imgs []views.DraftImage) []client.ImageInput {
	if len(imgs) == 0 {
		return nil
	}
	out := make([]client.ImageInput, 0, len(imgs))
	for _, img := range imgs {
		if len(img.Data) == 0 {
			continue
		}
		out = append(out, client.ImageInput{
			Name:       img.Name,
			MimeType:   img.MimeType,
			DataBase64: base64.StdEncoding.EncodeToString(img.Data),
		})
	}
	return out
}

func toClientRefs(refs []views.DraftReference) []client.ReferenceInput {
	if len(refs) == 0 {
		return nil
	}
	out := make([]client.ReferenceInput, 0, len(refs))
	for _, r := range refs {
		out = append(out, client.ReferenceInput{
			Kind:                r.Kind,
			Path:                r.Path,
			FileID:              r.FileID,
			ArtifactID:          r.ArtifactID,
			Version:             r.Version,
			StartLine:           r.StartLine,
			EndLine:             r.EndLine,
			ExpectedContentHash: r.ContentHash,
			ExpectedFileHash:    r.FileHash,
		})
	}
	return out
}

func viewTurnChanges(list []client.TurnChangeRecord) []views.TurnChangeGroup {
	if len(list) == 0 {
		return nil
	}
	out := make([]views.TurnChangeGroup, 0, len(list))
	for _, rec := range list {
		entries := make([]views.TurnChangeItem, 0, len(rec.Entries))
		for _, e := range rec.Entries {
			entries = append(entries, viewTurnChangeEntry(e))
		}
		out = append(out, views.TurnChangeGroup{
			TurnID:            rec.TurnID,
			IsGit:             rec.IsGit,
			TurnStatus:        rec.TurnStatus,
			CaptureStatus:     rec.CaptureStatus,
			SummaryState:      rec.SummaryState,
			ControlledCount:   rec.ControlledCount,
			UnattributedCount: rec.UnattributedCount,
			Warnings:          append([]string(nil), rec.Warnings...),
			Entries:           entries,
		})
	}
	return out
}

func viewTurnChangeEntry(e client.TurnChangeEntry) views.TurnChangeItem {
	return views.TurnChangeItem{
		ID:               e.ID,
		Path:             e.Path,
		OutsideRoot:      e.OutsideRoot,
		ChangeType:       e.ChangeType,
		Attribution:      e.Attribution,
		AttributionLabel: e.AttributionLabel,
		Tools:            append([]string(nil), e.Tools...),
		MixedAttribution: e.MixedAttribution,
		Binary:           e.Binary,
		TooLarge:         e.TooLarge,
		Incomplete:       e.Incomplete,
		DiffStatus:       e.DiffStatus,
		StatusNote:       e.StatusNote,
		Reason:           e.Reason,
		OldSize:          e.OldSize,
		NewSize:          e.NewSize,
		Additions:        e.Additions,
		Deletions:        e.Deletions,
		HunkCount:        e.HunkCount,
	}
}

func viewDiffHunks(hunks []client.DiffHunk) []views.DiffHunkView {
	if len(hunks) == 0 {
		return nil
	}
	out := make([]views.DiffHunkView, 0, len(hunks))
	for _, h := range hunks {
		lines := make([]views.DiffLineView, 0, len(h.Lines))
		for _, l := range h.Lines {
			oldN, newN := 0, 0
			if l.OldLine != nil {
				oldN = *l.OldLine
			}
			if l.NewLine != nil {
				newN = *l.NewLine
			}
			lines = append(lines, views.DiffLineView{
				Type:    l.Type,
				OldLine: oldN,
				NewLine: newN,
				Text:    l.Text,
			})
		}
		out = append(out, views.DiffHunkView{Header: h.Header, Lines: lines})
	}
	return out
}

func viewGoalChecklist(gc *client.GoalChecklist) *views.GoalChecklistView {
	if gc == nil {
		return nil
	}
	items := make([]views.GoalCriterionView, 0, len(gc.Items))
	for _, it := range gc.Items {
		evs := make([]views.GoalEvidenceView, 0, len(it.Evidence))
		for _, ev := range it.Evidence {
			code, hasCode := 0, false
			if ev.ExitCode != nil {
				code = *ev.ExitCode
				hasCode = true
			}
			evs = append(evs, views.GoalEvidenceView{
				ID:            ev.ID,
				Kind:          ev.Kind,
				Summary:       ev.Summary,
				Command:       ev.Command,
				ExitCode:      code,
				HasExitCode:   hasCode,
				OutputExcerpt: ev.OutputExcerpt,
				ArtifactID:    ev.ArtifactID,
				Version:       ev.Version,
				Title:         ev.Title,
				Path:          ev.Path,
				URL:           ev.URL,
				LineRange:     ev.LineRange,
				Stale:         ev.Stale,
				StaleReason:   ev.StaleReason,
				ValidForPass:  ev.ValidForPass,
			})
		}
		items = append(items, views.GoalCriterionView{
			ID:                 it.ID,
			Description:        it.Description,
			Source:             it.Source,
			Status:             it.Status,
			Stale:              it.Stale,
			Reason:             it.Reason,
			Evidence:           evs,
			ValidEvidenceCount: it.ValidEvidenceCount,
		})
	}
	return &views.GoalChecklistView{
		ContractStatus: gc.ContractStatus,
		PlanDraftOnly:  gc.PlanDraftOnly,
		PlanArtifactID: gc.PlanArtifactID,
		PlanVersion:    gc.PlanVersion,
		Total:          gc.Total,
		Passed:         gc.Passed,
		Failed:         gc.Failed,
		Blocked:        gc.Blocked,
		Pending:        gc.Pending,
		Stale:          gc.Stale,
		Label:          gc.Label,
		AllPassed:      gc.AllPassed,
		Items:          items,
	}
}

func viewVisionModels(list []client.ModelEntry) []views.ModelOption {
	out := make([]views.ModelOption, 0, len(list))
	for _, m := range list {
		name := m.DisplayName
		if name == "" {
			name = m.Name
		}
		if name == "" {
			name = m.ID
		}
		out = append(out, views.ModelOption{ID: m.ID, Name: name, Source: m.Source, Vision: true})
	}
	return out
}

func viewStaleItems(list []client.StaleReferenceInfo) []views.StaleRefItem {
	out := make([]views.StaleRefItem, 0, len(list))
	for _, it := range list {
		out = append(out, views.StaleRefItem{
			Path:               it.Path,
			StartLine:          it.StartLine,
			EndLine:            it.EndLine,
			Reason:             it.Reason,
			Message:            it.Message,
			CurrentContentHash: it.CurrentContentHash,
			CurrentFileHash:    it.CurrentFileHash,
		})
	}
	return out
}

/* ----------------------------------------------------- AF01: Image Actions */

func (c *Controller) actionPickImages() {
	if c.opts.PickImages == nil {
		return
	}
	go func() {
		paths, err := c.opts.PickImages()
		if err != nil {
			msg := "选择图片失败：" + err.Error()
			c.postToMain(func() {
				if c.model.Selected.Peek() == "" {
					c.model.NewTaskError.Set(msg)
				} else {
					c.model.SessionError.Set(msg)
				}
			})
			return
		}
		if len(paths) == 0 {
			return
		}
		c.actionAddImageFiles(paths)
	}()
}

// actionAddImageFiles reads dropped or picked PNG/JPEG files off the main thread,
// validates magic/size/pixels, and stages thumbnails onto views.Model on the main thread.
func (c *Controller) actionAddImageFiles(paths []string) {
	if len(paths) == 0 {
		return
	}
	copied := append([]string(nil), paths...)
	go func() {
		for _, p := range copied {
			f, err := os.Open(p)
			if err != nil {
				msg := "无法读取图片 " + filepath.Base(p) + "：" + err.Error()
				c.postToMain(func() {
					if c.model.Selected.Peek() == "" {
						c.model.NewTaskError.Set(msg)
					} else {
						c.model.SessionError.Set(msg)
					}
				})
				continue
			}
			data, rerr := io.ReadAll(io.LimitReader(f, views.MaxDraftImageBytes+1))
			_ = f.Close()
			if rerr != nil {
				msg := "读取图片失败：" + rerr.Error()
				c.postToMain(func() {
					if c.model.Selected.Peek() == "" {
						c.model.NewTaskError.Set(msg)
					} else {
						c.model.SessionError.Set(msg)
					}
				})
				continue
			}
			img, verr := views.ValidateDraftImage(filepath.Base(p), data)
			if verr != nil {
				msg := verr.Error()
				c.postToMain(func() {
					if c.model.Selected.Peek() == "" {
						c.model.NewTaskError.Set(msg)
					} else {
						c.model.SessionError.Set(msg)
					}
				})
				continue
			}
			staged := img
			c.postToMain(func() { _ = c.model.AddDraftImage(staged) })
		}
	}()
}

func (c *Controller) loadSessionImageThumb(ctx context.Context, sessionID, fileID string) *ui.Bitmap {
	c.mu.Lock()
	api := c.api
	c.mu.Unlock()
	if api == nil || sessionID == "" || fileID == "" {
		return nil
	}
	body, err := api.PreviewStream(ctx, sessionID, fileID, 0)
	if err != nil {
		return nil
	}
	defer func() { _ = body.Close() }()
	data, err := io.ReadAll(io.LimitReader(body, views.MaxDraftImageBytes+1))
	if err != nil || len(data) == 0 || len(data) > views.MaxDraftImageBytes {
		return nil
	}
	bmp, err := ui.DecodeBitmapScaled(data, 480)
	if err != nil {
		return nil
	}
	return bmp
}

/* ------------------------------------------------- AF02: Reference Actions */

func (c *Controller) searchReferences(ctx context.Context, projectID, sessionID, query string) ([]views.ReferenceCandidate, error) {
	c.mu.Lock()
	api := c.api
	c.mu.Unlock()
	if api == nil {
		return nil, errors.New("服务未连接")
	}
	resp, err := api.SearchReferences(ctx, projectID, sessionID, query, 30)
	if err != nil || resp == nil {
		return nil, err
	}
	out := make([]views.ReferenceCandidate, 0, len(resp.Items))
	for _, it := range resp.Items {
		out = append(out, views.ReferenceCandidate{
			ID:             it.ID,
			Kind:           it.Kind,
			Name:           it.Name,
			Dir:            it.Dir,
			Path:           it.Path,
			DisplayPath:    it.DisplayPath,
			DuplicateName:  it.DuplicateName,
			Size:           it.Size,
			FileID:         it.FileID,
			ArtifactID:     it.ArtifactID,
			Version:        it.Version,
			CurrentVersion: it.CurrentVersion,
			IsLatest:       it.IsLatest,
			Title:          it.Title,
			Format:         it.Format,
			ContentHash:    it.ContentHash,
			IsText:         it.IsText,
		})
	}
	return out, nil
}

func (c *Controller) resolveReference(ctx context.Context, projectID, sessionID string, ref views.DraftReference) (views.DraftReference, error) {
	c.mu.Lock()
	api := c.api
	c.mu.Unlock()
	if api == nil {
		return views.DraftReference{}, errors.New("服务未连接")
	}
	resp, err := api.ResolveReferences(ctx, projectID, sessionID, toClientRefs([]views.DraftReference{ref}))
	if err != nil {
		return views.DraftReference{}, errors.New(friendlyError(err))
	}
	if resp == nil || len(resp.References) == 0 {
		return views.DraftReference{}, errors.New("未能解析引用材料")
	}
	r := resp.References[0]
	return views.DraftReference{
		ID:          r.ID,
		Kind:        r.Kind,
		Label:       r.Label,
		Path:        r.Path,
		DisplayPath: r.DisplayPath,
		Name:        r.Name,
		Dir:         r.Dir,
		FileID:      r.FileID,
		ArtifactID:  r.ArtifactID,
		Version:     r.Version,
		StartLine:   r.StartLine,
		EndLine:     r.EndLine,
		LineCount:   r.LineCount,
		TotalLines:  r.TotalLines,
		ContentHash: r.ContentHash,
		FileHash:    r.FileHash,
		Bytes:       r.Bytes,
		Stale:       r.Stale,
	}, nil
}

/* ------------------------------------------- AF01 + AF02: Full Send Action */

func (c *Controller) actionSubmitFull(req views.MessageSubmit) {
	req.Text = strings.TrimSpace(req.Text)
	if req.Text == "" && req.Markdown == "" && len(req.Images) == 0 && len(req.References) == 0 {
		return
	}
	d := c.model.Current()
	steering := d.Running()
	level := thinkingLevel(c.model.Effort.Peek())
	if steering && (len(req.Images) > 0 || len(req.References) > 0) {
		c.model.SessionError.Set("运行中插话暂不支持附加图片或材料引用，请等待本轮结束后发送（草稿已保留）。")
		return
	}
	if steering || (len(req.Images) == 0 && len(req.References) == 0 && req.ImagePolicy == "" && req.Model == "" && !req.ConfirmStale) {
		c.actionSubmit(req.Text, req.Markdown)
		return
	}
	if !c.submitting.CompareAndSwap(false, true) {
		return
	}
	c.invalidateFreshInstall()

	c.mu.Lock()
	api, sel, offline := c.api, c.selected, c.conn.Offline()
	c.mu.Unlock()
	if api == nil || offline || sel == "" {
		c.submitting.Store(false)
		return
	}

	opts := client.SendMessageOptions{
		Content:       req.Text,
		Markdown:      req.Markdown,
		ThinkingLevel: level,
		Images:        toClientImages(req.Images),
		ImagePolicy:   req.ImagePolicy,
		Model:         req.Model,
		References:    toClientRefs(req.References),
		ConfirmStale:  req.ConfirmStale,
	}

	go func() {
		defer c.submitting.Store(false)
		ctx, cancel := c.reqCtx()
		defer cancel()
		res, err := withAdmission(c, ctx, api, sel, "send:"+sel, func(ctx context.Context) (*client.SendMessageResult, error) {
			return api.SendMessageFull(ctx, sel, opts)
		})
		if err != nil {
			if vc, ok := client.ParseVisionConflict(err); ok {
				choice := &views.VisionChoiceState{
					TargetModel:  vc.Model,
					VisionModels: viewVisionModels(vc.VisionModels),
					HasText:      req.Text != "" || req.Markdown != "" || len(req.References) > 0,
					IsNewTask:    false,
					SubmitReq:    req,
				}
				c.postToMain(func() { c.model.VisionChoice.Set(choice) })
				return
			}
			if sc, ok := client.ParseStaleReferenceConflict(err); ok {
				notice := &views.StaleRefNotice{
					Message:   sc.Error,
					Items:     viewStaleItems(sc.StaleReferences),
					IsNewTask: false,
					SubmitReq: req,
				}
				c.postToMain(func() { c.model.StaleRefChoice.Set(notice) })
				return
			}
			msg := friendlyError(err)
			c.postToMain(func() { c.model.SessionError.Set(msg) })
			c.markDirty()
			c.publish()
			return
		}
		if res != nil && res.Session != nil {
			c.mu.Lock()
			prev := c.sessions[sel]
			updated := slimSession(res.Session)
			if len(updated.Files) == 0 && len(prev.Files) > 0 {
				updated.Files = prev.Files
			}
			if len(updated.TurnChanges) == 0 && len(prev.TurnChanges) > 0 {
				updated.TurnChanges = prev.TurnChanges
			}
			if updated.GoalChecklist == nil && prev.GoalChecklist != nil {
				updated.GoalChecklist = prev.GoalChecklist
			}
			if updated.Swarm == nil {
				updated.Swarm = prev.Swarm
			}
			c.sessions[sel] = updated
			c.mu.Unlock()
		}
		c.postToMain(func() {
			c.model.SessionError.Set("")
			c.model.VisionChoice.Set(nil)
			c.model.StaleRefChoice.Set(nil)
			c.model.ClearSentDraft(sel, req.Text, req.Markdown)
		})
		c.markDirty()
		c.publish()
	}()
}

/* ------------------------------------------------ AF03: Open Diff Action */

func (c *Controller) actionOpenDiff(turnID, entryID string) {
	c.mu.Lock()
	api, sel := c.api, c.selected
	c.mu.Unlock()
	if api == nil || sel == "" || turnID == "" || entryID == "" {
		return
	}
	c.model.DiffPreview.Set(&views.DiffPreviewState{
		Open:      true,
		Loading:   true,
		SessionID: sel,
		TurnID:    turnID,
	})
	go func() {
		ctx, cancel := c.reqCtx()
		defer cancel()
		resp, err := api.TurnChangeDiff(ctx, sel, turnID, entryID, "")
		c.postToMain(func() {
			cur := c.model.DiffPreview.Peek()
			if cur == nil || !cur.Open || cur.TurnID != turnID {
				return
			}
			if err != nil || resp == nil {
				c.model.DiffPreview.Set(&views.DiffPreviewState{
					Open:      true,
					Loading:   false,
					Error:     friendlyError(err),
					SessionID: sel,
					TurnID:    turnID,
				})
				return
			}
			c.model.DiffPreview.Set(&views.DiffPreviewState{
				Open:          true,
				Loading:       false,
				SessionID:     sel,
				TurnID:        turnID,
				Entry:         viewTurnChangeEntry(resp.Entry),
				Hunks:         viewDiffHunks(resp.Entry.Hunks),
				CaptureStatus: resp.CaptureStatus,
				Warnings:      append([]string(nil), resp.Warnings...),
			})
		})
	}()
}

/* -------------------------------------------- AF04: Revalidate Goal Item */

func (c *Controller) actionRevalidateGoal(criterionID string) {
	c.mu.Lock()
	api, sel := c.api, c.selected
	c.mu.Unlock()
	if api == nil || sel == "" || criterionID == "" {
		return
	}
	c.invalidateFreshInstall()
	go func() {
		ctx, cancel := c.reqCtx()
		defer cancel()
		updated, err := api.RevalidateGoalCriterion(ctx, sel, criterionID, "用户标记需重新验证")
		if err != nil {
			msg := friendlyError(err)
			c.postToMain(func() { c.model.SessionError.Set(msg) })
			return
		}
		if updated != nil {
			c.mu.Lock()
			if fs, ok := c.sessions[sel]; ok {
				fs.GoalChecklist = updated
				fs.GoalProgress = &client.GoalProgress{
					ContractStatus: updated.ContractStatus,
					PlanDraftOnly:  updated.PlanDraftOnly,
					Total:          updated.Total,
					Passed:         updated.Passed,
					Failed:         updated.Failed,
					Blocked:        updated.Blocked,
					Pending:        updated.Pending,
					Stale:          updated.Stale,
					Label:          updated.Label,
					AllPassed:      updated.AllPassed,
				}
				c.sessions[sel] = fs
			}
			c.mu.Unlock()
		}
		c.markDirty()
		c.publish()
	}()
}
