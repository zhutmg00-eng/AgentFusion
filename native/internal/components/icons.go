package components

// Daydream 与 Fluent 共用尺寸和文字色。细小的方向箭头和系统控件保留 20 DIP 线框。
import (
	"embed"
	"io/fs"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// IconName 是图标名。用下面的常量，不手写字符串。
type IconName string

// 图标常量。
const (
	IconSun        IconName = "bold/sun"
	IconSkill      IconName = "bold/skill"
	IconMemory     IconName = "bold/memory"
	IconExtension  IconName = "bold/extension"
	IconAutomation IconName = "bold/automation"
	IconChevL      IconName = "chevL"
	IconChevU      IconName = "chevU"
	IconMoon       IconName = "bold/moon"
	IconFilter     IconName = "filter"
	IconBranch     IconName = "bold/subagent"
	IconInbox      IconName = "inbox"
	IconPlug       IconName = "plug"
	IconHome       IconName = "home"
	IconChat       IconName = "chat"
	IconSettings   IconName = "bold/settings"
	IconAdd        IconName = "bold/new-task"
	IconFolder     IconName = "bold/project"
	IconFolderAdd  IconName = "folderAdd"
	IconDoc        IconName = "bold/file"
	IconAttach     IconName = "bold/attachment"
	IconArrowUp    IconName = "arrowUp"
	IconSend       IconName = "solid/send"
	IconStop       IconName = "solid/stop"
	IconChevD      IconName = "chevD"
	IconChevR      IconName = "chevR"
	IconCheck      IconName = "check"
	IconCheckC     IconName = "checkC"
	IconShield     IconName = "bold/approval"
	IconWarn       IconName = "bold/warning"
	IconInfo       IconName = "bold/info"
	IconError      IconName = "error"
	IconSparkle    IconName = "sparkle"
	IconBrain      IconName = "brain"
	IconTerminal   IconName = "terminal"
	IconRead       IconName = "read"
	IconEdit       IconName = "bold/edit"
	IconBot        IconName = "bot"
	IconSearch     IconName = "bold/search"
	IconPanel      IconName = "panel"
	IconSidebar    IconName = "sidebar"
	IconKey        IconName = "key"
	IconCloud      IconName = "cloud"
	IconGlobe      IconName = "globe"
	IconDesktop    IconName = "desktop"
	IconReview     IconName = "review"
	IconPeople     IconName = "people"
	IconMore       IconName = "more"
	IconDismiss    IconName = "dismiss"
	IconMin        IconName = "min"
	IconMax        IconName = "max"
	IconMenu       IconName = "menu"
	IconGauge      IconName = "bold/usage"
	IconLock       IconName = "lock"
	IconRefresh    IconName = "bold/refresh"
	IconEye        IconName = "eye"
	IconSave       IconName = "save"
	IconTrash      IconName = "trash"
	IconRename     IconName = "rename"
	IconWrench     IconName = "wrench"
	// ui-rich：输入盒思考强度、左栏顶部新建与折叠分组。
	IconBulb    IconName = "bulb"
	IconCompose IconName = "compose"
)

const svgHead = `<svg viewBox="0 0 20 20" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round">`

var iconPaths = map[IconName]string{
	IconArrowUp:   `<path d="M10 17V3M4.5 8.5 10 3l5.5 5.5" stroke-width="2"/>`,
	IconChevL:     `<path d="M12.5 5 7.5 10 12.5 15"/>`,
	IconChevU:     `<path d="M5 12.5 10 7.5 15 12.5"/>`,
	IconFilter:    `<path d="M3.5 5h13M6 10h8M8.5 15h3"/>`,
	IconFolderAdd: `<path d="M3 5.5a1 1 0 0 1 1-1h3.1a1 1 0 0 1 .8.4L9.2 6.5H16a1 1 0 0 1 1 1V15a1 1 0 0 1-1 1H4a1 1 0 0 1-1-1z"/><path d="M10 9.5v4M8 11.5h4"/>`,
	IconInbox:     `<path d="M3 11.5 5 4.5h10l2 7V15a1 1 0 0 1-1 1H4a1 1 0 0 1-1-1z"/><path d="M3 11.5h4l1 2h4l1-2h4"/>`,
	IconPlug:      `<path d="M7 3v4M13 3v4M5 7h10v3a5 5 0 0 1-10 0zM10 15v2.5"/>`,
	IconHome:      `<path d="M3.5 8.5 10 3l6.5 5.5V16a1 1 0 0 1-1 1h-3.5v-5h-4v5H4.5a1 1 0 0 1-1-1z"/>`,
	IconChat:      `<path d="M4 4h12a1 1 0 0 1 1 1v8a1 1 0 0 1-1 1H9l-4 3v-3H4a1 1 0 0 1-1-1V5a1 1 0 0 1 1-1z"/>`,
	IconChevD:     `<path d="M5 7.5 10 12.5 15 7.5"/>`,
	IconChevR:     `<path d="M7.5 5 12.5 10 7.5 15"/>`,
	IconCheck:     `<path d="M4 10.5 8 14.5 16 6"/>`,
	IconCheckC:    `<circle cx="10" cy="10" r="7.5"/><path d="M6.8 10.2 9 12.4 13.4 7.8"/>`,
	IconError:     `<circle cx="10" cy="10" r="7.5"/><path d="M7.5 7.5l5 5M12.5 7.5l-5 5"/>`,
	IconSparkle:   `<path d="M10 2.5 11.6 8.4 17.5 10l-5.9 1.6L10 17.5l-1.6-5.9L2.5 10l5.9-1.6z"/>`,
	IconBrain:     `<path d="M7.5 3.5a2.5 2.5 0 0 0-2.5 2.5 2.5 2.5 0 0 0-1.5 4.3A2.5 2.5 0 0 0 6 14.5a2.5 2.5 0 0 0 4 1.5V5a2 2 0 0 0-2.5-1.5zM12.5 3.5A2.5 2.5 0 0 1 15 6a2.5 2.5 0 0 1 1.5 4.3 2.5 2.5 0 0 1-2.5 4.2 2.5 2.5 0 0 1-4 1.5"/>`,
	IconTerminal:  `<rect x="2.5" y="3.5" width="15" height="13" rx="1.5"/><path d="M6 8l2.5 2L6 12M10.5 12.5h3.5"/>`,
	IconRead:      `<path d="M3 4.5h5a2 2 0 0 1 2 2v10a1.5 1.5 0 0 0-1.5-1.5H3zM17 4.5h-5a2 2 0 0 0-2 2v10a1.5 1.5 0 0 1 1.5-1.5H17z"/>`,
	IconBot:       `<rect x="4" y="6.5" width="12" height="9" rx="2"/><path d="M10 3.5v3M7.5 10.5v1M12.5 10.5v1M2.5 10v2.5M17.5 10v2.5"/>`,
	IconPanel:     `<rect x="2.5" y="3.5" width="15" height="13" rx="1.5"/><path d="M12.5 3.5v13"/>`,
	IconSidebar:   `<rect x="2.5" y="3.5" width="15" height="13" rx="1.5"/><path d="M7.5 3.5v13"/>`,
	IconKey:       `<circle cx="7" cy="12.5" r="3.5"/><path d="M9.5 10 16 3.5M13.5 6l2 2M12 7.5l1.5 1.5"/>`,
	IconCloud:     `<path d="M6 15.5a3.5 3.5 0 0 1-.4-7A4.5 4.5 0 0 1 14.3 7a3.3 3.3 0 0 1 .2 6.6V15.5z"/>`,
	IconGlobe:     `<circle cx="10" cy="10" r="7.5"/><path d="M2.5 10h15M10 2.5c2.2 2.2 2.2 12.8 0 15M10 2.5c-2.2 2.2-2.2 12.8 0 15"/>`,
	IconDesktop:   `<rect x="2.5" y="3.5" width="15" height="10" rx="1.5"/><path d="M7 16.5h6M10 13.5v3"/>`,
	IconReview:    `<path d="M5 2.5h10a.5.5 0 0 1 .5.5v14a.5.5 0 0 1-.5.5H5a.5.5 0 0 1-.5-.5V3a.5.5 0 0 1 .5-.5z"/><path d="M7.5 7l1.2 1.2L11 6M7.5 12l1.2 1.2L11 11M12.5 7.5h1M12.5 12.5h1"/>`,
	IconPeople:    `<circle cx="7.5" cy="7" r="2.8"/><path d="M2.5 16c.4-2.8 2.4-4.3 5-4.3s4.6 1.5 5 4.3"/><circle cx="14" cy="7.5" r="2.2"/><path d="M14 11.8c1.9 0 3.2 1.2 3.5 3.5"/>`,
	IconMore:      `<circle cx="5" cy="10" r=".8" fill="currentColor"/><circle cx="10" cy="10" r=".8" fill="currentColor"/><circle cx="15" cy="10" r=".8" fill="currentColor"/>`,
	IconDismiss:   `<path d="M5.5 5.5l9 9M14.5 5.5l-9 9"/>`,
	IconMin:       `<path d="M5 10h10"/>`,
	IconMax:       `<rect x="5" y="5" width="10" height="10" rx="1.5"/>`,
	IconMenu:      `<path d="M3.5 5.5h13M3.5 10h13M3.5 14.5h13"/>`,
	IconLock:      `<rect x="4.5" y="9" width="11" height="8" rx="1.5"/><path d="M7 9V6.5a3 3 0 0 1 6 0V9"/>`,
	IconEye:       `<path d="M2 10s3-5.5 8-5.5S18 10 18 10s-3 5.5-8 5.5S2 10 2 10z"/><circle cx="10" cy="10" r="2.3"/>`,
	IconTrash:     `<path d="M3.5 5.5h13M8 5.5V4a1 1 0 0 1 1-1h2a1 1 0 0 1 1 1v1.5M5 5.5l.8 10.6a1 1 0 0 0 1 .9h6.4a1 1 0 0 0 1-.9L15 5.5M8.5 9v5M11.5 9v5"/>`,
	IconRename:    `<path d="M11.5 4.5l4 4L8 16H4v-4z"/><path d="M10 6l4 4"/>`,
	IconWrench:    `<path d="M12.6 3.2a4 4 0 0 0-4.9 5.2L3.4 12.7a1.6 1.6 0 0 0 2.3 2.3l4.3-4.3a4 4 0 0 0 5.2-4.9l-2.4 2.4-2.1-.6-.6-2.1z"/>`,
	IconBulb:      `<path d="M7.2 13.2a5 5 0 1 1 5.6 0c-.5.4-.8.9-.8 1.5v.3H8v-.3c0-.6-.3-1.1-.8-1.5z"/><path d="M8.2 17.5h3.6"/>`,
	IconCompose:   `<path d="M9 3.5H5a1.5 1.5 0 0 0-1.5 1.5v10A1.5 1.5 0 0 0 5 16.5h10a1.5 1.5 0 0 0 1.5-1.5v-4"/><path d="M14.6 2.9a1.6 1.6 0 0 1 2.3 2.3L10.5 11.6l-3 .8.8-3z"/>`,
	IconSave:      `<path d="M4 3.5h9.5L16.5 6.5V16a.5.5 0 0 1-.5.5H4a.5.5 0 0 1-.5-.5V4a.5.5 0 0 1 .5-.5z"/><path d="M6.5 3.5v4h6v-4M6.5 16.5v-5h7v5"/>`,
}

//go:embed icons
var artwork embed.FS

// 图标随程序打包，启动时解析一次。应用标志用 Image 保留原色，控件用 Icon 随主题着色。
var icons = loadIcons()

func loadIcons() map[IconName]*ui.SVG {
	out := make(map[IconName]*ui.SVG)
	for name, body := range iconPaths {
		out[name] = ui.MustParseSVG([]byte(svgHead + body + "</svg>"))
	}
	err := fs.WalkDir(artwork, "icons", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".svg") {
			return err
		}
		data, err := artwork.ReadFile(path)
		if err != nil {
			return err
		}
		name := strings.TrimSuffix(strings.TrimPrefix(path, "icons/"), ".svg")
		out[IconName(name)] = ui.MustParseSVG(data)
		return nil
	})
	if err != nil {
		panic(err)
	}
	return out
}

// IconNames 返回全部图标名（测试与图例用）。
func IconNames() []IconName {
	out := make([]IconName, 0, len(icons))
	for n := range icons {
		out = append(out, n)
	}
	return out
}

func IconSVG(name IconName) *ui.SVG {
	if svg := icons[name]; svg != nil {
		return svg
	}
	return icons[IconInfo]
}

func AppMark(size float32) {
	ui.Image(icons["daydream"]).Style(s.Width(size), s.Height(size), s.Shrink(0))
}

// 选中态只切换图案，不改变图标尺寸。没有实心版本的图标保留原样。
func NavigationIcon(name IconName, selected func() bool, tint s.Color) {
	solid := icons[IconName("solid/"+strings.TrimPrefix(string(name), "bold/"))]
	if solid == nil {
		Icon(name, IconMd, tint)
		return
	}
	ui.Icon(func() *ui.SVG {
		if selected() {
			return solid
		}
		return IconSVG(name)
	}).Style(s.Width(IconMd), s.Height(IconMd), s.Shrink(0), s.TextColor(tint))
}

func ThemeSwitchIcon() {
	c := ui.Current()
	ui.Icon(func() *ui.SVG {
		if c.Theme().Dark {
			return IconSVG(IconSun)
		}
		return IconSVG(IconMoon)
	}).Style(s.Width(IconMd), s.Height(IconMd), s.Shrink(0), s.TextColor(Text2Color))
}

// 图标尺寸令牌。
const (
	IconSm = 12 // 箭头、行内
	IconMd = 16 // 按钮、列表
	IconLg = 20 // 设置卡片、导航
)

// Icon 画一个 size DIP 的线性图标，tint 是描边色。图标是装饰：可访问名在所属按钮的 Label 上。
func Icon(name IconName, size float32, tint s.Color) ui.Element {
	return ui.Icon(IconSVG(name)).Style(s.Width(size), s.Height(size), s.Shrink(0), s.TextColor(tint))
}
