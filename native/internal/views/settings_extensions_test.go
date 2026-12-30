package views

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// TestSettingsExtensionsSection 走通扩展分区：服务器/插件列表来自快照，
// 启停、移除、重载、添加、安装、卸载都只上抛回调；本区不放「下一阶段」占位。
func TestSettingsExtensionsSection(t *testing.T) {
	var (
		toggles     []string // "name:enable"
		removed     []string
		reloadMCP   int
		reloadPlg   int
		added       []string // name|command|args
		uninstalled []string
		installed   []string
	)

	m := demoModel(StateReady)
	m.SetSettings(SettingsState{
		MCP: &MCPSnapshot{TotalServers: 2, ConnectedServers: 1, TotalTools: 5, Servers: []MCPServer{
			{Name: "filesystem", State: "connected", Source: "global", Enabled: true, Transport: "stdio", ToolCount: 5},
			{Name: "search", State: "error", Source: "project", Enabled: false, Transport: "stdio", ToolCount: 0, LastError: "spawn npx ENOENT"},
		}},
		Plugins: &PluginSnapshot{TotalPlugins: 1, ActivePlugins: 1, TotalTools: 3, TotalHooks: 1, Plugins: []PluginInfo{
			{ID: "notes", Name: "笔记工具", Version: "1.2.0", State: "active", Enabled: true, ToolCount: 3, HookCount: 1},
		}},
	}, true)

	act := Actions{
		OnReloadMCP:     func() { reloadMCP++ },
		OnReloadPlugins: func() { reloadPlg++ },
		OnToggleMCPServer: func(name string, enable bool) {
			toggles = append(toggles, name+":"+map[bool]string{true: "on", false: "off"}[enable])
		},
		OnRemoveMCPServer: func(name string) { removed = append(removed, name) },
		OnAddMCPServer:    func(name, command, args string) { added = append(added, name+"|"+command+"|"+args) },
		OnInstallPlugin:   func(dir string) { installed = append(installed, dir) },
		OnRemovePlugin:    func(id string) { uninstalled = append(uninstalled, id) },
	}

	tt := openTester(t, m, act, 1320, 860)
	defer tt.Close()

	if err := tt.Click("设置"); err != nil {
		t.Fatalf("点击设置: %v", err)
	}
	tt.Advance(50 * time.Millisecond)
	if err := tt.Click("扩展"); err != nil {
		t.Fatalf("切换到扩展区: %v", err)
	}
	tt.Advance(50 * time.Millisecond)

	// 服务器与插件快照：名称、状态、来源标签、摘要与错误都要出现。
	for _, want := range []string{"filesystem", "search", "已连接", "异常", "全局", "项目", "1/2 已连接", "5 个工具", "spawn npx ENOENT", "笔记工具", "1.2.0", "1/1 启用"} {
		if !tt.HasText(want) {
			t.Errorf("扩展区缺少文案 %q: %q", want, tt.Texts())
		}
	}
	if tt.HasText("下一阶段") {
		t.Fatalf("扩展区已接通后端，不应再显示下一阶段占位: %q", tt.Texts())
	}
	for _, name := range []string{"重载 MCP", "重载插件", "添加服务器", "安装"} {
		if _, ok := tt.AccessNamed(name); !ok {
			t.Errorf("扩展区缺少可访问名称 %q", name)
		}
	}

	// 启停按服务端启用状态给出相反操作；移除、重载只上抛。
	if err := tt.Click("停用 filesystem"); err != nil {
		t.Fatalf("点击停用: %v", err)
	}
	if err := tt.Click("启用 search"); err != nil {
		t.Fatalf("点击启用: %v", err)
	}
	if err := tt.Click("移除 search"); err != nil {
		t.Fatalf("点击移除: %v", err)
	}
	if len(toggles) != 2 || toggles[0] != "filesystem:off" || toggles[1] != "search:on" {
		t.Errorf("启停回调不对: %v", toggles)
	}
	if len(removed) != 1 || removed[0] != "search" {
		t.Errorf("移除回调不对: %v", removed)
	}

	if err := tt.Click("重载 MCP"); err != nil {
		t.Fatalf("点击重载 MCP: %v", err)
	}
	if err := tt.Click("重载插件"); err != nil {
		t.Fatalf("点击重载插件: %v", err)
	}
	if reloadMCP != 1 || reloadPlg != 1 {
		t.Errorf("重载回调 mcp=%d plugins=%d", reloadMCP, reloadPlg)
	}

	// 添加服务器：名称与命令都非空才可点；参数原样上抛（由入口修剪）。
	addBtn, ok := tt.AccessByRole(ui.RoleButton, "添加服务器")
	if !ok {
		t.Fatal("没有添加服务器按钮")
	}
	if !addBtn.Disabled {
		t.Error("名称与命令为空时添加服务器应禁用")
	}
	if err := tt.Focus("名称"); err != nil {
		t.Fatalf("聚焦名称: %v", err)
	}
	tt.Type("fs")
	if err := tt.Focus("命令"); err != nil {
		t.Fatalf("聚焦命令: %v", err)
	}
	tt.Type("npx")
	if err := tt.Focus("参数"); err != nil {
		t.Fatalf("聚焦参数: %v", err)
	}
	tt.Type("-y x")
	tt.Advance(50 * time.Millisecond)
	if err := tt.Click("添加服务器"); err != nil {
		t.Fatalf("点击添加服务器: %v", err)
	}
	if len(added) != 1 || added[0] != "fs|npx|-y x" {
		t.Errorf("添加服务器回调不对: %v", added)
	}
	// 清空只重置本地输入，不发请求。
	if err := tt.Click("清空"); err != nil {
		t.Fatalf("点击清空: %v", err)
	}
	if m.SettingsMCPName.Peek() != "" || m.SettingsMCPCommand.Peek() != "" || m.SettingsMCPArgs.Peek() != "" {
		t.Errorf("清空后输入应重置: %q %q %q", m.SettingsMCPName.Peek(), m.SettingsMCPCommand.Peek(), m.SettingsMCPArgs.Peek())
	}

	// 卸载插件。
	if err := tt.Click("卸载 笔记工具"); err != nil {
		t.Fatalf("点击卸载: %v", err)
	}
	if len(uninstalled) != 1 || uninstalled[0] != "notes" {
		t.Errorf("卸载回调不对: %v", uninstalled)
	}

	// 从目录安装（安装卡在面板底部，先像用户一样下滚）。
	tt.Scroll(ui.Point{X: 760, Y: 430}, 0, 600)
	tt.Advance(50 * time.Millisecond)
	if err := tt.Focus("插件目录"); err != nil {
		t.Fatalf("聚焦插件目录: %v", err)
	}
	tt.Type(`D:\plugins\my-tool`)
	tt.Advance(50 * time.Millisecond)
	if err := tt.Click("安装"); err != nil {
		t.Fatalf("点击安装: %v", err)
	}
	if len(installed) != 1 || installed[0] != `D:\plugins\my-tool` {
		t.Errorf("安装回调不对: %v", installed)
	}

	// 列表渲染不应有未跟踪读取。
	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("扩展区存在未跟踪读取: %v", u)
	}
}

// TestSettingsExtensionsBusyDisablesWrites 确认处理中时所有写操作按钮禁用。
func TestSettingsExtensionsBusyDisablesWrites(t *testing.T) {
	m := demoModel(StateReady)
	m.SetSettings(SettingsState{
		MCP:            &MCPSnapshot{TotalServers: 1, Servers: []MCPServer{{Name: "filesystem", State: "connected", Source: "global", Enabled: true, Transport: "stdio", ToolCount: 5}}},
		Plugins:        &PluginSnapshot{TotalPlugins: 1, Plugins: []PluginInfo{{ID: "notes", Name: "笔记工具", State: "active"}}},
		ExtensionsBusy: true,
	}, true)

	tt := openTester(t, m, Actions{}, 1320, 860)
	defer tt.Close()
	if err := tt.Click("设置"); err != nil {
		t.Fatalf("点击设置: %v", err)
	}
	tt.Advance(50 * time.Millisecond)
	if err := tt.Click("扩展"); err != nil {
		t.Fatalf("切换到扩展区: %v", err)
	}
	tt.Advance(50 * time.Millisecond)

	if !tt.HasText("正在处理…") {
		t.Errorf("处理中应显示状态: %q", tt.Texts())
	}
	for _, name := range []string{"重载 MCP", "重载插件", "停用 filesystem", "移除 filesystem", "卸载 笔记工具", "清空"} {
		b, ok := tt.AccessByRole(ui.RoleButton, name)
		if !ok {
			t.Errorf("缺少按钮 %q", name)
			continue
		}
		if !b.Disabled {
			t.Errorf("处理中 %q 应禁用", name)
		}
	}
}

// TestSettingsExtensionsEmptyState 确认没有快照时显示空态而不是崩溃。
func TestSettingsExtensionsEmptyState(t *testing.T) {
	m := demoModel(StateReady)
	tt := openTester(t, m, Actions{}, 1320, 860)
	defer tt.Close()
	if err := tt.Click("设置"); err != nil {
		t.Fatalf("点击设置: %v", err)
	}
	tt.Advance(50 * time.Millisecond)
	if err := tt.Click("扩展"); err != nil {
		t.Fatalf("切换到扩展区: %v", err)
	}
	tt.Advance(50 * time.Millisecond)
	for _, want := range []string{"尚未配置 MCP 服务器。", "尚未安装插件。", "未加载"} {
		if !tt.HasText(want) {
			t.Errorf("空态缺少 %q: %q", want, tt.Texts())
		}
	}
}
