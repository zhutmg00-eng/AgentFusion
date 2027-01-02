package components

import (
	"hash/fnv"
	"strings"
	"unicode"
	"unicode/utf8"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// 成员头像（swarm 看板、成员名册、关系图节点）。ui-restraint 允许的彩色只有状态点、
// 文件类型图标与头像（Alma 侧栏头像）：这里是六档低饱和色，浅色是极浅底 + 深一档字，
// 深色是暗底 + 浅一档字，字在底上都 ≥ 4.5:1。协调者固定用强调蓝浅底，一眼能认出。

type avatarTint struct{ bg, fg s.Color }

func tintPair(lightBg, lightFg, darkBg, darkFg string) avatarTint {
	return avatarTint{s.LightDark(s.Hex(lightBg), s.Hex(darkBg)), s.LightDark(s.Hex(lightFg), s.Hex(darkFg))}
}

var avatarTints = []avatarTint{
	tintPair("#E4EDF6", "#2F5D86", "#263646", "#A9C8E6"), // 蓝灰
	tintPair("#E6F0EA", "#3C6B4C", "#27362D", "#A8CFB4"), // 灰绿
	tintPair("#F3ECE2", "#7A5A2E", "#3A3127", "#DCC39D"), // 沙
	tintPair("#EEE7F3", "#5D4477", "#332B3B", "#C8B4DD"), // 薰衣草
	tintPair("#F4E8E8", "#7E4646", "#3B2B2B", "#DDB0B0"), // 灰粉
	tintPair("#E3F0F0", "#2F6464", "#243636", "#A3D0D0"), // 青灰
}

// AvatarTintIndex 是名字对应的色档（稳定：同名永远同色）。
func AvatarTintIndex(name string) int {
	h := fnv.New32a()
	_, _ = h.Write([]byte(strings.ToLower(name)))
	return int(h.Sum32() % uint32(len(avatarTints)))
}

// AvatarColors 返回名字的底色与字色；coordinator 用强调色。
func AvatarColors(name string) (bg, fg s.Color) {
	if name == "coordinator" {
		return AccentColor, OnAccentColor
	}
	t := avatarTints[AvatarTintIndex(name)]
	return t.bg, t.fg
}

// AvatarInitial 是头像里的字：名字首字母大写（pool 成员 fix-2 取「F2」）。
func AvatarInitial(name string) string {
	name = strings.TrimPrefix(name, "@")
	if name == "" {
		return "?"
	}
	if name == "coordinator" {
		return "协"
	}
	r, _ := utf8.DecodeRuneInString(name)
	head := string(unicode.ToUpper(r))
	if i := strings.LastIndexByte(name, '-'); i > 0 && i < len(name)-1 {
		tail := name[i+1:]
		if tail[0] >= '0' && tail[0] <= '9' && len(tail) <= 2 {
			return head + tail
		}
	}
	return head
}

// Avatar 是 size DIP 的圆形头像（底色 + 首字母）。
func Avatar(name string, size float32) ui.Element {
	bg, fg := AvatarColors(name)
	fs := float32(FontSizeMicro)
	if size >= 28 {
		fs = FontSizeCaption
	}
	return ui.Row().Style(
		s.Width(size), s.Height(size), s.Shrink(0), s.Radius(size/2), s.Background(bg),
		s.Align(s.Center), s.Justify(s.Center),
	).Children(func() {
		ui.Text(AvatarInitial(name)).Style(s.FontSize(fs), s.FontWeight(WeightStrong), s.TextColor(fg), s.NoWrap(true), s.LineHeight(1))
	})
}
