package components

import (
	"embed"
	"fmt"
	"sync"

	"github.com/egoist/mygo/ui"
)

// 字体：随包、OFL、启动时一次性注册（DESIGN_TOKENS §13，FRONTEND_ARCHITECTURE「字体」）。
//
// 三个族全部随应用二进制 go:embed，真机与截图测试注册的是同一批文件，截图 = 真机：
//
//   - Inter 4.1（拉丁、数字、西文标点）：静态 Regular / Medium / SemiBold 子集。
//   - Fusion Sans SC（汉字、中文标点、全角符号、注音）：Noto Sans SC 2.004 可变字体子集到
//     《通用规范汉字表》8105 字 ∪ GB 2312，wght 收窄到 400–600。OFL 保留名 "Source" 不能用于
//     修改版，所以改名（仓库原型里的 Fusion Sans SC 只有 1,719 字，这一版替换它）。
//   - JetBrains Mono NL 2.304（代码、路径、模型 ID）：无连字版静态 Regular / Bold 子集——代理输出的
//     代码要逐字可读，<= 不能显示成 ≤。
//
// 字体栈只写具体族名（DEV_CONVENTIONS §2.3）：拉丁走 Inter，Inter 没有的字（汉字、全角
// 标点、中文弯引号与省略号）按列表顺序落到 Fusion Sans SC，子集外的罕用字再落到系统的
// Microsoft YaHei UI。MyGo 在 Windows 上把列表做成一个 DirectWrite 字体回退对象并按列表
// 字符串缓存（dwrite.fallback），不是每段重新匹配，与 §2.3 禁泛型族的出发点一致。
//
// MyGo #4224：RegisterFont 没有注销接口——只在启动时调一次 RegisterFonts，不按文档或视图
// 动态注册；重复调用由 sync.Once 挡住。
const (
	// FamilyInter / FamilyCJK / FamilyMono 是随包字体注册用的族名。视图不直接用它们，用下面的栈。
	FamilyInter = "Inter"
	FamilyCJK   = "Fusion Sans SC"
	FamilyMono  = "JetBrains Mono NL"

	// FontUI 是界面与正文的字体栈，也是 ui.Theme.Font 与 Markdown 正文字体。
	FontUI = FamilyInter + ", " + FamilyCJK + ", Microsoft YaHei UI"
	// FontLatin 是数字与拉丁标记（计数、耗时、扩展名）用的栈：与 FontUI 同一组字形，
	// 单列出来是为了语义——配合 NumericFeatures 用等宽数字。
	FontLatin = FontUI
	// FontMono 是等宽栈：代码、路径、模型 ID。Consolas 排在中文字体前，保证 JetBrains Mono
	// NL 注册失败时首选仍是等宽字；代码里的汉字落到 Fusion Sans SC。
	FontMono = FamilyMono + ", Consolas, " + FamilyCJK + ", Microsoft YaHei UI"
)

//go:embed fonts/*.ttf
var fontFiles embed.FS

// bundledFonts 是随包字体文件与它们注册到的族名，顺序即注册顺序。
var bundledFonts = []struct{ file, family string }{
	{"fonts/Inter-Regular.ttf", FamilyInter},
	{"fonts/Inter-Medium.ttf", FamilyInter},
	{"fonts/Inter-SemiBold.ttf", FamilyInter},
	{"fonts/FusionSansSC-VF.ttf", FamilyCJK},
	{"fonts/JetBrainsMonoNL-Regular.ttf", FamilyMono},
	{"fonts/JetBrainsMonoNL-Bold.ttf", FamilyMono},
}

var (
	registerOnce sync.Once
	registerErr  error
)

// RegisterFonts 把随包字体注册到进程里，整个进程只做一次（之后的调用返回第一次的结果）。
// 在 mygo.App.Run 之前、建窗口之前调用；截图测试也走这里，保证截图 = 真机。
//
// 失败不致命：字体栈后面还有系统字体（Microsoft YaHei UI / Consolas），界面照常可用，
// 调用方记日志即可。某个文件失败时其余文件照样注册，返回第一个错误。
func RegisterFonts() error {
	registerOnce.Do(func() {
		for _, f := range bundledFonts {
			data, err := fontFiles.ReadFile(f.file)
			if err == nil {
				err = ui.RegisterFont(data, f.family)
			}
			if err != nil && registerErr == nil {
				registerErr = fmt.Errorf("注册字体 %s：%w", f.file, err)
			}
		}
	})
	return registerErr
}
