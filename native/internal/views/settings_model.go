// 设置 · 模型连接分区。

package views

import (
	"fmt"
	"slices"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/components"
)

func settingsModelSection(m *Model, a Actions) {
	st := func() SettingsState { return m.Settings.Get() }
	saveConn := func(key *string) {
		if a.OnSaveConnection != nil {
			a.OnSaveConnection(m.SettingsProvider.Peek(), strings.TrimSpace(m.SettingsGatewayURL.Peek()), key)
		}
	}

	settingsPageTitle("模型连接", "服务商、网关地址与只写密钥；新任务和子代理默认使用这里选中的模型。")

	// 就地结果 / 错误（出错不清空输入）。
	ui.Show(func() bool { return st().ModelError != "" }, func() {
		inlineMessage(func() string { return st().ModelError }, components.ToneFailed)
	})
	ui.Show(func() bool { return st().ModelNotice != "" }, func() {
		inlineMessage(func() string { return st().ModelNotice }, components.ToneDone)
	})

	// ---- 连接 ----
	settingsGroupHeader("连接", func() {
		revert := components.Button("还原", func() {
			cur := m.Settings.Peek()
			if cur.Provider != "" {
				m.SettingsProvider.Set(cur.Provider)
			}
			m.SettingsGatewayURL.Set(cur.GatewayURL)
		})
		revert.Tooltip("放弃未保存的服务商与地址修改")
		revert.Disabled(func() bool {
			cur := st()
			return cur.Saving || (m.SettingsProvider.Get() == cur.Provider && m.SettingsGatewayURL.Get() == cur.GatewayURL)
		})
		save := components.ButtonOf(components.ButtonAccent, "保存连接", components.IconSave, func() {
			// 只保存服务商与地址，保留现有密钥（api_key 省略）。
			saveConn(nil)
		})
		save.Disabled(func() bool { return st().Saving })
	})

	providerIDs := make([]string, 0, len(KnownProviders))
	for _, p := range KnownProviders {
		providerIDs = append(providerIDs, p.ID)
	}
	components.SettingsCard(components.IconCloud, "模型服务商", "选中的服务商决定默认网关地址；保存连接只改服务商与地址，保留现有密钥。", func() {
		ui.SelectNamed(m.SettingsProvider, func() []string {
			cur := m.SettingsProvider.Get()
			if cur != "" && !slices.Contains(providerIDs, cur) {
				return append(slices.Clone(providerIDs), cur)
			}
			return providerIDs
		}, func(id string) string {
			for _, p := range KnownProviders {
				if p.ID == id {
					return p.Label + " (" + p.ID + ")"
				}
			}
			return id
		}).Label("服务商").OnChange(func() {
			nextProv := m.SettingsProvider.Peek()
			if def := providerDefaultURL(nextProv); def != "" && isKnownDefaultURL(m.SettingsGatewayURL.Peek()) {
				m.SettingsGatewayURL.Set(def)
			}
		}).Style(s.Width(settingsControlWidth))
	})
	components.SettingsCard(components.IconGlobe, "网关地址", "OpenAI 兼容 /v1 接口；留空或换服务商时使用其官方地址。", func() {
		ui.TextInput(m.SettingsGatewayURL).
			Placeholder("https://api.openai.com/v1").
			Label("网关地址").
			Style(s.Width(settingsControlWidth), s.Font(components.FontMono), s.FontSize(components.FontSizeCaption))
	})

	// 只写密钥：保持（不填，保存连接即保留）/ 替换（填入后替换）/ 清除。
	settingsCardWithBody(components.IconKey, "API 密钥", "只写不读：保存后不会回显、不写日志；Windows 下用 DPAPI 加密保存。", func() {
		components.DynamicStatusBadge(
			func() string {
				cur := st()
				return CredentialPersistenceLabel(cur.APIKeyConfigured, cur.CredentialPersistence)
			},
			func() components.Tone {
				cur := st()
				return credentialTone(cur.APIKeyConfigured, cur.CredentialPersistence)
			},
		)
	}, func() {
		ui.Row().Style(components.HRow, s.MinWidth(0)).Children(func() {
			ui.TextInput(m.SettingsAPIKey).
				Password(true).
				Placeholder("输入新的 API Key（提交后清空，绝不回显）").
				Label("API Key").
				Style(s.Grow(1), s.MinWidth(0))
			// 未配置：保存密钥；已配置：替换密钥。两者都只在输入非空时可点。
			ui.Show(func() bool { return !st().APIKeyConfigured }, func() {
				btn := components.ButtonOf(components.ButtonAccent, "保存密钥", components.IconKey, func() {
					key := strings.TrimSpace(m.SettingsAPIKey.Peek())
					if key != "" {
						saveConn(&key)
					}
				})
				btn.Disabled(func() bool { return st().Saving || strings.TrimSpace(m.SettingsAPIKey.Get()) == "" })
			}, func() {
				btn := components.ButtonOf(components.ButtonAccent, "替换密钥", components.IconKey, func() {
					key := strings.TrimSpace(m.SettingsAPIKey.Peek())
					if key != "" {
						saveConn(&key)
					}
				})
				btn.Disabled(func() bool { return st().Saving || strings.TrimSpace(m.SettingsAPIKey.Get()) == "" })
			})
			clearBtn := components.DangerButton("清除密钥", func() {
				empty := ""
				saveConn(&empty)
			})
			clearBtn.Disabled(func() bool { return st().Saving || !st().APIKeyConfigured })
		})
		ui.Text(func() string {
			if st().APIKeyConfigured {
				return "保持：留空并点「保存连接」即保留现有密钥；替换：填入新密钥后点「替换密钥」；清除：删除已保存的密钥。"
			}
			return "填入密钥后点「保存密钥」；也可以先保存服务商与地址，稍后再填。"
		}).Style(s.FontSize(components.FontSizeCaption), s.LineHeight(components.LineHeightCaption), s.TextColor(components.Text3Color))
	})

	// ---- 模型 ----
	settingsGroupHeader("模型", nil)

	settingsCardWithBody(components.IconSparkle, "默认模型", "来自服务端模型目录；目录里没有时可手动填写并验证。", func() {
		ui.Text(func() string {
			if cur := st().Model; cur != "" {
				return cur
			}
			return "未选择"
		}).Style(s.Font(components.FontMono), s.FontSize(components.FontSizeCaption), s.TextColor(components.Text2Color), s.SingleLine(true))
		refreshBtn := components.ButtonOf(components.ButtonStandard, "刷新模型", components.IconRefresh, func() {
			if a.OnRefreshModels != nil {
				a.OnRefreshModels()
			}
		})
		refreshBtn.Disabled(func() bool { return st().RefreshingModels || st().Saving })
	}, func() {
		ui.Show(func() bool { return st().GatewayError != "" }, func() {
			inlineMessage(func() string { return "网关提示：" + st().GatewayError }, components.ToneRunning)
		})
		ui.Show(func() bool { return st().RefreshingModels }, func() {
			components.Status("正在刷新模型目录…", components.ToneRunning).Style(components.MotionAppear)
		})

		modelsMemo := ui.NewMemoFunc(func() []ModelOption { return m.Settings.Get().Models }, slices.Equal[[]ModelOption])
		ui.Show(func() bool { return len(modelsMemo.Get()) == 0 }, func() {
			components.Muted("暂无目录模型；请先保存连接并点击「刷新模型」，或在下方输入手动模型 ID 并验证。")
		}, func() {
			ui.Column().Style(s.Gap(components.GapTight), s.MinWidth(0)).Children(func() {
				ui.For(modelsMemo, func(item ModelOption) string { return item.ID }, func(item ModelOption) {
					modelID := item.ID
					isCurrent := func() bool { return m.Settings.Get().Model == modelID }
					ui.Row().Style(components.HRow, s.Padding(components.PadRowY, components.PadRowX), s.Radius(components.RadiusSm), s.MinHeight(components.ControlHeight+components.PadRowY),
						components.MotionStatus, s.Background(s.Transparent), s.When(isCurrent, s.Background(components.SubtleColor))).Children(func() {
						components.DynamicGlyph(func() components.Tone {
							if isCurrent() {
								return components.ToneDone
							}
							return components.TonePending
						}, components.GlyphSm)
						ui.Text(modelID).Style(s.Font(components.FontMono), s.FontSize(components.FontSizeBody), s.TextColor(components.TextColor), s.Grow(1), s.SingleLine(true), s.MinWidth(0))
						ui.Show(isCurrent, func() {
							components.Badge("当前默认", components.ToneDone).Style(components.MotionAppear)
						}, func() {
							btn := components.SubtleButton("设为默认", func() {
								if a.OnSelectModel != nil {
									a.OnSelectModel(modelID)
								}
							})
							btn.Label("设为默认 " + modelID)
							btn.Disabled(func() bool { return st().Saving })
						})
					})
				})
			})
		})
	})

	settingsCardWithBody(components.IconCheck, "手动模型 ID 与显式验证", "目标模型不在目录里时，先验证再设为默认。", nil, func() {
		ui.Row().Style(components.HRow, s.MinWidth(0)).Children(func() {
			ui.TextInput(m.SettingsManualModel).
				Placeholder("例如：gpt-4.1-mini 或 deepseek-chat").
				Label("手动模型 ID").
				Style(s.Grow(1), s.MinWidth(0), s.Font(components.FontMono))
			verifyBtn := components.ButtonOf(components.ButtonStandard, "验证模型", components.IconCheck, func() {
				id := strings.TrimSpace(m.SettingsManualModel.Peek())
				if id != "" && a.OnVerifyModel != nil {
					a.OnVerifyModel(id)
				}
			})
			verifyBtn.Disabled(func() bool { return st().VerifyingModel || strings.TrimSpace(m.SettingsManualModel.Get()) == "" })
			useBtn := components.AccentButton("使用手动模型", func() {
				id := strings.TrimSpace(m.SettingsManualModel.Peek())
				if id != "" && a.OnSelectModel != nil {
					a.OnSelectModel(id)
				}
			})
			useBtn.Disabled(func() bool { return st().Saving || strings.TrimSpace(m.SettingsManualModel.Get()) == "" })
		})
		// 额度提示：验证前就说清楚，不是失败后才说。
		ui.Row().Style(components.HRow, s.Gap(components.SpaceXS), s.Align(s.Start)).Children(func() {
			components.Icon(components.IconInfo, components.IconSm, components.Text3Color).Style(s.MarginTop(components.Space2XS))
			ui.Text("验证会发起一次简短推理请求，可能消耗账号额度。").Style(s.FontSize(components.FontSizeCaption), s.LineHeight(components.LineHeightCaption), s.TextColor(components.Text3Color))
		})
		ui.Show(func() bool { return st().VerifyingModel }, func() {
			components.Status("正在验证…", components.ToneRunning).Style(components.MotionAppear)
		})
	})

	ui.Show(func() bool { return st().VerifyDone && !st().VerifyingModel }, func() {
		components.DynamicInfoBar(
			func() components.Tone {
				if st().VerifyOK {
					return components.ToneDone
				}
				return components.ToneFailed
			},
			func() string {
				cur := st()
				if cur.VerifyOK {
					return "验证通过（" + cur.VerifyModelID + "）"
				}
				return "验证未通过（" + cur.VerifyModelID + "）"
			},
			components.InfoBarParts{Message: func() {
				components.InfoMessage(func() string {
					return st().VerifyMessage + " · 验证会发起一次简短推理请求，可能消耗账号额度。"
				})
			}},
		)
	})

	// ---- 辅助模型（03-aux-model / BUG-05 最小可用配置表单，复用既有设置卡片组件） ----
	settingsGroupHeader("辅助模型（标题 / 回顾 / 复盘）", nil)
	ui.Show(func() bool { return st().AuxError != "" }, func() {
		inlineMessage(func() string { return st().AuxError }, components.ToneFailed)
	})
	ui.Show(func() bool { return st().AuxNotice != "" }, func() {
		inlineMessage(func() string { return st().AuxNotice }, components.ToneDone)
	})
	settingsCardWithBody(components.IconSparkle, "后台辅助模型与预算", "留空则不调用辅助模型，标题走本地回退；复盘默认关闭。", func() {
		current := func() string {
			if cur := st().AuxModel; cur != "" {
				return cur
			}
			return "未配置（本地回退）"
		}
		ui.Text(current).Tooltip(current).Style(s.MaxWidth(settingsNavWidth), s.Font(components.FontMono), s.FontSize(components.FontSizeCaption), s.TextColor(components.Text2Color), s.SingleLine(true))
	}, func() {
		ui.Row().Style(components.HRow, s.Gap(components.SpaceS), s.MinWidth(0)).Children(func() {
			ui.TextInput(m.SettingsAuxModel).
				Placeholder("已验证辅助模型 ID（留空 = 关闭）").
				Label("辅助模型 ID").
				Style(s.Grow(1), s.MinWidth(0), s.Font(components.FontMono))
			clearAux := components.SubtleButton("清空", func() { m.SettingsAuxModel.Set("") })
			clearAux.Label("清空辅助模型")
		})
		// 目录很长时也用一个可键盘浏览的菜单，保留手动录入和清空。
		ui.Show(func() bool { return len(st().Models) > 0 }, func() {
			ui.Row().Style(components.HRow, s.Gap(components.SpaceS), s.MinWidth(0)).Children(func() {
				components.Caption("从目录选择")
				ui.SelectNamed(m.SettingsAuxModel, func() []string {
					models := st().Models
					ids := make([]string, 0, len(models))
					for _, model := range models {
						ids = append(ids, model.ID)
					}
					return ids
				}, func(id string) string {
					if id == "" {
						return "选择辅助模型"
					}
					return id
				}).Label("辅助模型目录").Style(s.MaxWidth(settingsControlWidth))
			})
		})
		ui.Row().Style(components.HRow, s.Gap(components.Space2XL), s.MinWidth(0)).Children(func() {
			ui.Switch(m.SettingsAuxRecap, "会话回顾").Label("会话回顾开关")
			ui.Switch(m.SettingsAuxReflection, "任务复盘").Label("任务复盘开关")
		})
		ui.Row().Style(s.Align(s.End), s.Gap(components.SpaceS), s.MinWidth(0)).Children(func() {
			field := func(value *ui.Signal[string], name, placeholder string) {
				ui.Column().Style(s.Gap(components.SpaceXS), s.Width(settingsShortFieldWidth)).Children(func() {
					components.Caption(name)
					ui.TextInput(value).Placeholder(placeholder).Label(name).Style(s.Width(s.Fill))
				})
			}
			field(m.SettingsAuxDisplayHours, "回顾展示间隔（小时）", "72")
			field(m.SettingsAuxIdleMinutes, "回顾空闲准备（分钟）", "10")
			field(m.SettingsAuxMoneyLimit, "日金额上限", "不限")
			ui.Spacer()
			saveAux := components.AccentButton("保存辅助设置", func() {
				if a.OnSaveAuxSettings == nil {
					return
				}
				a.OnSaveAuxSettings(AuxSettingsSubmit{
					ModelID:              strings.TrimSpace(m.SettingsAuxModel.Peek()),
					RecapEnabled:         m.SettingsAuxRecap.Peek(),
					ReflectionEnabled:    m.SettingsAuxReflection.Peek(),
					IdleDelayMinutes:     parsePosInt(m.SettingsAuxIdleMinutes.Peek(), 10),
					DisplayIntervalHours: parsePosInt(m.SettingsAuxDisplayHours.Peek(), 72),
					MoneyLimitText:       strings.TrimSpace(m.SettingsAuxMoneyLimit.Peek()),
					PriceInput:           strings.TrimSpace(m.SettingsAuxPriceInput.Peek()), PriceOutput: strings.TrimSpace(m.SettingsAuxPriceOutput.Peek()),
				})
			})
			saveAux.Disabled(func() bool { return st().SavingAux || st().Saving })
		})
		ui.Watch(func() string { return m.SettingsAuxModel.Get() }, func(now, was string) {
			if now != was && now != st().AuxModel {
				m.SettingsAuxPriceInput.Set("")
				m.SettingsAuxPriceOutput.Set("")
			}
		})
		ui.Show(func() bool { return strings.TrimSpace(m.SettingsAuxMoneyLimit.Get()) != "" }, func() {
			ui.Row().Style(components.HRow, s.Gap(components.SpaceM), s.Wrap(true)).Children(func() {
				for _, pair := range []struct {
					label string
					sig   *ui.Signal[string]
				}{{"输入单价", m.SettingsAuxPriceInput}, {"输出单价", m.SettingsAuxPriceOutput}} {
					ui.Column().Style(s.Width(settingsPriceFieldWidth), s.Gap(components.SpaceXS)).Children(func() {
						components.Caption(pair.label + "（美元/百万 tokens）")
						ui.TextInput(pair.sig).Label(pair.label).Placeholder("免费请填 0").Style(s.Width(s.Fill))
					})
				}
			})
		})
		ui.Text(func() string {
			cur := st()
			costStr := "费用未知"
			if cur.AuxCostKnown {
				costStr = fmt.Sprintf("$%.4f", cur.AuxSpentCost)
			}
			return fmt.Sprintf("今日辅助用量：%d 次调用 · 输入 %d / 输出 %d tokens · %s",
				cur.AuxSpentCalls, cur.AuxSpentInput, cur.AuxSpentOutput, costStr)
		}).Style(components.MetaText)
	})
}

func parsePosInt(raw string, fallback int) int {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fallback
	}
	n := 0
	for _, r := range raw {
		if r < '0' || r > '9' {
			return fallback
		}
		n = n*10 + int(r-'0')
	}
	if n <= 0 {
		return fallback
	}
	return n
}
