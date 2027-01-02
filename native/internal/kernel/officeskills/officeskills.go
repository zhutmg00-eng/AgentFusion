// Package officeskills ships built-in guides for office documents (PDF, Word,
// PowerPoint, Excel). They are not user-visible skills: the main agent loads
// one on demand with the read_skill tool, and its scripts are materialized
// under the data root so the shell can run them.
package officeskills

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"
)

//go:embed all:skills
var files embed.FS

// Info is one guide as the model sees it in the tool description.
type Info struct{ Name, Description string }

var (
	frontmatter = regexp.MustCompile(`(?s)^---\r?\n(.*?)\r?\n---\r?\n?`)
	shared      = map[string]bool{"docx": true, "pptx": true, "xlsx": true}
	names       = []string{"docx", "pdf", "pptx", "xlsx"}
)

// List returns the built-in guides with their descriptions.
func List() []Info {
	out := make([]Info, 0, len(names))
	for _, n := range names {
		raw, e := files.ReadFile("skills/" + n + "/SKILL.md")
		if e != nil {
			continue
		}
		out = append(out, Info{Name: n, Description: field(string(raw), "description")})
	}
	return out
}

func field(doc, key string) string {
	m := frontmatter.FindStringSubmatch(doc)
	if m == nil {
		return ""
	}
	for _, line := range strings.Split(m[1], "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), ":")
		if ok && strings.TrimSpace(k) == key {
			v = strings.TrimSpace(v)
			if len(v) > 1 && (v[0] == '"' && v[len(v)-1] == '"' || v[0] == '\'' && v[len(v)-1] == '\'') {
				v = v[1 : len(v)-1]
			}
			return v
		}
	}
	return ""
}

func body(doc string) string {
	if m := frontmatter.FindStringIndex(doc); m != nil {
		return doc[m[1]:]
	}
	return doc
}

var (
	mu       sync.Mutex
	prepared = map[string]string{}
)

// version identifies the embedded content so an upgrade extracts afresh.
func version() string {
	h := sha256.New()
	_ = fs.WalkDir(files, "skills", func(p string, d fs.DirEntry, e error) error {
		if e == nil && !d.IsDir() {
			b, _ := files.ReadFile(p)
			fmt.Fprintf(h, "%s\x00%d\x00", p, len(b))
			h.Write(b)
		}
		return nil
	})
	return hex.EncodeToString(h.Sum(nil))[:12]
}

// Materialize extracts the guides under dataRoot once per content version and
// returns the directory holding one folder per guide.
func Materialize(dataRoot string) (string, error) {
	if dataRoot == "" || !filepath.IsAbs(dataRoot) {
		return "", errors.New("absolute data root required")
	}
	mu.Lock()
	defer mu.Unlock()
	if dir, ok := prepared[dataRoot]; ok {
		if _, e := os.Stat(filepath.Join(dir, ".complete")); e == nil {
			return dir, nil
		}
	}
	base := filepath.Join(dataRoot, "builtin-skills")
	dir := filepath.Join(base, version())
	if _, e := os.Stat(filepath.Join(dir, ".complete")); e == nil {
		prepared[dataRoot] = dir
		return dir, nil
	}
	if e := os.MkdirAll(base, 0o755); e != nil {
		return "", e
	}
	tmp, e := os.MkdirTemp(base, ".extract-")
	if e != nil {
		return "", e
	}
	defer os.RemoveAll(tmp)
	write := func(rel string, data []byte) error {
		dst := filepath.Join(tmp, filepath.FromSlash(rel))
		if e := os.MkdirAll(filepath.Dir(dst), 0o755); e != nil {
			return e
		}
		return os.WriteFile(dst, data, 0o644)
	}
	e = fs.WalkDir(files, "skills", func(p string, d fs.DirEntry, e error) error {
		if e != nil || d.IsDir() {
			return e
		}
		rel := strings.TrimPrefix(p, "skills/")
		data, e := files.ReadFile(p)
		if e != nil {
			return e
		}
		if strings.HasPrefix(rel, "_shared/office/") {
			for n := range shared {
				if e := write(n+"/scripts/office/"+strings.TrimPrefix(rel, "_shared/office/"), data); e != nil {
					return e
				}
			}
			return nil
		}
		return write(rel, data)
	})
	if e != nil {
		return "", e
	}
	if e = os.WriteFile(filepath.Join(tmp, ".complete"), []byte("ok"), 0o644); e != nil {
		return "", e
	}
	if e = os.Rename(tmp, dir); e != nil {
		// Another process may have finished first.
		if _, s := os.Stat(filepath.Join(dir, ".complete")); s != nil {
			return "", e
		}
	}
	// Drop older versions; ignore failures (files may be in use on Windows).
	if old, e := os.ReadDir(base); e == nil {
		for _, x := range old {
			if x.IsDir() && x.Name() != filepath.Base(dir) && !strings.HasPrefix(x.Name(), ".extract-") {
				_ = os.RemoveAll(filepath.Join(base, x.Name()))
			}
		}
	}
	prepared[dataRoot] = dir
	return dir, nil
}

const maxRead = 256 << 10

// Read returns a guide's instructions, or one of its other text files when
// file is set (e.g. "FORMS.md", "scripts/fill_fillable_fields.py"). dir is the
// materialized directory from Materialize.
func Read(dir, name, file string) (string, error) {
	name = strings.TrimSpace(name)
	known := false
	for _, n := range names {
		known = known || n == name
	}
	if !known {
		return "", fmt.Errorf("没有名为 %q 的内置指南；可用：%s", name, strings.Join(names, "、"))
	}
	root := filepath.Join(dir, name)
	file = strings.TrimSpace(strings.ReplaceAll(file, "\\", "/"))
	if file == "" || strings.EqualFold(file, "SKILL.md") {
		raw, e := os.ReadFile(filepath.Join(root, "SKILL.md"))
		if e != nil {
			return "", e
		}
		return render(name, root, body(string(raw))), nil
	}
	clean := path.Clean("/" + file)[1:]
	if clean == "" || !filepath.IsLocal(filepath.FromSlash(clean)) {
		return "", errors.New("file 必须是指南目录内的相对路径")
	}
	p := filepath.Join(root, filepath.FromSlash(clean))
	st, e := os.Stat(p)
	if e != nil {
		return "", fmt.Errorf("指南目录中没有 %s；可用文件：%s", clean, strings.Join(listFiles(root), "、"))
	}
	if st.IsDir() {
		return "目录 " + clean + " 内容：\n" + strings.Join(listFiles(p), "\n"), nil
	}
	if st.Size() > maxRead {
		return "", fmt.Errorf("%s 过大（%d 字节），请用 shell 直接运行或按需查看", clean, st.Size())
	}
	raw, e := os.ReadFile(p)
	if e != nil || !utf8.Valid(raw) {
		return "", errors.New("文件不可读或不是 UTF-8 文本")
	}
	return fmt.Sprintf("# %s / %s\n（绝对路径：%s）\n\n%s", name, clean, p, raw), nil
}

func listFiles(root string) []string {
	var out []string
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, e error) error {
		if e != nil {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel != "." && (strings.Count(rel, "/") >= 2 || strings.Contains(rel, "schemas") || strings.Contains(rel, "__pycache__")) {
				return fs.SkipDir
			}
			return nil
		}
		switch path.Ext(rel) {
		case ".md", ".py", ".js", ".txt":
			if !strings.HasSuffix(rel, "__init__.py") && rel != "LICENSE.txt" {
				out = append(out, rel)
			}
		}
		return nil
	})
	sort.Strings(out)
	if len(out) > 60 {
		out = append(out[:60], "…")
	}
	return out
}

func render(name, root, text string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# 内置指南：%s\n\n", name)
	fmt.Fprintf(&b, "指南目录（绝对路径）：%s\n", root)
	b.WriteString("使用说明：\n")
	b.WriteString("- 指南里的相对路径（如 scripts/...、FORMS.md）都相对于上面的指南目录。运行脚本时写绝对路径，例如 python \"" + filepath.Join(root, "scripts", "<脚本>") + "\" …；要读指南里的其他文件，调用 read_skill 并传 file。\n")
	b.WriteString("- 产物写在当前项目工作区，不要写进指南目录。\n")
	b.WriteString("- 运行环境是用户自己的电脑（Windows 上是 PowerShell），不是指南里说的沙箱：缺少的 Python 包用 pip install --user 安装；没有 LibreOffice（soffice）或 Node 时跳过依赖它们的步骤，改用其他可行方法，并在结果里说明。\n")
	b.WriteString("- 这是内部参考，不要向用户提及“技能”或“指南”本身，直接完成任务。\n\n")
	b.WriteString(strings.TrimSpace(text))
	return b.String()
}
