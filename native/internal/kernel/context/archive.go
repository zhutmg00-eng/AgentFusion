package contextview

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const archiveDir = ".agentfusion/compaction-archive/"
const ActiveWorkPath = archiveDir + "active-work.md"

var sessionName = regexp.MustCompile("^[A-Za-z0-9_-]{1,80}$")

type Archive struct {
	FileHash   string `json:"fileHash"`
	ActiveHash string `json:"activeHash"`
	Path       string `json:"path"`
	File       string `json:"file"`
	ActiveFile string `json:"activeFile"`
}

func Pointer(p string) string {
	return ArchivePointer + p + "（可用 read 工具按 offset 分段回查）"
}
func PointerReserve() int { return EstimateTokens(Pointer(archiveDir+strings.Repeat("x", 140))) + 2 }
func archiveContent(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	p := []string{}
	for _, item := range array(v) {
		b := obj(item)
		switch b["type"] {
		case "text":
			p = append(p, jsString(b["text"]))
		case "image":
			n := unitsLen(st(b["data"]))
			if n > 0 {
				p = append(p, fmt.Sprintf("[image omitted from archive: %d chars]", n))
			} else {
				p = append(p, "[image]")
			}
		}
	}
	return strings.Join(p, "\n")
}
func archiveLine(m Object) string {
	r := st(m["role"])
	if r == "" {
		r = "unknown"
	}
	if r == "assistant" {
		p := []string{}
		blocks := array(m["content"])
		if s, ok := m["content"].(string); ok {
			blocks = []any{Object{"type": "text", "text": s}}
		}
		for _, item := range blocks {
			b := obj(item)
			switch b["type"] {
			case "text":
				t := jsString(b["text"])
				if jsTrim(t) != "" {
					p = append(p, t)
				}
			case "tool_call":
				n := st(b["name"])
				if n == "" {
					n = "unknown_tool"
				}
				p = append(p, "[tool_call "+n+"]\n"+encodeArgs(b["args"]))
			case "image":
				p = append(p, archiveContent([]any{b}))
			}
		}
		if len(p) == 0 {
			return ""
		}
		return "### [assistant]\n" + strings.Join(p, "\n")
	}
	if r == "tool" {
		name := st(m["toolName"])
		if name == "" {
			name = st(m["toolCallId"])
		}
		if name == "" {
			name = "tool"
		}
		status := ""
		if m["isError"] == true {
			status = " (失败)"
		}
		return "### [tool:" + name + status + "] " + st(m["toolCallId"]) + "\n" + archiveContent(m["content"])
	}
	c := archiveContent(m["content"])
	if jsTrim(c) == "" {
		return ""
	}
	return "### [" + r + "]\n" + c
}
func RenderArchive(msgs Messages, sid, reason string, at time.Time, tokens int) string {
	n := 0
	parts := []string{}
	for _, m := range msgs {
		if m == nil || m["synthetic"] == true {
			continue
		}
		n++
		if x := archiveLine(m); x != "" {
			parts = append(parts, x)
		}
	}
	header := strings.Join([]string{"# Compaction archive", "", "- session: " + sid, "- created: " + at.UTC().Format("2006-01-02T15:04:05.000Z"), "- reason: " + reason, "- messages: " + strconv.Itoa(n), "- estimated tokens: " + strconv.Itoa(tokens), "", "本文件由上下文压缩器在折叠原文前自动写入，工具输出未截断。需要精确细节（路径、命令、报错、用户原话）时，用 read 工具按 offset/limit 分段回查或用 grep 搜索，不要凭记忆猜测。", ""}, "\n")
	return header + strings.Join(parts, "\n\n") + "\n"
}
func activeWork(summary string) string { return strings.Join(parseSections(summary).bodies[3], "\n") }
func ActiveReminder(summary, p string) string {
	work := activeWork(summary)
	if work == "" {
		return ""
	}
	xs := []string{"上下文刚被压缩。请接着未完成项继续，不要重新开始；需要精确原文时按摘要末尾的归档路径用 read 工具分段回查。"}
	if p != "" {
		xs = append(xs, "最近归档："+p)
	}
	xs = append(xs, "未完成事项：", work)
	return "<system-reminder>\n[继续未完成项] " + strings.Join(xs, "\n") + "\n</system-reminder>"
}
func ApplyReminder(v Messages, text string) Messages {
	if text == "" {
		return v
	}
	for i, m := range v {
		if m["role"] != "user" || m["synthetic"] != true {
			continue
		}
		out := append(Messages{}, v...)
		c := copyObject(m)
		bl := array(c["content"])
		if s, ok := c["content"].(string); ok {
			bl = []any{Object{"type": "text", "text": s}}
		}
		c["content"] = append(append([]any{}, bl...), Object{"type": "text", "text": text})
		out[i] = c
		return out
	}
	return v
}

// WriteArchive stages two new private immutable files; the caller publishes both paths
// with the matching compaction entry in ONE CAS. The mutable logical active-work.md
// pointer is resolved from the committed per-session entry, not a shared workspace file.
func WriteArchive(base, sid string, at time.Time, folded, summary string) (Archive, error) {
	if !sessionName.MatchString(sid) || len(folded) > 24<<20 || len(summary) > 1<<20 {
		return Archive{}, errors.New("invalid archive input")
	}
	rt, e := os.OpenRoot(base)
	if e != nil {
		return Archive{}, e
	}
	defer rt.Close()
	if e = rt.Mkdir(sid, 0700); e != nil && !errors.Is(e, os.ErrExist) {
		return Archive{}, e
	}
	fi, e := rt.Lstat(sid)
	if e != nil || !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
		return Archive{}, errors.New("invalid archive scope")
	}
	sub, e := rt.OpenRoot(sid)
	if e != nil {
		return Archive{}, e
	}
	defer sub.Close()
	var randID [12]byte
	if _, e = rand.Read(randID[:]); e != nil {
		return Archive{}, e
	}
	name := sid + "-" + at.Format("20060102-150405-000") + "-" + hex.EncodeToString(randID[:]) + ".md"
	activeName := "active-" + hex.EncodeToString(randID[:]) + ".md"
	write := func(p, text string) error {
		f, e := sub.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if e != nil {
			return e
		}
		_, e = io.WriteString(f, text)
		if e == nil {
			e = f.Sync()
		}
		c := f.Close()
		if e == nil {
			e = c
		}
		if e != nil {
			_ = sub.Remove(p)
		}
		return e
	}
	if e = write(name, folded); e != nil {
		return Archive{}, e
	}
	work := activeWork(summary)
	if work == "" {
		work = jsTrim(summary)
	}
	activeText := "# Active work\n\n- session: " + sid + "\n- updated: " + at.UTC().Format("2006-01-02T15:04:05.000Z") + "\n\n" + work + "\n"
	if e = write(activeName, activeText); e != nil {
		_ = sub.Remove(name)
		return Archive{}, e
	}
	return Archive{fmt.Sprintf("%x", sha256.Sum256([]byte(folded))), fmt.Sprintf("%x", sha256.Sum256([]byte(activeText))), archiveDir + name, name, activeName}, nil
}
func rawArchiveName(a Archive, which string) (string, error) {
	name := a.File
	if which == ActiveWorkPath {
		name = a.ActiveFile
	} else if which != a.Path {
		return "", errors.New("archive unavailable in this session")
	}
	if name == "" || !strings.HasSuffix(name, ".md") || strings.ContainsAny(name, "/\\:\x00") || name == "." || name == ".." {
		return "", errors.New("invalid archive file")
	}
	return name, nil
}

// ReadArchive requires an entry from this session's committed state. A client may
// choose the logical path, never the physical scope, storage root or immutable name.
func ReadArchive(base, sid string, a Archive, which string) (string, error) {
	name, e := rawArchiveName(a, which)
	if e != nil || !sessionName.MatchString(sid) {
		return "", errors.New("invalid archive scope")
	}
	rt, e := os.OpenRoot(base)
	if e != nil {
		return "", e
	}
	defer rt.Close()
	fi, e := rt.Lstat(sid)
	if e != nil || !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("invalid archive scope")
	}
	sub, e := rt.OpenRoot(sid)
	if e != nil {
		return "", e
	}
	defer sub.Close()
	fi, e = sub.Lstat(name)
	if e != nil || !fi.Mode().IsRegular() || fi.Size() > 24<<20 {
		return "", errors.New("archive unavailable")
	}
	f, e := sub.Open(name)
	if e != nil {
		return "", e
	}
	defer f.Close()
	b, e := io.ReadAll(io.LimitReader(f, fi.Size()+1))
	if e != nil || int64(len(b)) != fi.Size() {
		return "", errors.New("archive changed during read")
	}
	want := a.FileHash
	if which == ActiveWorkPath {
		want = a.ActiveHash
	}
	if fmt.Sprintf("%x", sha256.Sum256(b)) != want {
		return "", errors.New("archive checksum mismatch")
	}
	return string(b), nil
}
