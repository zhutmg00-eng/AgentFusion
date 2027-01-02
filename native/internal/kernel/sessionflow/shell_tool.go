package sessionflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"

	"agentfusion/native/internal/kernel/execution"
)

const (
	defaultShellTimeout = 60 * time.Second
	maxShellTimeout     = 300 * time.Second
	maxShellCommandLen  = 32 * 1024
	maxShellOutputHead  = 48 * 1024
	maxShellOutputTail  = 16 * 1024
)

func shellToolName() string {
	if runtime.GOOS == "windows" {
		return "powershell"
	}
	return "bash"
}

func shellForegroundTool(work string) (string, execution.Foreground) {
	name := shellToolName()
	desc := "在当前项目工作区执行 PowerShell 命令（可运行 Python、解压压缩包、检索构建与脚本任务；受审批模式把关，超时自动终止进程树）。" +
		"这是 PowerShell 不是 Bash：不支持 heredoc（<<EOF）；多行脚本请先用 write 写成 .py/.ps1 文件再运行。输出已是 UTF-8，Python 已启用 UTF-8 模式。长任务请设置 timeout_seconds（1–300）。"
	if name == "bash" {
		desc = "在当前项目工作区执行 Bash 命令（可运行脚本、检索构建与文件处理任务；受审批模式把关，超时自动终止进程组）。"
	}
	params := M{
		"type":                 "object",
		"additionalProperties": false,
		"required":             []string{"command"},
		"properties": M{
			"command":         M{"type": "string", "minLength": 1},
			"cwd":             M{"type": "string"},
			"timeout_seconds": M{"type": "integer", "minimum": 1, "maximum": 300},
		},
	}
	return name, execution.Foreground{
		Description: desc,
		Parameters:  params,
		Validate: func(args M) error {
			cmd, ok := args["command"].(string)
			if !ok || strings.TrimSpace(cmd) == "" || len(cmd) > maxShellCommandLen || !utf8.ValidString(cmd) {
				return errors.New("command 必须为非空 UTF-8 命令")
			}
			if rawCwd, has := args["cwd"]; has {
				cs, ok := rawCwd.(string)
				if !ok {
					return errors.New("cwd 必须为字符串")
				}
				if strings.TrimSpace(cs) != "" {
					if _, err := resolveWorkSubdir(work, cs); err != nil {
						return err
					}
				}
			}
			if rawT, has := args["timeout_seconds"]; has {
				n, ok := shellInt(rawT)
				if !ok || n < 1 || n > 300 {
					return errors.New("timeout_seconds 须为 1–300 的整数")
				}
			}
			return nil
		},
		Run: func(ctx context.Context, r execution.Request) (string, error) {
			command, _ := r.Args["command"].(string)
			dir := work
			if rawCwd, _ := r.Args["cwd"].(string); strings.TrimSpace(rawCwd) != "" {
				resolved, err := resolveWorkSubdir(work, rawCwd)
				if err != nil {
					return "工作目录不可用：" + err.Error(), nil
				}
				dir = resolved
			}
			timeout := defaultShellTimeout
			if n, ok := shellInt(r.Args["timeout_seconds"]); ok && n >= 1 {
				timeout = min(maxShellTimeout, time.Duration(n)*time.Second)
			}
			out, exitCode, timedOut, err := runContainedShell(ctx, dir, command, timeout)
			if err != nil {
				return fmt.Sprintf("命令无法启动：%v", err), nil
			}
			var b strings.Builder
			if timedOut {
				fmt.Fprintf(&b, "[命令在 %ds 后超时并已终止进程树]\n", int(timeout.Seconds()))
			}
			fmt.Fprintf(&b, "退出码：%d\n", exitCode)
			if strings.TrimSpace(out) == "" {
				b.WriteString("（无输出）")
			} else {
				b.WriteString(out)
			}
			return b.String(), nil
		},
	}
}

func shellInt(v any) (int, bool) {
	switch x := v.(type) {
	case int:
		return x, true
	case int64:
		return int(x), true
	case float64:
		if float64(int(x)) == x {
			return int(x), true
		}
	case json.Number:
		// The executor freezes arguments with UseNumber, so every number a
		// model sends reaches Validate/Run as json.Number.
		if n, e := x.Int64(); e == nil {
			return int(n), true
		}
		if f, e := x.Float64(); e == nil && float64(int(f)) == f {
			return int(f), true
		}
	}
	return 0, false
}

func resolveWorkSubdir(work, sub string) (string, error) {
	base, err := filepath.EvalSymlinks(work)
	if err != nil {
		return "", err
	}
	sub = strings.TrimSpace(sub)
	if sub == "" || sub == "." {
		return base, nil
	}
	if strings.IndexByte(sub, 0) >= 0 || strings.HasPrefix(sub, "~") || strings.HasPrefix(sub, "\\\\") {
		return "", errors.New("cwd 不在工作区内")
	}
	clean := filepath.Clean(sub)
	if filepath.IsAbs(clean) {
		rel, err := filepath.Rel(base, clean)
		if err != nil {
			return "", errors.New("cwd 不在工作区内")
		}
		clean = rel
	}
	if !filepath.IsLocal(clean) || strings.Contains(clean, ":") {
		return "", errors.New("cwd 不在工作区内")
	}
	for _, seg := range strings.Split(filepath.ToSlash(clean), "/") {
		if strings.EqualFold(seg, ".git") || strings.EqualFold(seg, ".agentfusion") {
			return "", errors.New("不允许在受保护目录执行命令")
		}
	}
	target := filepath.Join(base, clean)
	realTarget, err := filepath.EvalSymlinks(target)
	if err != nil {
		return "", errors.New("cwd 目录不存在")
	}
	relReal, err := filepath.Rel(base, realTarget)
	if err != nil || !filepath.IsLocal(relReal) {
		return "", errors.New("cwd 越出工作区边界")
	}
	st, err := os.Stat(realTarget)
	if err != nil || !st.IsDir() {
		return "", errors.New("cwd 不是有效目录")
	}
	return realTarget, nil
}

// boundedOutput keeps the first maxShellOutputHead bytes and the last
// maxShellOutputTail bytes of combined stdout/stderr so huge command outputs
// remain bounded and never exhaust memory or context.
type boundedOutput struct {
	mu      sync.Mutex
	head    bytes.Buffer
	tail    []byte
	dropped int
}

func (b *boundedOutput) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := len(p)
	if b.head.Len() < maxShellOutputHead {
		take := min(len(p), maxShellOutputHead-b.head.Len())
		b.head.Write(p[:take])
		p = p[take:]
	}
	if len(p) > 0 {
		if len(p) >= maxShellOutputTail {
			b.dropped += len(b.tail) + (len(p) - maxShellOutputTail)
			b.tail = append(b.tail[:0], p[len(p)-maxShellOutputTail:]...)
		} else {
			b.tail = append(b.tail, p...)
			if over := len(b.tail) - maxShellOutputTail; over > 0 {
				b.dropped += over
				copy(b.tail, b.tail[over:])
				b.tail = b.tail[:maxShellOutputTail]
			}
		}
	}
	return n, nil
}

func (b *boundedOutput) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	head := cleanShellText(b.head.Bytes())
	if b.dropped == 0 && len(b.tail) == 0 {
		return head
	}
	tail := cleanShellText(b.tail)
	return fmt.Sprintf("%s\n\n... [已省略中间 %d 字节输出] ...\n\n%s", head, b.dropped, tail)
}

// shellEnv is the child environment: UTF-8 for Python and no colour codes,
// which only cost tokens and confuse the model.
func shellEnv() []string {
	env := os.Environ()
	return append(env, "PYTHONUTF8=1", "PYTHONIOENCODING=utf-8", "NO_COLOR=1", "TERM=dumb", "PY_COLORS=0", "CLICOLOR=0")
}

var ansiEscape = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b[()][0-9A-Za-z]`)

// cleanShellText decodes command output: UTF-8 when valid, otherwise the
// Windows Chinese code page (GB18030, a superset of GBK) when that decodes
// cleanly; then strips ANSI escape sequences.
func cleanShellText(raw []byte) string {
	var s string
	if utf8.Valid(raw) {
		s = string(raw)
	} else if d, e := simplifiedchinese.GB18030.NewDecoder().Bytes(raw); e == nil && utf8.Valid(d) && !bytes.ContainsRune(d, utf8.RuneError) {
		s = string(d)
	} else {
		s = strings.ToValidUTF8(string(raw), "\ufffd")
	}
	if strings.IndexByte(s, 0x1b) >= 0 {
		s = ansiEscape.ReplaceAllString(s, "")
	}
	return s
}
