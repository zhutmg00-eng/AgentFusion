package main

import (
	"embed"
	"encoding/json"
	"path"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

//go:generate node sync-design.mjs
//go:embed paper.json fonts/*
var resources embed.FS

type assets struct {
	Colors, Kinds             map[string][2]string
	Tint, Files, Icons, Solid map[string]string
}

var paperAssets = readAssets()
var parsed = map[string]*ui.SVG{}

func readAssets() assets {
	data, err := resources.ReadFile("paper.json")
	if err != nil {
		panic(err)
	}
	var a assets
	if err := json.Unmarshal(data, &a); err != nil {
		panic(err)
	}
	return a
}

func init() {
	for _, name := range []string{"fusion-sans-sc-regular", "fusion-sans-sc-semibold", "ibm-plex-sans-latin"} {
		font, err := resources.ReadFile("fonts/" + name + ".ttf")
		if err != nil {
			panic(err)
		}
		if err := ui.RegisterFont(font, ""); err != nil {
			panic(err)
		}
	}
}

func color(key string) s.Color {
	pair := paperAssets.Colors[key]
	return s.LightDark(s.Hex(pair[0]), s.Hex(pair[1]))
}

var (
	white     = color("surface")
	side      = color("bg-side")
	paper     = color("bg")
	ink       = color("text")
	muted     = color("text-3")
	secondary = color("text-2")
	line      = color("line")
	orange    = color("accent")
	peach     = color("accent-soft")
	green     = color("green")
	blue      = color("blue")
	soft      = color("surface-2")
	hover     = color("hover")
	hrow      = s.Of(s.Align(s.Center), s.Gap(8))
	frame     = s.Of(s.BorderWidth(1), s.BorderColor(line), s.Radius(6), s.Background(white))
)

func fileKind(name string) (string, string) {
	base := strings.ToLower(path.Base(strings.ReplaceAll(name, "\\", "/")))
	ext := ""
	if i := strings.LastIndexByte(base, '.'); i > 0 {
		ext = base[i+1:]
	}
	switch base {
	case "readme", "readme.md", "readme.txt", "readme.rst":
		return "readme", "note"
	case "dockerfile", ".dockerignore":
		return "docker", "code"
	}
	if strings.HasPrefix(base, "dockerfile.") {
		return "docker", "code"
	}
	if (strings.Contains(base, "openapi") || strings.Contains(base, "swagger")) && (ext == "yaml" || ext == "yml" || ext == "json") {
		return "openapi", "data"
	}
	if pair, ok := paperAssets.Kinds[ext]; ok {
		return pair[0], pair[1]
	}
	return "file", "generic"
}

// All icon lookups run on the UI thread. Only parse artwork actually used.
func glyph(key string) *ui.SVG {
	if ico := parsed[key]; ico != nil {
		return ico
	}
	family, name, _ := strings.Cut(key, "/")
	source := paperAssets.Icons
	switch family {
	case "file":
		source = paperAssets.Files
	case "solid":
		source = paperAssets.Solid
	}
	parsed[key] = ui.MustParseSVG([]byte(source[name]))
	return parsed[key]
}
func icon(name string, size int, tint s.Color) {
	ui.Icon(glyph("ui/"+name)).Style(s.Width(size), s.Height(size), s.TextColor(tint))
}
func fileGlyph(name string) {
	symbol, kind := fileKind(name)
	ui.Icon(glyph("file/"+symbol)).Style(s.Width(21), s.Height(21), s.TextColor(color(paperAssets.Tint[kind])))
}

func label(text string, size int, tint s.Color, bold bool) {
	el := ui.Text(text).Style(s.FontSize(size), s.TextColor(tint))
	if bold {
		el.Style(s.FontWeight(s.Bold))
	}
}
func rule() { ui.Box().Style(s.Height(1), s.Background(line)) }
func action(text string, primary bool, f func()) {
	b := ui.Button(text).OnClick(f)
	b.Style(s.Radius(5), s.Padding(7, 13), s.FontSize(13), s.Background(white), s.TextColor(ink), s.BorderColor(line), s.BorderWidth(1), s.Hover(s.Background(soft)))
	if primary {
		b.Style(s.Background(color("ink")), s.TextColor(color("ink-text")), s.BorderColor(color("ink")), s.Hover(s.Background(color("ink-hover"))))
	}
}
func flat(text, name string, tint s.Color, f func()) {
	ui.Button("").Label(text).OnClick(f).Style(s.Padding(6, 8), s.Gap(7), s.Radius(4), s.BorderWidth(0), s.Background(s.Transparent), s.Hover(s.Background(hover))).Children(func() {
		icon(name, 15, tint)
		label(text, 13, tint, false)
	})
}
