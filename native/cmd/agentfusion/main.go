// Command agentfusion is the native desktop shell for AgentFusion
// (docs/MYGO_DESKTOP.md §3): it resolves the data root, launches the bundled
// Node service through the host protocol and shows the MyGo workbench.
//
// 开发运行：AGENTFUSION_INSTALL_DIR=D:\AgentFusion go run ./cmd/agentfusion
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/app"
	"agentfusion/native/internal/components"
	"agentfusion/native/internal/host"
	"agentfusion/native/internal/pdf"
	"agentfusion/native/internal/platform"
	"agentfusion/native/internal/prefs"
	"agentfusion/native/internal/views"
)

// flags 是宿主自己的可选参数；它们不传给 Node 子进程。
type flags struct {
	dataRoot          string
	installDir        string
	node              string
	packaged          bool
	nativePilot       bool
	modelBackend      string
	pilotEndpoint     string
	pilotProtocol     string
	pilotBrowserClose bool
	pilotToolNode     string
	pilotLegacyScope  string
	parseErr          error
}

func main() {
	if len(os.Args) == 2 && os.Args[1] == pdf.WorkerFlag {
		os.Exit(pdf.Worker())
	}
	// 名称与身份在 App.Run 之前定下（docs-zh/app.md「名称与版本」）。
	parsed := parseFlags()
	if parsed.parseErr != nil {
		log.Printf("agentfusion: %v", parsed.parseErr)
		return
	}
	if parsed.nativePilot {
		mygo.App.SetName("AgentFusion Synthetic Go Pilot")
	} else {
		mygo.App.SetName("AgentFusion")
	}
	mygo.App.SetVersion("0.4.1")

	// 单实例：第二个实例把参数交给已运行的实例后退出。
	if !mygo.App.RequestSingleInstanceLock() {
		return
	}

	// 随包字体（Inter / Fusion Sans SC / JetBrains Mono）在建窗口前一次性注册（MyGo #4224
	// 没有注销接口）。失败不致命：字体栈后面还有 Microsoft YaHei UI / Consolas。
	if err := components.RegisterFonts(); err != nil {
		log.Printf("agentfusion: %v（回退到系统字体）", err)
	}

	var (
		mu     sync.Mutex
		window *mygo.Window
		ctl    *app.Controller
	)
	setWindow := func(w *mygo.Window) {
		mu.Lock()
		window = w
		mu.Unlock()
	}
	currentWindow := func() *mygo.Window {
		mu.Lock()
		defer mu.Unlock()
		return window
	}
	setController := func(c *app.Controller) {
		mu.Lock()
		ctl = c
		mu.Unlock()
	}
	currentController := func() *app.Controller {
		mu.Lock()
		defer mu.Unlock()
		return ctl
	}

	mygo.App.OnSecondInstance(func(args []string, workingDir string) {
		if w := currentWindow(); w != nil {
			w.Restore()
			w.Focus()
		}
	})

	// prepare 解析安装目录、node 与数据根，并建好控制器。数据根失败时它返回错误，
	// 窗口显示原生错误页，一个 HTTP 请求都不会发。
	prepare := func() (*app.Controller, error) {
		dataRoot, launch, err := backendFor(parsed)
		if err != nil {
			return nil, err
		}
		// 数据根排他锁（设计 §3.2）：启动服务、恢复会话之前持有；退出时释放。
		if err := ensureDataLock(dataRoot); err != nil {
			return nil, fmt.Errorf("无法锁定数据目录 %s（另一个 AgentFusion 实例可能正在使用它）：%w", dataRoot, err)
		}
		// 版本化偏好（主题 / 思考强度）。损坏或未来版本时 Load 只给默认值 + 警告，不改文件。
		pref, warnings, err := prefs.Load(dataRoot)
		if err != nil {
			return nil, fmt.Errorf("读取偏好失败：%w", err)
		}
		for _, w := range warnings {
			log.Printf("agentfusion: prefs: %s", w)
		}
		setPrefs(dataRoot, pref)
		applyThemeSource(pref.Theme)

		initialEffort := parseEffort(pref.Effort)
		c := app.New(app.Options{
			DataRoot: dataRoot,
			Launch:   launch,
			OnEffortChange: func(e views.Effort) {
				savePrefs(func(p *prefs.Preferences) { p.Effort = effortString(e) })
			},
			// Prepare 在根视图体里执行：用构造初值载入偏好，不能在这里写信号。
			InitialEffort: &initialEffort,
			SavePreview: func(name string) (string, error) {
				return mygo.Dialog.Save(mygo.SaveDialogOptions{Parent: currentWindow(), Title: "另存为", DefaultPath: name})
			},
			OpenPreview: mygo.Shell.OpenPath,
			PickFiles: func() ([]string, error) {
				return mygo.Dialog.Open(mygo.OpenDialogOptions{
					Parent:   currentWindow(),
					Title:    "选择参考资料（最多 3 份，每份不超过 100 KB）",
					Multiple: true,
					Filters: []mygo.FileFilter{{
						Name:       "文本资料 (*.txt;*.md;*.csv;*.json;*.yaml;*.yml;*.log)",
						Extensions: []string{"txt", "md", "csv", "json", "yaml", "yml", "log"},
					}},
				})
			},
			PickImages: func() ([]string, error) {
				return mygo.Dialog.Open(mygo.OpenDialogOptions{
					Parent:   currentWindow(),
					Title:    "选择图片附件（PNG / JPEG，单张不超过 4 MB）",
					Multiple: true,
					Filters: []mygo.FileFilter{{
						Name:       "图片 (*.png;*.jpg;*.jpeg)",
						Extensions: []string{"png", "jpg", "jpeg"},
					}},
				})
			},
			PickFolder: func() (string, error) {
				paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
					Parent:      currentWindow(),
					Title:       "选择项目文件夹",
					ButtonLabel: "添加此文件夹",
					Directory:   true,
				})
				if err != nil {
					return "", err
				}
				if len(paths) == 0 {
					return "", nil // 用户取消：不产生任何副作用。
				}
				return paths[0], nil
			},
		})
		setController(c)
		return c, nil
	}

	rootOpts := app.RootOptions{
		DataRoot: firstNonEmpty(parsed.dataRoot, os.Getenv("FUSION_DATA_ROOT")),
		Prepare:  prepare,
		// 高对比与文字缩放跟随系统，主色使用应用自己的蓝灰色。
		FollowSystem: true,
		InitialDark: func() bool {
			p := getPrefs()
			if p == nil {
				return false
			}
			switch p.Theme {
			case prefs.ThemeDark:
				return true
			case prefs.ThemeLight:
				return false
			default:
				return mygo.Theme.IsDark()
			}
		},
		OnThemeChange: func(dark bool) {
			theme := prefs.ThemeLight
			if dark {
				theme = prefs.ThemeDark
			}
			savePrefs(func(p *prefs.Preferences) { p.Theme = theme })
		},
		Exit: func() { mygo.App.Quit() },
	}

	// 退出保护与优雅关闭：
	// 有会话处于运行中或等待审批时，关窗或退出先弹出原生确认弹层；
	// 用户确认后才走优雅关闭（取消 SSE 泵、host.Shutdown ≤8s 超时强制 Kill、释放资源）。
	// 没有运行任务时保持直接退出。
	var (
		shutdownOnce sync.Once
		finished     atomic.Bool
		confirming   atomic.Bool
	)
	shutdown := func() {
		shutdownOnce.Do(func() {
			go func() {
				if c := currentController(); c != nil {
					c.Close()
				}
				releaseDataLock()
				finished.Store(true)
				mygo.App.Quit()
			}()
		})
	}
	confirmExit := func() bool {
		res, err := mygo.Dialog.Message(mygo.MessageOptions{
			Parent:             currentWindow(),
			Type:               mygo.MessageWarning,
			Title:              "确认退出 AgentFusion",
			Message:            "还有任务在运行或等待审批，退出会停止当前执行并保留草稿与已有内容。",
			Buttons:            []string{"取消", "停止并退出"},
			DefaultButton:      0,
			CancelButton:       0,
			DestructiveButtons: []int{1},
		})
		return err == nil && res.Button == 1
	}
	requestProtectedExit := func() {
		ctlNow := currentController()
		hasActive := ctlNow != nil && ctlNow.HasActiveTasks()
		if !hasActive {
			shutdown()
			return
		}
		if !confirming.CompareAndSwap(false, true) {
			return
		}
		go func() {
			defer confirming.Store(false)
			if app.ShouldConfirmExit(true, confirmExit) {
				shutdown()
			}
		}()
	}

	mygo.App.WhenReady(func() {
		// Fluent 窗口骨架：系统 Mica 作窗口底（Win11 22H2+；Win10/Linux 上 MyGo 回退纯色，
		// 视图检测 c.Vibrancy() 后画不透明的 Mica 回退色）；隐藏系统标题栏、由 views.Shell 自绘
		// 任务工具栏（DragWindow），系统最小化/最大化/关闭按钮保留，贴靠布局与窗口菜单不受影响。
		w := mygo.NewWindow(mygo.WindowOptions{
			Title:          mygo.App.Name(),
			Width:          1320,
			Height:         860,
			MinWidth:       1040,
			MinHeight:      700,
			StateKey:       windowStateKey(parsed),
			Vibrancy:       mygo.VibrancyMica,
			TitleBarStyle:  mygo.TitleBarHidden,
			TitleBarHeight: components.TitleBarHeight,
			Content:        ui.View(app.Root(rootOpts)),
		})
		w.OnClose(func(e *mygo.CloseEvent) {
			if e.Quitting || finished.Load() {
				return
			}
			e.PreventDefault()
			requestProtectedExit()
		})
		setWindow(w)
	})

	mygo.App.OnBeforeQuit(func(e *mygo.QuitEvent) {
		if e.SessionEnding || finished.Load() {
			return
		}
		e.PreventDefault()
		requestProtectedExit()
	})
	mygo.App.OnWindowAllClosed(func() {
		if finished.Load() {
			return
		}
		shutdown()
	})

	if err := mygo.App.Run(); err != nil {
		log.Printf("agentfusion: %v", err)
	}
	// Run 返回后再兜一次底（幂等）：任何路径退出都不留子进程，也不留数据根锁。
	if c := currentController(); c != nil {
		c.Close()
	}
	releaseDataLock()
}

/* ------------------------------------------------- W2 接线：DPAPI / 数据根锁 / 偏好 */

// dpapiCrypto 把 platform 的 DPAPI 加解密适配为 host.Crypto（DESKTOP_PROTOCOL §8）。
// platform 的非 Windows stub 返回 ErrUnsupported，这里翻译成 host.ErrCryptoUnsupported，
// 宿主会回 unavailable，Node 的 vault 自动降级为“仅本次有效”。
type dpapiCrypto struct{}

func (dpapiCrypto) Protect(plain []byte) ([]byte, error) {
	out, err := platform.Protect(plain)
	if err != nil {
		if errors.Is(err, platform.ErrUnsupported) {
			return nil, fmt.Errorf("%w: %v", host.ErrCryptoUnsupported, err)
		}
		return nil, err
	}
	return out, nil
}

func (dpapiCrypto) Unprotect(sealed []byte) ([]byte, error) {
	out, err := platform.Unprotect(sealed)
	if err != nil {
		if errors.Is(err, platform.ErrUnsupported) {
			return nil, fmt.Errorf("%w: %v", host.ErrCryptoUnsupported, err)
		}
		return nil, err
	}
	return out, nil
}

var (
	dataLockMu  sync.Mutex
	dataLock    *platform.DataRootLock
	dataLockDir string
)

// ensureDataLock 以规范化数据根为键持有 OS 排他锁；同一数据根重复调用复用已有锁
// （重试路径），换了数据根则先释放旧的。非 Windows 开发构建没有锁能力，直接跳过。
func ensureDataLock(root string) error {
	dataLockMu.Lock()
	defer dataLockMu.Unlock()
	if dataLock != nil && strings.EqualFold(dataLockDir, root) {
		return nil
	}
	if dataLock != nil {
		_ = dataLock.Release()
		dataLock, dataLockDir = nil, ""
	}
	lock, err := platform.AcquireDataRootLock(root)
	if err != nil {
		if errors.Is(err, platform.ErrUnsupported) {
			return nil
		}
		return err
	}
	dataLock, dataLockDir = lock, root
	return nil
}

func releaseDataLock() {
	dataLockMu.Lock()
	defer dataLockMu.Unlock()
	if dataLock != nil {
		_ = dataLock.Release()
		dataLock, dataLockDir = nil, ""
	}
}

var prefsState struct {
	mu       sync.Mutex
	pref     *prefs.Preferences
	dataRoot string
}

func setPrefs(dataRoot string, p *prefs.Preferences) {
	prefsState.mu.Lock()
	prefsState.pref = p
	prefsState.dataRoot = dataRoot
	prefsState.mu.Unlock()
}

func getPrefs() *prefs.Preferences {
	prefsState.mu.Lock()
	defer prefsState.mu.Unlock()
	return prefsState.pref
}

// savePrefs 修改内存里的偏好副本并原子落盘（写失败只记日志，不打断交互）。
func savePrefs(mutate func(p *prefs.Preferences)) {
	prefsState.mu.Lock()
	if prefsState.pref == nil || prefsState.dataRoot == "" {
		prefsState.mu.Unlock()
		return
	}
	p := *prefsState.pref
	mutate(&p)
	p.Version = prefs.CurrentVersion
	prefsState.pref = &p
	dataRoot := prefsState.dataRoot
	prefsState.mu.Unlock()
	if err := prefs.Save(dataRoot, &p); err != nil {
		log.Printf("agentfusion: 保存偏好失败: %v", err)
	}
}

func applyThemeSource(theme string) {
	switch theme {
	case prefs.ThemeLight:
		mygo.Theme.SetSource(mygo.ThemeLight)
	case prefs.ThemeDark:
		mygo.Theme.SetSource(mygo.ThemeDark)
	default:
		mygo.Theme.SetSource(mygo.ThemeSystem)
	}
}

func effortString(e views.Effort) string {
	switch e {
	case views.EffortLow:
		return prefs.EffortLow
	case views.EffortHigh:
		return prefs.EffortHigh
	default:
		return prefs.EffortMedium
	}
}

func parseEffort(s string) views.Effort {
	switch s {
	case prefs.EffortLow:
		return views.EffortLow
	case prefs.EffortHigh:
		return views.EffortHigh
	default:
		return views.EffortMedium
	}
}

// parseFlags 解析宿主自己的启动参数。
func parseFlags() flags { return parseFlagsFrom(os.Args[1:]) }

// parseFlagsFrom 解析参数。任何解析错误（未知参数、缺值、多余位置参数）都拒绝
// 启动：flag 包遇错即停，后面的 --data-root 等会被静默丢弃，进而落到默认数据根。
func parseFlagsFrom(args []string) flags {
	var f flags
	fs := flag.NewFlagSet("agentfusion", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&f.dataRoot, "data-root", "", "数据目录（覆盖 FUSION_DATA_ROOT）")
	fs.StringVar(&f.installDir, "install-dir", "", "安装目录（含 src/desktop/entry.js）")
	fs.StringVar(&f.node, "node", "", "node 可执行文件")
	fs.BoolVar(&f.packaged, "packaged", false, "按安装版解析数据根")
	fs.BoolVar(&f.nativePilot, "native-pilot", false, "显式启用隔离的 Go 合成会话（不读取正式库）")
	fs.StringVar(&f.modelBackend, "model-backend", "go", "正式桌面模型传输：go 或 node")
	fs.StringVar(&f.pilotProtocol, "pilot-protocol", "openai-completions", "试用模型协议：openai-completions、openai-responses 或 anthropic-messages")
	fs.StringVar(&f.pilotEndpoint, "pilot-endpoint", "", "配套合成服务的本机回环 URL")
	fs.BoolVar(&f.pilotBrowserClose, "pilot-browser-close", false, "仅试用：允许会话再单独申请关闭隔离浏览器夹具")
	fs.StringVar(&f.pilotToolNode, "pilot-tool-node", "", "仅供获准的外部夹具使用的 Node 绝对路径")
	fs.StringVar(&f.pilotLegacyScope, "pilot-legacy-scope", "", "仅试用：已预置合成旧库的只读 会话ID=项目ID，可逗号分隔；不可传路径")
	parseErr := fs.Parse(args)
	requested := false
	for _, arg := range args {
		key := strings.SplitN(strings.TrimLeft(arg, "-"), "=", 2)[0]
		if key == "native-pilot" || key == "pilot-endpoint" || key == "pilot-protocol" || key == "pilot-browser-close" || key == "pilot-tool-node" || key == "pilot-legacy-scope" {
			requested = true
			break
		}
	}
	if requested && (parseErr != nil || !f.nativePilot || f.pilotEndpoint == "" || f.dataRoot == "" || f.node != "" || f.pilotBrowserClose != (f.pilotToolNode != "") || (f.pilotBrowserClose && f.installDir == "") || len(fs.Args()) != 0) {
		f.parseErr = errors.New("试用启动参数不完整或无效；不会切换为正式执行路径")
	} else if (f.modelBackend != "go" && f.modelBackend != "node") || (requested && f.modelBackend == "node") {
		f.parseErr = errors.New("模型执行方无效，隔离试用只支持 Go")
	} else if parseErr != nil {
		// main 会记录此错误，flag 返回的错误可能包含完整参数值。
		f.parseErr = errors.New("启动参数无效，请检查选项名及参数值")
	} else if len(fs.Args()) != 0 {
		f.parseErr = errors.New("启动参数无效，拒绝启动：存在多余的位置参数")
	}
	return f
}

// resolveInstallDir 按 flag/env → 可执行文件目录 → 当前目录 的顺序找安装目录。
func resolveInstallDir(f flags) (string, error) {
	candidates := []string{f.installDir, os.Getenv("AGENTFUSION_INSTALL_DIR")}
	if exe := executablePath(); exe != "" {
		candidates = append(candidates, filepath.Dir(exe))
	}
	if wd, err := os.Getwd(); err == nil {
		candidates = append(candidates, wd)
	}
	for _, dir := range candidates {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			continue
		}
		abs, err := filepath.Abs(dir)
		if err != nil {
			continue
		}
		if fileExists(filepath.Join(abs, "src", "desktop", "entry.js")) {
			return abs, nil
		}
	}
	return "", fmt.Errorf("找不到安装目录：需要含 src/desktop/entry.js 的目录（用 --install-dir 或 AGENTFUSION_INSTALL_DIR 指定）")
}

// resolveNode 按 flag/env → <installDir>/node/node.exe → PATH 的顺序找 node。
func resolveNode(f flags, installDir string) (string, error) {
	if p := firstNonEmpty(f.node, os.Getenv("AGENTFUSION_NODE")); p != "" {
		if !fileExists(p) {
			return "", fmt.Errorf("指定的 node 不存在: %s", p)
		}
		return p, nil
	}
	bundled := filepath.Join(installDir, "node", "node.exe")
	if fileExists(bundled) {
		return bundled, nil
	}
	found, err := exec.LookPath("node")
	if err != nil {
		return "", fmt.Errorf("找不到 node：PATH 里没有，安装目录也没有 node/node.exe")
	}
	return found, nil
}

func executablePath() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		return resolved
	}
	return exe
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
