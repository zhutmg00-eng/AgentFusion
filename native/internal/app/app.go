package app

import (
	"slices"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/components"
	"agentfusion/native/internal/views"
)

// 这个文件是 MyGo 接线：根视图按阶段切换（启动页 → 错误页 / 工作台）。
// 它是 app 包里唯一 import MyGo 的地方；控制器本身不依赖 UI，可在无窗口下测试。

// SetToggleTheme installs the theme callback (cmd wires it to ui.Context).
func (c *Controller) SetToggleTheme(fn func()) {
	c.opts.ToggleTheme = fn
}

// FailureOf turns a plain error (for example a data-root failure) into the
// content of the error page. It needs no HTTP at all.
func FailureOf(err error, dataRoot string) Failure {
	f := Failure{Title: "无法确定数据目录", Detail: err.Error(), DataRoot: dataRoot}
	if err == nil {
		f.Detail = "未知错误"
	}
	var carrier interface{ StderrTail() string }
	if errorsAs(err, &carrier) {
		f.Stderr = carrier.StderrTail()
	}
	return f
}

func errorsAs(err error, target any) bool {
	type unwrapper interface{ Unwrap() error }
	for err != nil {
		if c, ok := target.(*interface{ StderrTail() string }); ok {
			if t, ok := err.(interface{ StderrTail() string }); ok {
				*c = t
				return true
			}
		}
		u, ok := err.(unwrapper)
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

// RootOptions is what the root view needs: a controller (or a way to build
// one), the data root to show, and the two escape hatches.
type RootOptions struct {
	// DataRoot is shown on the startup and error pages.
	DataRoot string
	// Controller is ready to use; nil means Prepare builds it (or fails).
	Controller *Controller
	// Prepare resolves the data root and builds a controller. A returned error
	// puts the shell on the error page without touching HTTP.
	Prepare func() (*Controller, error)
	// InitialDark is the starting light/dark state, evaluated after Prepare
	// (cmd reads it from internal/prefs and the system appearance). nil = false.
	InitialDark func() bool
	// OnThemeChange is called after the user toggles the theme; the argument
	// is the new dark state (cmd persists it through internal/prefs).
	OnThemeChange func(dark bool)
	// Exit quits the app (mygo.App.Quit).
	Exit func()
	// FollowSystem applies high contrast and text scale while keeping the app accent.
	FollowSystem bool
}

// Root returns the view function for the window Content.
func Root(o RootOptions) func() {
	return func() { root(o) }
}

func root(o RootOptions) {
	c := ui.Current()
	themer := components.ApplyFluent(c, o.FollowSystem)

	ctl := o.Controller
	dataRoot := o.DataRoot
	phase := PhaseStarting
	failure := Failure{DataRoot: dataRoot}

	if ctl == nil && o.Prepare != nil {
		got, err := o.Prepare()
		switch {
		case err != nil:
			phase = PhaseError
			failure = FailureOf(err, dataRoot)
		default:
			ctl = got
			if ctl != nil {
				failure.DataRoot = ctl.opts.DataRoot
				dataRoot = ctl.opts.DataRoot
			}
		}
	}

	phaseSig := ui.NewSignal(phase)
	failureSig := ui.NewSignal(failure)
	dataRootSig := ui.NewSignal(dataRoot)
	initialDark := false
	if o.InitialDark != nil {
		initialDark = o.InitialDark()
	}
	dark := ui.NewSignal(initialDark)

	toggleTheme := func() {
		dark.Set(!dark.Peek())
		themer.SetDark(dark.Peek())
		if o.OnThemeChange != nil {
			o.OnThemeChange(dark.Peek())
		}
	}

	attach := func(ctl *Controller) {
		ctl.SetPost(func(fn func()) { c.Post(fn) })
		ctl.SetToggleTheme(toggleTheme)
		ctl.Observe(func() {
			phaseSig.Set(ctl.Phase())
			failureSig.Set(ctl.Failure())
		})
		ui.OnCleanup(ctl.Close)
		ctl.Start()
	}
	if ctl != nil {
		attach(ctl)
	}

	retry := func() {
		if ctl == nil {
			if o.Prepare == nil {
				return
			}
			got, err := o.Prepare()
			if err != nil {
				failureSig.Set(FailureOf(err, dataRootSig.Peek()))
				phaseSig.Set(PhaseError)
				return
			}
			ctl = got
			if ctl == nil {
				return
			}
			dataRootSig.Set(ctl.opts.DataRoot)
			attach(ctl)
			phaseSig.Set(ctl.Phase())
			failureSig.Set(ctl.Failure())
			return
		}
		ctl.Retry()
	}
	exit := func() {
		if o.Exit != nil {
			o.Exit()
		}
	}

	// 工作台提供任务工具栏。启动和错误阶段只保留窗口拖动区。
	ui.Show(func() bool { return phaseSig.Get() == PhaseWorkbench }, func() {
		if ctl != nil {
			views.Workbench(ctl.Model(), ctl.Actions())()
		}
	}, func() {
		views.Shell(nil, func() {
			ui.Show(func() bool { return phaseSig.Get() == PhaseError }, func() {
				errorPage(failureSig, retry, exit)
			}, func() {
				startingPage(dataRootSig)
			})
		})
	})
}

// startingPage 是启动页：应用名、正在启动服务、数据目录。
func startingPage(dataRoot *ui.Signal[string]) {
	ui.Column().Style(
		s.Width(s.Fill), s.Height(s.Fill), s.Gap(components.SpaceM),
		s.Align(s.Center), s.Justify(s.Center),
	).Children(func() {
		ui.Text("AgentFusion").Style(s.FontSize(components.FontSizeTitle), s.FontWeight(s.Semibold), s.TextColor(components.TextColor))
		components.Status("正在启动服务…", components.ToneRunning)
		ui.Text(func() string { return "数据目录：" + dataRoot.Get() }).
			Style(s.FontSize(components.FontSizeBody), s.TextColor(components.Text3Color))
	})
}

// errorPage 是启动/数据根失败时的错误页：错误信息、有界日志尾部、数据目录、
// 重试与退出。这一页不依赖任何 HTTP 请求。
func errorPage(failure *ui.Signal[Failure], retry, exit func()) {
	ui.Column().Style(
		s.Width(s.Fill), s.Height(s.Fill), s.Gap(components.SpaceM),
		s.Padding(components.PadPageY, components.PadPageX), s.Align(s.Start),
	).Children(func() {
		components.Card(func() {
			ui.Text(func() string {
				if f := failure.Get(); f.Title != "" {
					return f.Title
				}
				return "启动失败"
			}).Style(s.FontSize(components.FontSizeSubtitle), s.FontWeight(s.Semibold), s.TextColor(components.TextColor))
			ui.Text(func() string { return failure.Get().Detail }).
				Selectable().Style(s.FontSize(components.FontSizeBody), s.TextColor(components.Text2Color))
			ui.Text(func() string { return "数据目录：" + failure.Get().DataRoot }).
				Style(s.FontSize(components.FontSizeBody), s.TextColor(components.Text3Color))
			ui.Show(func() bool { return strings.TrimSpace(failure.Get().Stderr) != "" }, func() {
				components.Rule()
				components.SectionLabel("服务日志（末尾）")
				ui.Text(func() string { return failure.Get().Stderr }).
					Selectable().Style(s.Font(components.FontMono), s.FontSize(components.FontSizeCaption), s.TextColor(components.Text2Color))
			})
		})
		ui.Row().Style(components.HRow).Children(func() {
			components.AccentButton("重试", retry)
			components.Button("退出", exit)
		})
	})
}

// unused guard so a future refactor keeps slices imported for the block diffs.
var _ = slices.Equal[[]string]
