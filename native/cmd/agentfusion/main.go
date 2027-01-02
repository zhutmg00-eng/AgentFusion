// Command agentfusion is the pure Go + MyGo native desktop workbench for AgentFusion:
// it resolves the dedicated Go data root, starts the in-process Go backend service,
// and runs the native MyGo window.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/app"
	"agentfusion/native/internal/components"
	"agentfusion/native/internal/pdf"
	"agentfusion/native/internal/platform"
	"agentfusion/native/internal/prefs"
	"agentfusion/native/internal/views"
)

// flags are the desktop shell CLI flags for the standalone Go backend.
type flags struct {
	dataRoot      string
	packaged      bool
	standalone    bool
	toolManifest  string
	goLegacyScope string
	parseErr      error
}

func main() {
	if len(os.Args) == 2 && os.Args[1] == pdf.WorkerFlag {
		os.Exit(pdf.Worker())
	}
	parsed := parseFlags()
	if parsed.parseErr != nil {
		log.Printf("agentfusion: %v", parsed.parseErr)
		return
	}
	mygo.App.SetName("AgentFusion Go")
	mygo.App.SetVersion("0.4.1")

	// Single instance: hand off to the existing window and exit.
	if !mygo.App.RequestSingleInstanceLock() {
		return
	}

	// Register bundled fonts once before creating the window.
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

	// prepare resolves the data root, locks it exclusively, and constructs the controller.
	prepare := func() (*app.Controller, error) {
		dataRoot, launch, err := backendFor(parsed)
		if err != nil {
			return nil, err
		}
		if err := ensureDataLock(dataRoot); err != nil {
			return nil, fmt.Errorf("无法锁定数据目录 %s（另一个 AgentFusion 实例可能正在使用它）：%w", dataRoot, err)
		}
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
					return "", nil
				}
				return paths[0], nil
			},
		})
		setController(c)
		return c, nil
	}

	rootOpts := app.RootOptions{
		DataRoot:     firstNonEmpty(parsed.dataRoot, os.Getenv("FUSION_DATA_ROOT")),
		Prepare:      prepare,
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
	if c := currentController(); c != nil {
		c.Close()
	}
	releaseDataLock()
}

type dpapiCrypto struct{}

func (dpapiCrypto) Protect(plain []byte) ([]byte, error)    { return platform.Protect(plain) }
func (dpapiCrypto) Unprotect(sealed []byte) ([]byte, error) { return platform.Unprotect(sealed) }

var (
	dataLockMu  sync.Mutex
	dataLock    *platform.DataRootLock
	dataLockDir string
)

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

func parseFlags() flags { return parseFlagsFrom(os.Args[1:]) }

// parseFlagsFrom parses standalone Go desktop flags and rejects any unknown,
// positional, or legacy Node/pilot arguments without echoing parameter values.
func parseFlagsFrom(args []string) flags {
	var f flags
	fs := flag.NewFlagSet("agentfusion", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&f.dataRoot, "data-root", "", "独立 Go 数据目录")
	fs.BoolVar(&f.packaged, "packaged", false, "按独立打包模式运行")
	fs.BoolVar(&f.standalone, "go-backend", true, "独立 Go 桌面")
	fs.StringVar(&f.toolManifest, "go-tools", "", "外部工具清单绝对路径")
	fs.StringVar(&f.goLegacyScope, "go-read-copy", "", "只读副本中的会话ID=项目ID")
	parseErr := fs.Parse(args)
	if !f.standalone {
		f.parseErr = errors.New("独立 Go 桌面不接受旧宿主参数或回退请求")
	} else if parseErr != nil {
		f.parseErr = errors.New("启动参数无效，请检查选项名及参数值")
	} else if len(fs.Args()) != 0 {
		f.parseErr = errors.New("启动参数无效，拒绝启动：存在多余的位置参数")
	}
	return f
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

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
