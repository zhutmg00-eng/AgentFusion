package views

import (
	"fmt"
	"slices"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/components"
)

// mcpServerEqual compares two server snapshots field by field (MCPServer is
// comparable, so slices.Equal would do; this keeps the memo signature explicit).
func mcpServerEqual(a, b MCPServer) bool {
	return a == b
}

// pluginInfoEqual compares two plugin snapshots field by field.
func pluginInfoEqual(a, b PluginInfo) bool {
	return a == b
}

// mcpServerStatus maps the server state to the Chinese label and tone shown
// beside the server name. Unknown states show the raw state in pending grey.
func mcpServerStatus(state string) (string, components.Tone) {
	switch state {
	case "connected":
		return "已连接", components.ToneDone
	case "connecting":
		return "连接中", components.ToneRunning
	case "error":
		return "异常", components.ToneFailed
	case "disconnected":
		return "未连接", components.TonePending
	default:
		return state, components.TonePending
	}
}

// mcpSourceLabel maps the config source to the Chinese tag shown in the list.
func mcpSourceLabel(source string) (string, bool) {
	switch source {
	case "global":
		return "全局", true
	case "project":
		return "项目", true
	case "runtime":
		return "运行时", true
	case "":
		return "", false
	default:
		return source, true
	}
}

// pluginStatus maps the plugin state to the Chinese label and tone.
func pluginStatus(state string) (string, components.Tone) {
	switch state {
	case "active":
		return "已激活", components.ToneDone
	case "inactive":
		return "未启用", components.TonePending
	case "error":
		return "异常", components.ToneFailed
	default:
		return state, components.TonePending
	}
}

// mcpSummary is the caption beside the MCP group header.
func mcpSummary(snap *MCPSnapshot) string {
	if snap == nil {
		return "未加载"
	}
	return fmt.Sprintf("%d/%d 已连接 · %d 个工具", snap.ConnectedServers, snap.TotalServers, snap.TotalTools)
}

// pluginSummary is the caption beside the plugin group header.
func pluginSummary(snap *PluginSnapshot) string {
	if snap == nil {
		return "未加载"
	}
	return fmt.Sprintf("%d/%d 启用 · %d 个工具 · %d 个钩子", snap.ActivePlugins, snap.TotalPlugins, snap.TotalTools, snap.TotalHooks)
}

// extensionsInputEnabled reports whether the three MCP form signals have a
// trimmed non-empty name and command.
func mcpFormReady(name, command string) bool {
	return strings.TrimSpace(name) != "" && strings.TrimSpace(command) != ""
}

// settingsExtensionsSection 渲染扩展分区（GET /api/mcp + GET /api/plugins）。
// 服务器与插件列表只读展示来自服务端的快照；添加、启停、移除、安装、卸载与重载
// 都只调用 Actions 回调，由入口发请求、等服务确认后更新快照，界面不自己改状态。
// 本轮只提供 stdio 传输的添加表单；HTTP/SSE 服务器在 mcp.json 中配置后重载。
func settingsExtensionsSection(m *Model, a Actions) {
	st := func() SettingsState { return m.Settings.Get() }
	busy := func() bool { return st().ExtensionsBusy }

	settingsPageTitle("扩展", "MCP 服务器与插件为代理增加工具；重载后新工具在下一条消息生效。")

	// 就地结果 / 错误。
	ui.Show(func() bool { return st().ExtensionsError != "" }, func() {
		inlineMessage(func() string { return st().ExtensionsError }, components.ToneFailed)
	})
	ui.Show(func() bool { return st().ExtensionsNotice != "" }, func() {
		inlineMessage(func() string { return st().ExtensionsNotice }, components.ToneDone)
	})
	ui.Show(busy, func() {
		components.Status("正在处理…", components.ToneRunning).Style(components.MotionAppear)
	})

	// ---- MCP 服务器 ----
	serversMemo := ui.NewMemoFunc(func() []MCPServer {
		if snap := m.Settings.Get().MCP; snap != nil {
			return snap.Servers
		}
		return nil
	}, func(a, b []MCPServer) bool { return slices.EqualFunc(a, b, mcpServerEqual) })

	settingsGroupHeader("MCP 服务器", func() {
		ui.Text(func() string { return mcpSummary(st().MCP) }).
			Style(s.FontSize(components.FontSizeCaption), s.TextColor(components.Text2Color))
		reloadBtn := components.SubtleButton("重载 MCP", func() {
			if a.OnReloadMCP != nil {
				a.OnReloadMCP()
			}
		})
		reloadBtn.Disabled(busy)
	})

	ui.Show(func() bool { return len(serversMemo.Get()) == 0 }, func() {
		components.Muted("尚未配置 MCP 服务器。")
	}, func() {
		ui.Column().Style(components.CardSurface, s.Padding(components.PadRowY, 0), s.MinWidth(0), s.Shrink(0), s.Overflow(s.Clip)).Children(func() {
			ui.For(serversMemo, func(srv MCPServer) string { return srv.Name }, func(srv MCPServer) {
				name := srv.Name
				stateLabel, stateTone := mcpServerStatus(srv.State)
				ui.Row().Style(
					components.HRow, s.Width(s.Fill), s.Align(s.Center), s.Gap(components.SpaceM),
					s.Padding(components.PadRowY, components.PadCardX), s.MinHeight(components.ControlHeight+components.PadRowY),
				).Children(func() {
					ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(components.GapTight)).Children(func() {
						ui.Row().Style(components.HRow).Children(func() {
							components.BodyStrong(name).Style(s.SingleLine(true), s.MinWidth(0))
							components.Status(stateLabel, stateTone)
							if label, ok := mcpSourceLabel(srv.Source); ok {
								components.Tag(label)
							}
						})
						// 第二行：传输方式与工具数；出错时改为显示错误（单行 + 完整 Tooltip）。
						if srv.LastError != "" {
							ui.Text(srv.LastError).Style(
								s.FontSize(components.FontSizeCaption), s.LineHeight(components.LineHeightCaption),
								s.TextColor(components.RedColor), s.SingleLine(true), s.MinWidth(0),
							).Tooltip(srv.LastError)
						} else {
							components.Caption(fmt.Sprintf("%s · %d 个工具", srv.Transport, srv.ToolCount))
						}
					})
					// 右侧：按当前启用状态给出相反的操作；状态来自服务端快照，不在本地翻转。
					if srv.Enabled {
						btn := components.SubtleButton("停用", func() {
							if a.OnToggleMCPServer != nil {
								a.OnToggleMCPServer(name, false)
							}
						})
						btn.Label("停用 " + name)
						btn.Disabled(busy)
					} else {
						btn := components.SubtleButton("启用", func() {
							if a.OnToggleMCPServer != nil {
								a.OnToggleMCPServer(name, true)
							}
						})
						btn.Label("启用 " + name)
						btn.Disabled(busy)
					}
					removeBtn := components.DangerButton("移除", func() {
						if a.OnRemoveMCPServer != nil {
							a.OnRemoveMCPServer(name)
						}
					})
					removeBtn.Label("移除 " + name)
					removeBtn.Disabled(busy)
				})
			})
		})
	})

	settingsCardWithBody(components.IconPlug, "添加 MCP 服务器",
		"stdio 传输：填写启动命令与参数（空格分隔）；保存后自动连接并写入全局配置。", nil, func() {
			ui.Row().Style(components.HRow, s.MinWidth(0)).Children(func() {
				ui.TextInput(m.SettingsMCPName).Placeholder("名称，例如 filesystem").Label("名称").
					Style(s.Grow(1), s.MinWidth(0))
				ui.TextInput(m.SettingsMCPCommand).Placeholder("命令，例如 npx").Label("命令").
					Style(s.Grow(1), s.MinWidth(0))
			})
			ui.Row().Style(components.HRow, s.MinWidth(0)).Children(func() {
				ui.TextInput(m.SettingsMCPArgs).Placeholder(`参数（空格分隔），例如 -y @modelcontextprotocol/server-filesystem D:\workspace`).Label("参数").
					Style(s.Grow(1), s.MinWidth(0))
				addBtn := components.AccentButton("添加服务器", func() {
					if a.OnAddMCPServer != nil {
						a.OnAddMCPServer(strings.TrimSpace(m.SettingsMCPName.Peek()), strings.TrimSpace(m.SettingsMCPCommand.Peek()), strings.TrimSpace(m.SettingsMCPArgs.Peek()))
					}
				})
				addBtn.Disabled(func() bool { return busy() || !mcpFormReady(m.SettingsMCPName.Get(), m.SettingsMCPCommand.Get()) })
				clearBtn := components.SubtleButton("清空", func() {
					m.SettingsMCPName.Set("")
					m.SettingsMCPCommand.Set("")
					m.SettingsMCPArgs.Set("")
				})
				clearBtn.Disabled(busy)
			})
			components.Caption("暂只支持 stdio；HTTP/SSE 服务器可在 mcp.json 中配置后重载。")
		})

	// ---- 插件 ----
	pluginsMemo := ui.NewMemoFunc(func() []PluginInfo {
		if snap := m.Settings.Get().Plugins; snap != nil {
			return snap.Plugins
		}
		return nil
	}, func(a, b []PluginInfo) bool { return slices.EqualFunc(a, b, pluginInfoEqual) })

	settingsGroupHeader("插件", func() {
		ui.Text(func() string { return pluginSummary(st().Plugins) }).
			Style(s.FontSize(components.FontSizeCaption), s.TextColor(components.Text2Color))
		reloadBtn := components.SubtleButton("重载插件", func() {
			if a.OnReloadPlugins != nil {
				a.OnReloadPlugins()
			}
		})
		reloadBtn.Disabled(busy)
	})

	ui.Show(func() bool { return len(pluginsMemo.Get()) == 0 }, func() {
		components.Muted("尚未安装插件。")
	}, func() {
		ui.Column().Style(components.CardSurface, s.Padding(components.PadRowY, 0), s.MinWidth(0), s.Shrink(0), s.Overflow(s.Clip)).Children(func() {
			ui.For(pluginsMemo, func(p PluginInfo) string { return p.ID }, func(p PluginInfo) {
				id, name := p.ID, p.Name
				stateLabel, stateTone := pluginStatus(p.State)
				ui.Row().Style(
					components.HRow, s.Width(s.Fill), s.Align(s.Center), s.Gap(components.SpaceM),
					s.Padding(components.PadRowY, components.PadCardX), s.MinHeight(components.ControlHeight+components.PadRowY),
				).Children(func() {
					ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(components.GapTight)).Children(func() {
						ui.Row().Style(components.HRow).Children(func() {
							components.BodyStrong(name).Style(s.SingleLine(true), s.MinWidth(0))
							if id != name {
								components.Tag(id)
							}
							components.Status(stateLabel, stateTone)
							if p.Version != "" && p.Version != "0.0.0" {
								components.Tag("v" + p.Version)
							}
						})
						ui.Row().Style(components.HRow, s.MinWidth(0)).Children(func() {
							if p.Description != "" {
								ui.Text(p.Description).Style(
									s.FontSize(components.FontSizeCaption), s.LineHeight(components.LineHeightCaption),
									s.TextColor(components.Text2Color), s.SingleLine(true), s.MinWidth(0), s.Grow(1),
								).Tooltip(p.Description)
							} else {
								ui.Spacer()
							}
							components.Caption(fmt.Sprintf("%d 个工具 · %d 个钩子", p.ToolCount, p.HookCount))
						})
					})
					removeBtn := components.DangerButton("卸载", func() {
						if a.OnRemovePlugin != nil {
							a.OnRemovePlugin(id)
						}
					})
					removeBtn.Label("卸载 " + name)
					removeBtn.Disabled(busy)
				})
			})
		})
	})

	settingsCardWithBody(components.IconExtension, "从目录安装插件",
		"选择一个包含 plugin.json 清单的本地目录；安装后自动激活。", nil, func() {
			ui.Row().Style(components.HRow, s.MinWidth(0)).Children(func() {
				ui.TextInput(m.SettingsPluginDir).Placeholder(`插件目录路径，例如 D:\plugins\my-tool`).Label("插件目录").
					Style(s.Grow(1), s.MinWidth(0))
				installBtn := components.AccentButton("安装", func() {
					if a.OnInstallPlugin != nil {
						a.OnInstallPlugin(strings.TrimSpace(m.SettingsPluginDir.Peek()))
					}
				})
				installBtn.Disabled(func() bool { return busy() || strings.TrimSpace(m.SettingsPluginDir.Get()) == "" })
			})
			components.Caption("粘贴本地目录路径。")
		})
}
