package execution

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"unicode/utf8"

	"agentfusion/native/internal/kernel/docread"
)

func (x *Executor) relative(path string) (string, error) {
	if path == "" {
		return ".", nil
	}
	if strings.IndexByte(path, 0) >= 0 || strings.HasPrefix(path, "~") || strings.HasPrefix(path, "\\\\") {
		return "", fs.ErrPermission
	}
	clean := filepath.Clean(path)
	if filepath.IsAbs(clean) {
		var e error
		clean, e = filepath.Rel(x.base, clean)
		if e != nil {
			return "", e
		}
	}
	if !filepath.IsLocal(clean) || strings.Contains(clean, ":") {
		return "", fs.ErrPermission
	}
	for _, s := range strings.Split(filepath.ToSlash(clean), "/") {
		if strings.EqualFold(s, ".git") || strings.EqualFold(s, ".agentfusion") || (s != "." && (strings.HasSuffix(s, ".") || strings.HasSuffix(s, " "))) {
			return "", fs.ErrPermission
		}
		// NTFS 8.3 aliases (GIT~1, AGENTF~1) name the same directory under a
		// different spelling; refuse every such segment on Windows.
		if rejectShortNames && shortName.MatchString(s) {
			return "", fs.ErrPermission
		}
	}
	return clean, nil
}

var shortName = regexp.MustCompile(`~[0-9]`)

// rejectShortNames is true on Windows; tests flip it to exercise the rule.
var rejectShortNames = runtime.GOOS == "windows"

// onSystemDrive reports whether a path lives on drive C:, including the
// extended-length (\\?\C:\), device (\\.\C:\) and NT (\??\C:\) spellings.
func onSystemDrive(p string) bool {
	s := strings.ReplaceAll(p, "/", `\`)
	for _, pre := range []string{`\\?\`, `\\.\`, `\??\`} {
		if len(s) >= len(pre) && strings.EqualFold(s[:len(pre)], pre) {
			s = s[len(pre):]
			break
		}
	}
	return len(s) >= 2 && (s[0] == 'c' || s[0] == 'C') && s[1] == ':'
}

// reservedAlias reports whether st is the root's .git or .agentfusion under
// any spelling the file system accepts (case, 8.3 alias, hard-linked dir).
func (x *Executor) reservedAlias(st fs.FileInfo) bool {
	for _, n := range []string{".git", ".agentfusion"} {
		if r, e := x.root.Lstat(n); e == nil && os.SameFile(st, r) {
			return true
		}
	}
	return false
}
func (x *Executor) validatePath(r Request) error {
	f, _ := r.Args["path"].(string)
	rel, e := x.relative(f)
	if e != nil {
		return e
	}
	write := !safe(r.Name)
	if write {
		if onSystemDrive(x.base) || rel == "." {
			return fs.ErrPermission
		}
		p := strings.ToLower(filepath.ToSlash(rel))
		for _, frozen := range x.protected {
			if frozen == "." || p == frozen || strings.HasPrefix(p, frozen+"/") || strings.HasPrefix(frozen, p+"/") {
				return fs.ErrPermission
			}
		}
	}
	// No tool-provided links, mount devices or special files. Root separately
	// constrains resolution relative to its open directory handle.
	walk := "."
	for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
		walk = filepath.Join(walk, part)
		st, e := x.root.Lstat(walk)
		if errors.Is(e, fs.ErrNotExist) {
			break
		}
		if e != nil {
			return e
		}
		if x.reservedAlias(st) {
			return fs.ErrPermission
		}
		if write {
			for _, locked := range x.cfg.ProtectedPaths {
				protected, _ := x.relative(locked)
				frozen, err := x.root.Stat(protected)
				if err == nil && os.SameFile(st, frozen) {
					return fs.ErrPermission
				}
				if err != nil && !errors.Is(err, fs.ErrNotExist) {
					return fs.ErrPermission
				}
			}
		}
		if st.Mode()&os.ModeSymlink != 0 || (!st.IsDir() && !st.Mode().IsRegular()) {
			return fs.ErrPermission
		}
	}
	return nil
}
func (x *Executor) file(ctx context.Context, r Request) M {
	if ctx.Err() != nil {
		return cancelled(r)
	}
	if e := x.validatePath(r); e != nil {
		return denied(r, "permission", "路径不在允许范围内或为受保护输入")
	}
	raw, _ := r.Args["path"].(string)
	rel, _ := x.relative(raw)
	shown := filepath.ToSlash(rel)
	abs := filepath.Join(x.base, rel)
	if r.Name == "read_document" {
		return x.readDocument(ctx, r, rel, abs, shown)
	}
	if r.Name == "find" || r.Name == "grep" {
		return x.search(ctx, r, rel)
	}
	if r.Name == "ls" {
		f, e := x.root.Open(rel)
		if e != nil {
			return x.ioerror(r, e, shown)
		}
		defer f.Close()
		items, e := f.ReadDir(-1)
		if e != nil {
			return x.ioerror(r, e, shown)
		}
		sort.Slice(items, func(i, j int) bool {
			a, b := items[i].Name(), items[j].Name()
			if strings.EqualFold(a, b) {
				return a < b
			}
			return strings.ToLower(a) < strings.ToLower(b)
		})
		lim := 500
		if n, ok := r.Args["limit"].(int); ok {
			lim = n
		}
		names := []string{}
		for _, d := range items {
			if ctx.Err() != nil {
				return cancelled(r)
			}
			if len(names) >= lim {
				break
			}
			name := d.Name()
			if d.IsDir() {
				name += "/"
			}
			names = append(names, name)
		}
		text := strings.Join(names, "\n")
		details := M{"path": abs, "count": len(names)}
		if len(items) == 0 {
			text = "（空目录）"
		} else {
			truncated := len(items) > len(names)
			details["truncated"] = truncated
			if truncated {
				text += fmt.Sprintf("\n\n[已达上限 %d 条：提高 limit 可查看更多]", lim)
			}
		}
		out := result(r.CallID, r.Name, text)
		out["details"] = details
		return out
	}
	var data []byte
	if r.Name == "read" || r.Name == "edit" {
		f, e := x.root.Open(rel)
		if e != nil {
			return x.ioerror(r, e, shown)
		}
		defer f.Close()
		st, e := f.Stat()
		if e != nil {
			return x.ioerror(r, e, shown)
		}
		if !st.Mode().IsRegular() {
			return failure(r, "arguments", "不是普通文件："+shown, true)
		}
		if !singleLink(f, st) {
			return denied(r, "permission", "文件有多个链接或无法确认归属，拒绝读取。")
		}
		maxRead := int64(16 << 20)
		isDoc := r.Name == "read" && docread.IsDocumentExt(filepath.Ext(rel))
		if isDoc {
			maxRead = docread.MaxFileBytes
		}
		data, e = io.ReadAll(io.LimitReader(f, maxRead+1))
		if e != nil {
			return x.ioerror(r, e, shown)
		}
		if int64(len(data)) > maxRead {
			return failure(r, "environment", fmt.Sprintf("文件超过本通道 %d MiB 限制", maxRead>>20), true)
		}
		if isDoc {
			res, derr := docread.Extract(ctx, filepath.Base(rel), data, docread.Options{MaxChars: 512 * 1024})
			if derr != nil {
				return failure(r, "execution", "解析文档失败："+derr.Error(), true)
			}
			header := fmt.Sprintf("[已自动解析 %s 文档；如需翻页、读取 ZIP 内文件或渲染 PDF 页面图像，请使用 read_document]\n\n", strings.ToUpper(res.Kind))
			data = []byte(header + res.Text)
		} else if bytes.IndexByte(data[:min(len(data), 4096)], 0) >= 0 || !utf8.Valid(data) {
			return failure(r, "arguments", "这是非 UTF-8 文本或二进制文件，未修改。", true)
		}
		if ctx.Err() != nil {
			return cancelled(r)
		}
	}
	if r.Name == "read" {
		if len(data) == 0 {
			out := result(r.CallID, r.Name, "（空文件）")
			out["details"] = M{"path": abs, "lines": 0, "totalLines": 0}
			return out
		}
		lines := strings.Split(normalLF(string(data)), "\n")
		if lines[len(lines)-1] == "" {
			lines = lines[:len(lines)-1]
		}
		start, cap := 1, 2000
		if v, ok := r.Args["offset"].(int); ok {
			start = v
		}
		if v, ok := r.Args["limit"].(int); ok {
			cap = v
		}
		if start > len(lines) {
			out := failure(r, "arguments", fmt.Sprintf("offset %d 超出文件末尾：文件共 %d 行。", start, len(lines)), true)
			out["details"] = M{"path": abs, "totalLines": len(lines)}
			return out
		}
		var b strings.Builder
		n := 0
		bytesCut := false
		for i := start - 1; i < len(lines) && n < cap; i++ {
			if ctx.Err() != nil {
				return cancelled(r)
			}
			t := fmt.Sprintf("%5d| %s", i+1, lines[i])
			if n > 0 && b.Len()+len(t)+2 > 100*1024 {
				bytesCut = true
				break
			}
			if n > 0 {
				b.WriteByte('\n')
			}
			b.WriteString(t)
			n++
		}
		end := start + n - 1
		more := end < len(lines)
		details := M{"path": abs, "startLine": start, "endLine": end, "lines": n, "truncated": more}
		if more {
			why := fmt.Sprintf("已达到 %d 行上限", cap)
			if bytesCut {
				why = "已达到 100KB 输出上限"
			}
			fmt.Fprintf(&b, "\n\n[显示第 %d-%d 行：%s，内容被截断。继续阅读请使用 offset=%d]", start, end, why, end+1)
		} else {
			details["totalLines"] = end
		}
		out := result(r.CallID, r.Name, b.String())
		out["details"] = details
		return out
	}
	text, _ := r.Args["content"].(string)
	var reps int
	if r.Name == "edit" {
		edits := r.Args["edits"].([]any)
		var why string
		text, why = apply(string(data), edits)
		reps = len(edits)
		if why != "" {
			out := failure(r, "arguments", "edit 失败："+why, true)
			out["details"] = M{"code": "EDIT_MATCH_FAILED"}
			out["recovery"].(M)["hint"] = "先 read 核对原文，oldText 必须唯一匹配，保留空白且去掉行号。"
			return out
		}
	}
	if len(text) > 16<<20 {
		return failure(r, "arguments", "输出超过本通道 16 MiB 限制", false)
	}
	if x.cfg.BeforeWrite != nil {
		if e := x.cfg.BeforeWrite(ctx, cloned(r)); e != nil {
			return denied(r, "permission", "无法验证写入前条件。")
		}
	}
	if !x.authorized(ctx, r) {
		if ctx.Err() != nil {
			return cancelled(r)
		}
		return denied(r, "permission", "执行时权限已改变。")
	}
	if x.validatePath(r) != nil {
		return denied(r, "permission", "路径已改变。")
	}
	parent := filepath.Dir(rel)
	if e := x.root.MkdirAll(parent, 0700); e != nil {
		return x.ioerror(r, e, shown)
	}
	d, e := x.root.OpenRoot(parent)
	if e != nil {
		return x.ioerror(r, e, shown)
	}
	defer d.Close()
	sameParent := func() bool {
		pinned, er := d.Stat(".")
		live, e := x.root.Stat(parent)
		return er == nil && e == nil && os.SameFile(pinned, live)
	}
	if !sameParent() {
		return denied(r, "permission", "目录归属已改变。")
	}
	name := filepath.Base(rel)
	perm := fs.FileMode(0600)
	if st, e := d.Lstat(name); e == nil {
		if !st.Mode().IsRegular() {
			return denied(r, "permission", "目标不是普通文件。")
		}
		perm = st.Mode().Perm()
	} else if !errors.Is(e, fs.ErrNotExist) {
		return x.ioerror(r, e, shown)
	}
	var token [12]byte
	if _, e = rand.Read(token[:]); e != nil {
		return failure(r, "environment", "无法准备暂存文件。", false)
	}
	tmp := ".agentfusion-stage-" + hex.EncodeToString(token[:])
	f, e := d.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if e != nil {
		return x.ioerror(r, e, shown)
	}
	defer d.Remove(tmp)
	_, err := f.WriteString(text)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		return x.ioerror(r, err, shown)
	}
	if ctx.Err() != nil {
		return cancelled(r)
	}
	if !x.authorized(ctx, r) || x.validatePath(r) != nil || !sameParent() {
		return denied(r, "permission", "提交前路径或权限已改变。")
	}
	if r.Name == "edit" {
		target, err := d.Open(name)
		if err != nil {
			return x.ioerror(r, err, shown)
		}
		now, err := io.ReadAll(io.LimitReader(target, int64(len(data))+1))
		target.Close()
		if err != nil || !bytes.Equal(data, now) {
			return failure(r, "arguments", "编辑前文件已改变，请重新读取。", false)
		}
	}
	if e := d.Rename(tmp, name); e != nil {
		return x.ioerror(r, e, shown)
	}
	if x.cfg.AfterWrite != nil {
		if e := x.cfg.AfterWrite(ctx, cloned(r)); e != nil {
			return failure(r, "execution", "文件已保存，后置记录失败；请核对，勿重放。", true)
		}
	}
	out := result(r.CallID, r.Name, fmt.Sprintf("已写入 %s（%d 字节）", shown, len(text)))
	out["details"] = M{"path": abs, "bytes": len(text)}
	if r.Name == "edit" {
		out = result(r.CallID, r.Name, fmt.Sprintf("已替换 %d 处内容：%s", reps, shown))
		out["details"] = M{"path": abs, "replacements": reps}
	}
	return out
}
func (x *Executor) ioerror(r Request, e error, shown string) M {
	if errors.Is(e, fs.ErrNotExist) {
		return failure(r, "not_found", "文件不存在："+shown, true)
	}
	if errors.Is(e, fs.ErrPermission) {
		return failure(r, "permission", "路径访问被拒绝。", true)
	}
	return failure(r, "execution", "无法完成文件操作："+shown, true)
}
func normalLF(v string) string {
	return strings.ReplaceAll(strings.ReplaceAll(v, "\r\n", "\n"), "\r", "\n")
}
func apply(raw string, edits []any) (string, string) {
	bom := ""
	if strings.HasPrefix(raw, "\ufeff") {
		bom = "\ufeff"
		raw = strings.TrimPrefix(raw, bom)
	}
	crlf := strings.Contains(raw, "\r\n") && strings.Index(raw, "\r\n") < strings.Index(raw, "\n")
	base := normalLF(raw)
	type span struct {
		start, end int
		new        string
	}
	s := make([]span, 0, len(edits))
	size := int64(len(base))
	for _, v := range edits {
		o := v.(map[string]any)
		old, newText := normalLF(o["oldText"].(string)), normalLF(o["newText"].(string))
		at := strings.Index(base, old)
		if at < 0 {
			return "", "未找到匹配的 oldText。"
		}
		if strings.Contains(base[at+1:], old) {
			return "", "匹配不唯一。"
		}
		if old == newText {
			return "", "oldText 与 newText 相同，没有可应用的改动。"
		}
		size += int64(len(newText) - len(old))
		if size > 16<<20 {
			return "", "编辑结果超过大小限制。"
		}
		s = append(s, span{at, at + len(old), newText})
	}
	sort.Slice(s, func(i, j int) bool { return s[i].start < s[j].start })
	var b strings.Builder
	pos := 0
	for _, a := range s {
		if a.start < pos {
			return "", "匹配范围重叠；请合并为一条 edit。"
		}
		b.WriteString(base[pos:a.start])
		b.WriteString(a.new)
		pos = a.end
	}
	b.WriteString(base[pos:])
	out := b.String()
	if crlf {
		out = strings.ReplaceAll(out, "\n", "\r\n")
	}
	return bom + out, ""
}
