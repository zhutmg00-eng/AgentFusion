package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"

	"agentfusion/native/internal/client"
	"agentfusion/native/internal/views"
)

// actionOpenSettings opens Settings on the default Model Connection section.
func (c *Controller) actionOpenSettings() {
	c.actionOpenSettingsSection(views.SettingsModel)
}

// actionOpenSettingsSection opens the native Settings v1 dialog and refreshes
// authoritative state from /api/settings, /api/models, /api/approval/mode and
// /api/health. Update status is NEVER auto-fetched on open.
func (c *Controller) actionOpenSettingsSection(sec views.SettingsSection) {
	c.postToMain(func() {
		c.model.OpenSettings(sec)
		cur := c.model.Settings.Peek()
		cur.Loading = true
		cur.ModelError = ""
		cur.ModelNotice = ""
		cur.AuxError = ""
		cur.AuxNotice = ""
		cur.ApprovalError = ""
		cur.ApprovalNotice = ""
		c.model.SetSettings(cur, false)
	})
	c.mu.Lock()
	api := c.api
	c.mu.Unlock()
	if api == nil {
		c.updateSettingsState(func(st *views.SettingsState) {
			st.Loading = false
			st.ModelError = "服务未连接，无法读取设置。"
		}, false)
		return
	}
	go func() {
		ctx, cancel := c.reqCtx()
		defer cancel()
		c.loadSettingsSnapshot(ctx, api, true)
		// Opening Settings straight onto a wired section loads that section too.
		c.prefetchSettingsSection(ctx, api, sec)
	}()
}

func (c *Controller) loadSettingsSnapshot(ctx context.Context, api API, syncForm bool) {
	// Health 复用 probeLoop / connect 最近一次 /api/health 的结果（About 信息
	// 里的 wiring/errors 变化不频繁，探测循环本来就定期拉它）；还没有缓存时
	// 才与另外三个请求并行补拉一次。Settings / Models / ApprovalMode 三个
	// 互相独立的请求并行发出（手写 goroutine + WaitGroup，不引依赖）。
	c.mu.Lock()
	hResp := c.health
	c.mu.Unlock()
	fetchHealth := hResp == nil
	var (
		wg      sync.WaitGroup
		stResp  *client.Settings
		stErr   error
		modResp *client.ModelsResponse
		modErr  error
		apResp  *client.ApprovalModeResult
		apErr   error
	)
	wg.Add(3)
	go func() { defer wg.Done(); stResp, stErr = api.Settings(ctx) }()
	go func() { defer wg.Done(); modResp, modErr = api.Models(ctx) }()
	go func() { defer wg.Done(); apResp, apErr = api.ApprovalMode(ctx) }()
	if fetchHealth {
		wg.Add(1)
		go func() { defer wg.Done(); hResp, _ = api.Health(ctx) }()
	}
	wg.Wait()
	if fetchHealth && hResp != nil {
		c.mu.Lock()
		c.health = hResp
		c.mu.Unlock()
	}

	if hResp != nil {
		c.mu.Lock()
		c.modelOK = modelReady(hResp)
		c.mu.Unlock()
		c.publish()
	}

	c.updateSettingsState(func(st *views.SettingsState) {
		st.Loading = false
		if stErr != nil {
			st.ModelError = friendlyError(stErr)
		} else if stResp != nil {
			applyServerSettings(st, stResp)
		}
		if modErr == nil && modResp != nil {
			applyServerModels(st, modResp)
		}
		if apErr != nil {
			st.ApprovalError = friendlyError(apErr)
		} else if apResp != nil && apResp.Mode != "" {
			st.ApprovalMode = apResp.Mode
			st.ApprovalReviewer = apResp.ReviewModel
			st.ApprovalReviewerSetting = apResp.ReviewSetting
			st.ReviewUnavailable = apResp.ReviewUnavailable
		}
		if hResp != nil {
			applyHealthAbout(st, hResp)
		}
	}, syncForm)
}

// actionSaveConnection updates provider, gateway URL and optionally the
// write-only API key via PUT /api/settings.
//
//   - apiKey == nil: preserve existing key
//   - *apiKey == "": clear stored key
//   - *apiKey != "": save or replace key
//
// Failure keeps inputs untouched and displays the server error inline.
func (c *Controller) actionSaveConnection(provider, gatewayURL string, apiKey *string) {
	c.mu.Lock()
	api := c.api
	c.mu.Unlock()
	if api == nil {
		c.updateSettingsState(func(st *views.SettingsState) {
			st.ModelError = "服务未连接，无法保存设置。"
		}, false)
		return
	}

	c.updateSettingsState(func(st *views.SettingsState) {
		st.Saving = true
		st.ModelError = ""
		st.ModelNotice = ""
	}, false)

	req := client.UpdateSettingsRequest{}
	if p := strings.TrimSpace(provider); p != "" {
		req.Provider = &p
	}
	if u := strings.TrimSpace(gatewayURL); u != "" {
		req.GatewayURL = &u
	}
	if apiKey != nil {
		val := *apiKey
		req.APIKey = &val
	}

	go func() {
		ctx, cancel := c.reqCtx()
		defer cancel()
		updated, err := api.UpdateSettings(ctx, req)
		if err != nil {
			c.updateSettingsState(func(st *views.SettingsState) {
				st.Saving = false
				st.ModelError = friendlyError(err)
			}, false)
			return
		}

		// Refresh catalog and health from server so ModelReady & models stay authoritative.
		modResp, _ := api.Models(ctx)
		hResp, _ := api.Health(ctx)
		if hResp != nil {
			c.mu.Lock()
			c.modelOK = modelReady(hResp)
			c.mu.Unlock()
			c.publish()
		}

		notice := "连接设置已保存。"
		if apiKey != nil {
			if *apiKey == "" {
				notice = "密钥已清除。"
			} else {
				notice = "密钥已保存（" + views.CredentialPersistenceLabel(updated.APIKeyConfigured, updated.CredentialPersistence) + "）。"
			}
		}

		c.postToMain(func() {
			// Clear the write-only API key input strictly after server confirmation.
			c.model.SettingsAPIKey.Set("")
			cur := c.model.Settings.Peek()
			cur.Saving = false
			cur.ModelError = ""
			cur.ModelNotice = notice
			applyServerSettings(&cur, updated)
			if modResp != nil {
				applyServerModels(&cur, modResp)
			}
			if hResp != nil {
				applyHealthAbout(&cur, hResp)
			}
			c.model.SetSettings(cur, true)
		})
	}()
}

// actionRefreshModels triggers POST /api/models/refresh and lists GET /api/models.
func (c *Controller) actionRefreshModels() {
	c.mu.Lock()
	api := c.api
	c.mu.Unlock()
	if api == nil {
		c.updateSettingsState(func(st *views.SettingsState) {
			st.ModelError = "服务未连接，无法刷新模型。"
		}, false)
		return
	}
	c.updateSettingsState(func(st *views.SettingsState) {
		st.RefreshingModels = true
		st.ModelError = ""
		st.ModelNotice = ""
	}, false)

	go func() {
		ctx, cancel := c.reqCtx()
		defer cancel()
		refreshed, err := api.RefreshModels(ctx)
		if err != nil {
			c.updateSettingsState(func(st *views.SettingsState) {
				st.RefreshingModels = false
				st.ModelError = friendlyError(err)
			}, false)
			return
		}
		listed, listErr := api.Models(ctx)
		if listErr == nil && listed != nil {
			refreshed = listed
		}
		hResp, _ := api.Health(ctx)
		if hResp != nil {
			c.mu.Lock()
			c.modelOK = modelReady(hResp)
			c.mu.Unlock()
			c.publish()
		}
		c.updateSettingsState(func(st *views.SettingsState) {
			st.RefreshingModels = false
			if refreshed != nil {
				applyServerModels(st, refreshed)
			}
			if hResp != nil {
				applyHealthAbout(st, hResp)
			}
			if refreshed != nil && refreshed.GatewayOK {
				st.ModelNotice = fmt.Sprintf("已刷新模型目录，共 %d 个可用模型。", len(refreshed.Data))
			} else if refreshed != nil && refreshed.GatewayError != "" {
				st.ModelError = refreshed.GatewayError
			}
		}, false)
	}()
}

// actionVerifyModel runs POST /api/models/verify for a manual model ID.
func (c *Controller) actionVerifyModel(modelID string) {
	modelID = strings.TrimSpace(modelID)
	if modelID == "" {
		return
	}
	c.mu.Lock()
	api := c.api
	c.mu.Unlock()
	if api == nil {
		c.updateSettingsState(func(st *views.SettingsState) {
			st.ModelError = "服务未连接，无法验证模型。"
		}, false)
		return
	}
	c.updateSettingsState(func(st *views.SettingsState) {
		st.VerifyingModel = true
		st.ModelError = ""
		st.ModelNotice = ""
	}, false)

	go func() {
		ctx, cancel := c.reqCtx()
		defer cancel()
		res, err := api.VerifyModel(ctx, modelID)
		if err != nil {
			c.updateSettingsState(func(st *views.SettingsState) {
				st.VerifyingModel = false
				st.VerifyDone = true
				st.VerifyOK = false
				st.VerifyModelID = modelID
				st.VerifyMessage = friendlyError(err)
			}, false)
			return
		}
		c.updateSettingsState(func(st *views.SettingsState) {
			st.VerifyingModel = false
			st.VerifyDone = true
			st.VerifyOK = res.OK
			st.VerifyModelID = modelID
			if res.Model != "" {
				st.VerifyModelID = res.Model
			}
			if res.Message != "" {
				st.VerifyMessage = res.Message
			} else if res.Error != "" {
				st.VerifyMessage = res.Error
			} else if res.OK {
				st.VerifyMessage = "验证通过。"
			} else {
				st.VerifyMessage = "验证未通过。"
			}
		}, false)
	}()
}

// actionSelectModel sets the default model via PUT /api/settings {model}.
// 发起来源决定失败提示落点：设置页里点选就地显示在设置分区；新对话工具条里
// 切换（设置未打开）时镜像到中栏反馈条，否则用户什么都看不到。成功时两种来源
// 都不需要横幅——下拉标签自己换掉了（SettingsState.Model 由响应更新）。
func (c *Controller) actionSelectModel(modelID string) {
	modelID = strings.TrimSpace(modelID)
	if modelID == "" {
		return
	}
	// 动作从视图事件进入（主线程），这里 Peek 是安全的。
	fromSettings := c.model.SettingsOpen.Peek()
	c.mu.Lock()
	api := c.api
	c.mu.Unlock()
	if api == nil {
		msg := "服务未连接，无法切换模型。"
		c.updateSettingsState(func(st *views.SettingsState) {
			st.ModelError = msg
		}, false)
		if !fromSettings {
			c.postToMain(func() { c.model.SetWorkbenchError(msg) })
		}
		return
	}
	c.updateSettingsState(func(st *views.SettingsState) {
		st.Saving = true
		st.ModelError = ""
		st.ModelNotice = ""
	}, false)

	go func() {
		ctx, cancel := c.reqCtx()
		defer cancel()
		updated, err := api.UpdateSettings(ctx, client.UpdateSettingsRequest{Model: &modelID})
		if err != nil {
			reason := friendlyError(err)
			c.updateSettingsState(func(st *views.SettingsState) {
				st.Saving = false
				st.ModelError = reason
			}, false)
			if !fromSettings {
				c.postToMain(func() { c.model.SetWorkbenchError("切换模型失败：" + reason) })
			}
			return
		}
		hResp, _ := api.Health(ctx)
		if hResp != nil {
			c.mu.Lock()
			c.modelOK = modelReady(hResp)
			c.mu.Unlock()
			c.publish()
		}
		c.updateSettingsState(func(st *views.SettingsState) {
			st.Saving = false
			st.ModelError = ""
			applyServerSettings(st, updated)
			if hResp != nil {
				applyHealthAbout(st, hResp)
			}
			st.ModelNotice = "默认模型已设为 " + updated.Model + "。"
		}, false)
	}()
}

// actionSetApprovalMode updates PUT /api/approval/mode.
func (c *Controller) actionSetApprovalMode(mode string) {
	reviewer := c.model.SettingsReviewer.Peek()
	mode = strings.TrimSpace(mode)
	if mode == "" {
		return
	}
	c.mu.Lock()
	api := c.api
	c.mu.Unlock()
	if api == nil {
		c.updateSettingsState(func(st *views.SettingsState) {
			st.ApprovalError = "服务未连接，无法更新审批模式。"
		}, false)
		return
	}
	c.updateSettingsState(func(st *views.SettingsState) {
		st.SavingApproval = true
		st.ApprovalError = ""
		st.ApprovalNotice = ""
	}, false)

	go func() {
		ctx, cancel := c.reqCtx()
		defer cancel()
		res, err := api.SetApprovalMode(ctx, mode, reviewer)
		if err != nil {
			c.updateSettingsState(func(st *views.SettingsState) {
				st.SavingApproval = false
				st.ApprovalError = friendlyError(err)
			}, false)
			return
		}
		if !res.OK {
			msg := res.Error
			if msg == "" {
				msg = "审批模式未能生效。"
			}
			c.updateSettingsState(func(st *views.SettingsState) {
				st.SavingApproval = false
				st.ApprovalError = msg
			}, false)
			return
		}
		c.updateSettingsState(func(st *views.SettingsState) {
			st.SavingApproval = false
			st.ApprovalError = ""
			st.ApprovalMode = res.Mode
			st.ApprovalReviewer = res.ReviewModel
			st.ApprovalReviewerSetting = res.ReviewSetting
			st.ReviewUnavailable = res.ReviewUnavailable
			st.ApprovalNotice = "审批模式已生效：" + views.ApprovalModeLabel(res.Mode) + "。"
			if res.Mode == "assist" {
				st.ApprovalNotice = "已启用自动审批，审批模型为 " + res.ReviewModel + "。"
			}
		}, false)
	}()
}

// actionCheckUpdate explicitly queries GET /api/update/status?refresh=1.
func (c *Controller) actionCheckUpdate() {
	c.mu.Lock()
	api := c.api
	c.mu.Unlock()
	if api == nil {
		c.updateSettingsState(func(st *views.SettingsState) {
			st.UpdateError = "服务未连接，无法检查更新。"
		}, false)
		return
	}
	c.updateSettingsState(func(st *views.SettingsState) {
		st.CheckingUpdate = true
		st.UpdateError = ""
	}, false)

	go func() {
		ctx, cancel := c.reqCtx()
		defer cancel()
		status, err := api.UpdateStatus(ctx, true)
		if err != nil {
			c.updateSettingsState(func(st *views.SettingsState) {
				st.CheckingUpdate = false
				st.UpdateError = friendlyError(err)
			}, false)
			return
		}
		c.updateSettingsState(func(st *views.SettingsState) {
			st.CheckingUpdate = false
			st.UpdateChecked = true
			st.UpdateError = ""
			st.UpdateStatus = status.Status
			st.ReleaseURL = status.ReleaseURL
			st.UpdateStale = status.Stale
			if status.LatestVersion != nil {
				st.LatestVersion = *status.LatestVersion
			} else {
				st.LatestVersion = ""
			}
			if status.CheckedAt != nil {
				st.CheckedAt = *status.CheckedAt
			}
		}, false)
	}()
}

func (c *Controller) updateSettingsState(mutate func(*views.SettingsState), syncForm bool) {
	c.postToMain(func() {
		cur := c.model.Settings.Peek()
		mutate(&cur)
		c.model.SetSettings(cur, syncForm)
	})
}

func applyServerSettings(st *views.SettingsState, s *client.Settings) {
	if s == nil {
		return
	}
	st.Provider = s.Provider
	st.GatewayURL = s.GatewayURL
	st.Model = s.Model
	st.APIKeyConfigured = s.APIKeyConfigured
	st.CredentialPersistence = s.CredentialPersistence
	if s.Version != "" {
		st.Version = s.Version
	}
	if s.Kernel != "" {
		st.Kernel = s.Kernel
	}
	if s.KernelVersion != "" {
		st.KernelVersion = s.KernelVersion
	}
	if s.DataRoot != "" {
		st.DataRoot = s.DataRoot
	}
	if s.WorkspaceRoot != "" {
		st.WorkspaceRoot = s.WorkspaceRoot
	}
	if s.Aux != nil {
		st.AuxModel = strings.TrimSpace(s.Aux.ModelID)
		st.AuxRecapEnabled = s.Aux.RecapEnabled
		st.AuxReflectionEnabled = s.Aux.ReflectionEnabled
		if s.Aux.Recap != nil {
			if s.Aux.Recap.IdleDelayMs > 0 {
				mins := int(math.Round(float64(s.Aux.Recap.IdleDelayMs) / 60000.0))
				if mins < 1 {
					mins = 1
				}
				st.AuxIdleMinutes = mins
			}
			if s.Aux.Recap.DisplayIntervalHours > 0 {
				hrs := int(math.Round(s.Aux.Recap.DisplayIntervalHours))
				if hrs < 1 {
					hrs = 1
				}
				st.AuxDisplayHours = hrs
			}
		}
		st.AuxPriceInput, st.AuxPriceOutput = "", ""
		if s.Aux.Prices != nil {
			st.AuxPriceInput = strconv.FormatFloat(s.Aux.Prices.Input, 'f', -1, 64)
			st.AuxPriceOutput = strconv.FormatFloat(s.Aux.Prices.Output, 'f', -1, 64)
		}
		if s.Aux.MoneyLimit != nil {
			st.AuxMoneyLimit = strconv.FormatFloat(*s.Aux.MoneyLimit, 'f', -1, 64)
		} else {
			st.AuxMoneyLimit = ""
		}
		if s.Aux.Usage != nil {
			st.AuxSpentInput = s.Aux.Usage.Spent.Input
			st.AuxSpentOutput = s.Aux.Usage.Spent.Output
			st.AuxSpentCalls = s.Aux.Usage.Spent.Calls
			st.AuxCostKnown = s.Aux.Usage.CostKnown
			if s.Aux.Usage.Spent.Cost != nil {
				st.AuxSpentCost = *s.Aux.Usage.Spent.Cost
			} else {
				st.AuxSpentCost = 0
			}
		}
	}
}

// actionSaveAuxSettings 保存辅助模型设置（PUT /api/settings {aux:...}，BUG-05），
// 服务端确认后立即同步权威快照与当日预算。
func (c *Controller) actionSaveAuxSettings(req views.AuxSettingsSubmit) {
	c.mu.Lock()
	api := c.api
	c.mu.Unlock()
	if api == nil {
		c.updateSettingsState(func(st *views.SettingsState) {
			st.AuxError = "服务未连接，无法保存辅助模型设置。"
			st.AuxNotice = ""
		}, false)
		return
	}

	var moneyLimit *float64
	if rawLimit := strings.TrimSpace(req.MoneyLimitText); rawLimit != "" {
		v, err := strconv.ParseFloat(rawLimit, 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
			c.updateSettingsState(func(st *views.SettingsState) {
				st.AuxError = "日金额上限必须是大于等于 0 的数字。"
				st.AuxNotice = ""
			}, false)
			return
		}
		moneyLimit = &v
	}

	var prices *client.AuxPricePair
	if moneyLimit != nil || req.PriceInput != "" || req.PriceOutput != "" {
		i, ei := strconv.ParseFloat(strings.TrimSpace(req.PriceInput), 64)
		o, eo := strconv.ParseFloat(strings.TrimSpace(req.PriceOutput), 64)
		if ei != nil || eo != nil || math.IsNaN(i) || math.IsInf(i, 0) || math.IsNaN(o) || math.IsInf(o, 0) || i < 0 || o < 0 {
			c.updateSettingsState(func(st *views.SettingsState) {
				st.AuxError = "请填写该辅助模型每百万 tokens 的输入和输出单价；免费请填 0。"
				st.AuxNotice = ""
			}, false)
			return
		}
		prices = &client.AuxPricePair{Input: i, Output: o}
	}
	auxPayload := &client.AuxSettings{
		Prices:            prices,
		ModelID:           strings.TrimSpace(req.ModelID),
		RecapEnabled:      req.RecapEnabled,
		ReflectionEnabled: req.ReflectionEnabled,
		MoneyLimit:        moneyLimit,
	}
	if req.IdleDelayMinutes > 0 || req.DisplayIntervalHours > 0 {
		recapCfg := &client.AuxRecapConfig{}
		if req.IdleDelayMinutes > 0 {
			recapCfg.IdleDelayMs = req.IdleDelayMinutes * 60 * 1000
		}
		if req.DisplayIntervalHours > 0 {
			recapCfg.DisplayIntervalHours = float64(req.DisplayIntervalHours)
		}
		auxPayload.Recap = recapCfg
	}

	c.updateSettingsState(func(st *views.SettingsState) {
		st.SavingAux = true
		st.AuxError = ""
		st.AuxNotice = ""
	}, false)

	go func() {
		ctx, cancel := c.reqCtx()
		defer cancel()
		updated, err := api.UpdateSettings(ctx, client.UpdateSettingsRequest{Aux: auxPayload})
		if err != nil {
			c.updateSettingsState(func(st *views.SettingsState) {
				st.SavingAux = false
				st.AuxError = friendlyError(err)
			}, false)
			return
		}
		c.updateSettingsState(func(st *views.SettingsState) {
			st.SavingAux = false
			st.AuxError = ""
			if auxPayload.ModelID == "" {
				st.AuxNotice = "已停用辅助模型，标题与回顾将回退本地处理。"
			} else {
				st.AuxNotice = "辅助模型设置已保存。"
			}
			applyServerSettings(st, updated)
		}, true)
	}()
}

func applyServerModels(st *views.SettingsState, m *client.ModelsResponse) {
	if m == nil {
		return
	}
	opts := make([]views.ModelOption, 0, len(m.Data))
	for _, d := range m.Data {
		if d.ID == "" {
			continue
		}
		name := d.Name
		if name == "" {
			name = d.DisplayName
		}
		opts = append(opts, views.ModelOption{ID: d.ID, Name: name, Source: d.Source, Vision: d.HasVision()})
	}
	st.Models = opts
	st.GatewayOK = m.GatewayOK
	st.GatewayError = m.GatewayError
	if m.CurrentModel != "" {
		st.Model = m.CurrentModel
	}
}

func applyHealthAbout(st *views.SettingsState, h *client.Health) {
	if h == nil {
		return
	}
	if h.Version != "" {
		st.Version = h.Version
	}
	st.ModelTransport = h.Gateway.ModelTransport
	st.CatalogTransport = h.Gateway.CatalogTransport
	st.SessionCompute = h.Gateway.SessionCompute
	if h.Kernel != "" {
		st.Kernel = h.Kernel
	}
	if h.KernelVersion != "" {
		st.KernelVersion = h.KernelVersion
	}
	if h.DataRoot != "" {
		st.DataRoot = h.DataRoot
	}
	if h.WorkspaceRoot != "" {
		st.WorkspaceRoot = h.WorkspaceRoot
	}
	if len(h.Wiring) > 0 && string(h.Wiring) != "null" {
		st.Wiring = parseWiring(h.Wiring)
	}
	if len(h.Errors) > 0 && string(h.Errors) != "null" {
		st.Errors = parseHealthErrors(h.Errors)
	} else {
		st.Errors = nil
	}
}

func parseWiring(raw json.RawMessage) []views.ModuleStatus {
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil || len(m) == 0 {
		return nil
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]views.ModuleStatus, 0, len(keys))
	for _, k := range keys {
		val := m[k]
		switch v := val.(type) {
		case bool:
			out = append(out, views.ModuleStatus{Name: k, OK: v})
		case string:
			ok := v == "ok" || v == "ready" || v == "enabled" || v == "live"
			out = append(out, views.ModuleStatus{Name: k, OK: ok, Detail: v})
		case map[string]any:
			ok := true
			if b, has := v["ok"].(bool); has {
				ok = b
			}
			detail := ""
			if errStr, has := v["error"].(string); has && errStr != "" {
				ok = false
				detail = errStr
			}
			out = append(out, views.ModuleStatus{Name: k, OK: ok, Detail: detail})
		default:
			out = append(out, views.ModuleStatus{Name: k, OK: val != nil})
		}
	}
	return out
}

func parseHealthErrors(raw json.RawMessage) []string {
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil || len(m) == 0 {
		return nil
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []string
	for _, k := range keys {
		out = append(out, fmt.Sprintf("%s: %v", k, m[k]))
	}
	return out
}

// friendlyError extracts the server's JSON {"error": "..."} message when
// present so inline errors are human-readable instead of raw JSON payloads.
func friendlyError(err error) string {
	if err == nil {
		return ""
	}
	var cerr *client.Error
	if errors.As(err, &cerr) {
		if cerr.Body != "" {
			var payload struct {
				Error   string `json:"error"`
				Message string `json:"message"`
			}
			if json.Unmarshal([]byte(cerr.Body), &payload) == nil {
				if strings.TrimSpace(payload.Error) != "" {
					return strings.TrimSpace(payload.Error)
				}
				if strings.TrimSpace(payload.Message) != "" {
					return strings.TrimSpace(payload.Message)
				}
			}
		}
		if cerr.Kind == client.KindNetwork {
			return "网络请求失败或超时，请稍后重试。"
		}
		if cerr.Kind == client.KindConflict {
			return "操作冲突（409），已刷新最新状态。"
		}
	}
	return err.Error()
}
