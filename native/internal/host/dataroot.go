// Package host owns the desktop process side: data root resolution, the Node
// child process, the Windows job object and bounded diagnostics.
package host

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"runtime"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

const (
	// DataRootConfigName is the sidecar file the installer writes next to the
	// executable (src/desktop/data-root.cjs CONFIG_NAME).
	DataRootConfigName = "agentfusion-data-root.txt"
	// DataRootConfigMaxBytes mirrors MAX_BYTES in src/desktop/data-root.cjs.
	DataRootConfigMaxBytes = 4096
	// DefaultDataRoot is the portable default (MYGO_DESKTOP.md §3.1).
	DefaultDataRoot = `D:\AgentFusion`
	// EnvDataRoot is the override variable name.
	EnvDataRoot = "FUSION_DATA_ROOT"
)

// Resolution errors. They wrap the same cases src/desktop/data-root.cjs throws for,
// so an invalid configuration never silently falls back to a default.
var (
	ErrDataRootTooShort     = errors.New("数据目录配置为空或过长")
	ErrDataRootEncoding     = errors.New("安装数据目录配置必须使用 UTF-8 或带 BOM 的 UTF-16LE")
	ErrDataRootNotAbsolute  = errors.New("数据目录必须是绝对的本地磁盘目录")
	ErrDataRootIsDriveRoot  = errors.New("数据目录不能是磁盘根目录")
	ErrDataRootProtected    = errors.New("数据目录不能位于系统盘 C 盘")
	ErrDataRootConfigBroken = errors.New("安装数据目录配置无效。请重新运行安装程序")
	ErrDataRootNested       = errors.New("安装目录和数据目录必须分开，不能互相包含")
)

// drivePathRe is the same shape check the Node side uses:
// ^[a-z]:[\\/][^\r\n\x00]+$ (case insensitive).
var drivePathRe = regexp.MustCompile(`^[a-zA-Z]:[\\/][^\r\n\x00]+$`)

// FileInfo is the subset of os.FileInfo the resolver needs.
type FileInfo struct {
	IsFile bool
	Size   int64
}

// FileSystem is the minimal filesystem surface used by ResolveDataRoot, so the
// resolver can be tested without touching the disk.
type FileSystem interface {
	Stat(name string) (FileInfo, error)
	ReadFile(name string) ([]byte, error)
}

// OSFileSystem is the real filesystem.
type OSFileSystem struct{}

// Stat implements FileSystem.
func (OSFileSystem) Stat(name string) (FileInfo, error) {
	st, err := os.Stat(name)
	if err != nil {
		return FileInfo{}, err
	}
	return FileInfo{IsFile: st.Mode().IsRegular(), Size: st.Size()}, nil
}

// ReadFile implements FileSystem.
func (OSFileSystem) ReadFile(name string) ([]byte, error) { return os.ReadFile(name) }

// DataRootOptions mirrors the options of src/desktop/data-root.cjs
// resolveDesktopDataRoot().
type DataRootOptions struct {
	// Override is the FUSION_DATA_ROOT value (usually os.Getenv(EnvDataRoot)).
	Override string
	// Packaged reports whether this runs from an installed package (as opposed
	// to a portable/dev run).
	Packaged bool
	// ConfigDir allows a source build to find the sidecar beside the project
	// rather than looking in the temporary directory used by go run.
	ConfigDir string
	// Platform is a GOOS value or "win32"; empty means runtime.GOOS.
	Platform string
	// ExecPath is the absolute path of the running AgentFusion executable.
	ExecPath string
	// Fallback is used when nothing else is configured; empty means
	// DefaultDataRoot.
	Fallback string
	// FileSystem defaults to OSFileSystem.
	FileSystem FileSystem
}

// ResolveDataRoot reproduces src/desktop/data-root.cjs resolveDesktopDataRoot():
//
//	FUSION_DATA_ROOT (trimmed, non-empty)
//	  -> <installDir>/agentfusion-data-root.txt on Windows when configured
//	  -> DefaultDataRoot
//
// An empty or whitespace-only FUSION_DATA_ROOT falls through exactly like the
// Node code. Any other invalid value is an error: the resolver never silently
// falls back when the configured value is broken.
func ResolveDataRoot(opts DataRootOptions) (string, error) {
	fsys := opts.FileSystem
	if fsys == nil {
		fsys = OSFileSystem{}
	}
	selected := strings.TrimSpace(opts.Override)

	platform := opts.Platform
	if platform == "" {
		platform = runtime.GOOS
	}
	if selected == "" && (opts.Packaged || opts.ConfigDir != "") && isWindowsPlatform(platform) {
		installDir := opts.ConfigDir
		if opts.Packaged {
			installDir = winDirname(opts.ExecPath)
		}
		configPath := winJoin(installDir, DataRootConfigName)
		info, err := fsys.Stat(configPath)
		switch {
		case err != nil:
			if !errors.Is(err, fs.ErrNotExist) {
				return "", fmt.Errorf("读取%s失败: %w", configPath, err)
			}
		default:
			if !info.IsFile || info.Size < 1 || info.Size > DataRootConfigMaxBytes {
				return "", fmt.Errorf("%w: %s", ErrDataRootConfigBroken, configPath)
			}
			data, err := fsys.ReadFile(configPath)
			if err != nil {
				return "", fmt.Errorf("读取%s失败: %w", configPath, err)
			}
			decoded, err := DecodeInstalledDataRoot(data)
			if err != nil {
				return "", err
			}
			if pathContains(installDir, decoded) || pathContains(decoded, installDir) {
				return "", fmt.Errorf("%w: 安装目录 %s，数据目录 %s", ErrDataRootNested, installDir, decoded)
			}
			selected = decoded
		}
	}

	final := selected
	if final == "" {
		final = opts.Fallback
	}
	if final == "" {
		final = DefaultDataRoot
	}
	return VerifyDataRoot(final)
}

// VerifyDataRoot validates one candidate data root the same way the Node side
// verifies the selected value: absolute local drive path, not a drive root, and
// never on the protected C: drive. It returns the normalized path.
func VerifyDataRoot(value string) (string, error) {
	raw := strings.TrimSpace(value)
	if raw == "" {
		return "", fmt.Errorf("%w: 值为空", ErrDataRootNotAbsolute)
	}
	normalized, err := normalizeWindowsPath(raw)
	if err != nil {
		return "", err
	}
	if isDriveRoot(normalized) {
		return "", fmt.Errorf("%w: %s", ErrDataRootIsDriveRoot, normalized)
	}
	if strings.EqualFold(normalized[:2], "c:") {
		return "", fmt.Errorf("%w: %s", ErrDataRootProtected, normalized)
	}
	return normalized, nil
}

// DecodeInstalledDataRoot decodes the installer sidecar file: UTF-8 (optionally
// with a BOM) or UTF-16LE with a BOM, at most DataRootConfigMaxBytes, holding
// one absolute local drive path. It mirrors decodeInstalledDataRoot in
// src/desktop/data-root.cjs, including the "not a drive root" rule.
func DecodeInstalledDataRoot(data []byte) (string, error) {
	if len(data) == 0 || len(data) > DataRootConfigMaxBytes {
		return "", ErrDataRootTooShort
	}
	var text string
	if len(data) >= 2 && data[0] == 0xFF && data[1] == 0xFE {
		decoded, err := decodeUTF16LE(data[2:])
		if err != nil {
			return "", err
		}
		text = decoded
	} else {
		if !utf8.Valid(data) {
			return "", ErrDataRootEncoding
		}
		text = string(trimUTF8BOM(data))
	}
	raw := trimJS(text)
	if !drivePathRe.MatchString(raw) {
		return "", fmt.Errorf("%w: %q", ErrDataRootNotAbsolute, raw)
	}
	normalized, err := normalizeWindowsPath(raw)
	if err != nil {
		return "", err
	}
	if isDriveRoot(normalized) {
		return "", fmt.Errorf("%w: %s", ErrDataRootIsDriveRoot, normalized)
	}
	return normalized, nil
}
func trimUTF8BOM(b []byte) []byte {
	if len(b) >= 3 && b[0] == 0xEF && b[1] == 0xBB && b[2] == 0xBF {
		return b[3:]
	}
	return b
}

// trimJS mirrors JavaScript String.prototype.trim(), which also strips U+FEFF
// (a doubled BOM in the sidecar leaves one behind) while unicode.IsSpace does
// not.
func trimJS(s string) string {
	return strings.TrimFunc(s, func(r rune) bool {
		return r == '\uFEFF' || unicode.IsSpace(r)
	})
}

// decodeUTF16LE decodes strict UTF-16LE: odd lengths, lone surrogates and
// reversed pairs are rejected like TextDecoder("utf-16le", {fatal:true}).
func decodeUTF16LE(b []byte) (string, error) {
	if len(b)%2 != 0 {
		return "", ErrDataRootEncoding
	}
	var sb strings.Builder
	sb.Grow(len(b) / 2)
	for i := 0; i < len(b); {
		unit := rune(uint16(b[i]) | uint16(b[i+1])<<8)
		i += 2
		switch {
		case unit >= 0xD800 && unit <= 0xDBFF:
			if i+1 >= len(b) {
				return "", ErrDataRootEncoding
			}
			low := rune(uint16(b[i]) | uint16(b[i+1])<<8)
			i += 2
			if low < 0xDC00 || low > 0xDFFF {
				return "", ErrDataRootEncoding
			}
			sb.WriteRune(utf16.DecodeRune(unit, low))
		case unit >= 0xDC00 && unit <= 0xDFFF:
			return "", ErrDataRootEncoding
		default:
			sb.WriteRune(unit)
		}
	}
	return sb.String(), nil
}

// normalizeWindowsPath resolves "." and ".." segments like path.win32.normalize
// and rejects anything that is not an absolute local drive path.
func normalizeWindowsPath(p string) (string, error) {
	if !drivePathRe.MatchString(p) {
		return "", fmt.Errorf("%w: %q", ErrDataRootNotAbsolute, p)
	}
	drive := p[:2]
	rest := strings.ReplaceAll(p[2:], "/", `\`)
	segments := strings.Split(rest, `\`)
	out := make([]string, 0, len(segments))
	for _, seg := range segments {
		switch seg {
		case "", ".":
			continue
		case "..":
			if len(out) > 0 {
				out = out[:len(out)-1]
			}
		default:
			out = append(out, seg)
		}
	}
	if len(out) == 0 {
		return drive + `\`, nil
	}
	return drive + `\` + strings.Join(out, `\`), nil
}

func isDriveRoot(normalized string) bool {
	return len(normalized) == 3 && normalized[1] == ':' && normalized[2] == '\\'
}

// pathContains reports whether child is parent or inside parent, matching the
// Node helper: relative(parent, child) is empty, or neither absolute nor
// starting with "..". Windows paths compare case-insensitively.
func pathContains(parent, child string) bool {
	p := strings.ToLower(strings.TrimRight(parent, `\/`))
	c := strings.ToLower(strings.TrimRight(child, `\/`))
	if p == c {
		return true
	}
	return strings.HasPrefix(c, p+`\`)
}

func winDirname(p string) string {
	i := strings.LastIndexAny(p, `\/`)
	switch {
	case i < 0:
		return ""
	case i == 2 && p[1] == ':':
		return p[:3]
	case i == 0:
		return p[:1]
	default:
		return p[:i]
	}
}

func winJoin(dir, name string) string {
	if dir == "" {
		return name
	}
	if strings.HasSuffix(dir, `\`) || strings.HasSuffix(dir, "/") {
		return dir + name
	}
	return dir + `\` + name
}

func isWindowsPlatform(platform string) bool {
	return platform == "windows" || platform == "win32"
}
