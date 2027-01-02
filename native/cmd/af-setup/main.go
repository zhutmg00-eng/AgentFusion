// Command af-setup builds and installs an offline, unregistered Windows x64
// candidate. The only writable installation paths are the five fixed names
// below and a private transaction directory.
package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

const (
	app         = "AgentFusion.exe"
	receipt     = ".agentfusion-go-install-v1.json"
	transaction = ".agentfusion-go-install.pending"
	maxSize     = 128 << 20
)

var payload = []string{app, "LICENSE", "LICENSE-THIRD-PARTY.txt", "README.md"}
var managed = append(slices.Clone(payload), receipt)

type bundle map[string][]byte

// The receipt is canonical and has no dynamic file paths. Never interpret
// content supplied by an installed manifest as a filename.
func (b bundle) validate() error {
	sums := map[string]string{}
	for _, name := range payload {
		if len(b[name]) == 0 || len(b[name]) > maxSize {
			return fmt.Errorf("安装文件缺失或过大 %s", name)
		}
		h := sha256.Sum256(b[name])
		sums[name] = hex.EncodeToString(h[:])
	}
	want, e := json.Marshal(sums)
	if e != nil {
		return e
	}
	if current, ok := b[receipt]; ok && !bytes.Equal(current, want) {
		return errors.New("清单校验失败，拒绝改动已修改的文件")
	}
	b[receipt] = want
	return nil
}

func readFile(root *os.Root, name string) ([]byte, error) {
	info, e := root.Lstat(name)
	if e != nil {
		return nil, e
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxSize {
		return nil, errors.New("拒绝链接或无效文件")
	}
	f, e := root.Open(name)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	data, e := io.ReadAll(io.LimitReader(f, info.Size()+1))
	if e != nil || int64(len(data)) != info.Size() {
		return nil, errors.New("安装文件读取失败")
	}
	return data, nil
}

func loadDir(root *os.Root, names []string) (bundle, error) {
	b := bundle{}
	for _, name := range names {
		data, e := readFile(root, name)
		if e != nil {
			return nil, e
		}
		b[name] = data
	}
	return b, b.validate()
}

func checkBuild(data []byte) error {
	info, e := buildinfo.Read(bytes.NewReader(data))
	if e != nil || info.Path != "agentfusion/native/cmd/agentfusion" {
		return errors.New("缺少 Go 桌面程序")
	}
	settings := map[string]string{}
	for _, s := range info.Settings {
		settings[s.Key] = s.Value
	}
	if settings["GOOS"] != "windows" || settings["GOARCH"] != "amd64" || !slices.Contains(strings.Split(settings["-tags"], ","), "standalone") {
		return errors.New("必须使用 standalone Windows x64 构建")
	}
	return nil
}

func loadSetup(path string) (bundle, error) {
	z, e := zip.OpenReader(path)
	if e != nil {
		return nil, errors.New("未找到内置安装包")
	}
	defer z.Close()
	if len(z.File) != len(managed) {
		return nil, errors.New("安装包不完整")
	}
	b := bundle{}
	for _, entry := range z.File {
		if !slices.Contains(managed, entry.Name) || b[entry.Name] != nil || !entry.Mode().IsRegular() || entry.UncompressedSize64 > maxSize {
			return nil, errors.New("安装包包含非法文件")
		}
		f, e := entry.Open()
		if e != nil {
			return nil, e
		}
		data, e := io.ReadAll(io.LimitReader(f, maxSize+1))
		f.Close()
		if e != nil || len(data) == 0 || len(data) > maxSize {
			return nil, errors.New("安装包校验失败")
		}
		b[entry.Name] = data
	}
	if e = b.validate(); e != nil {
		return nil, e
	}
	return b, checkBuild(b[app])
}

func pack(self, src, dest string) error {
	if !filepath.IsAbs(src) || !filepath.IsAbs(dest) {
		return errors.New("需要便携目录和输出文件的绝对路径")
	}
	root, e := os.OpenRoot(src)
	if e != nil {
		return e
	}
	defer root.Close()
	entries, e := os.ReadDir(src)
	if e != nil || len(entries) != len(payload) {
		return errors.New("便携包应仅含程序、两份许可和说明")
	}
	b, e := loadDir(root, payload)
	if e != nil {
		return e
	}
	if e = checkBuild(b[app]); e != nil {
		return e
	}
	stub, e := os.Open(self)
	if e != nil {
		return e
	}
	defer stub.Close()
	tmp, e := os.CreateTemp(filepath.Dir(dest), ".af-setup-*.tmp")
	if e != nil {
		return e
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	n, e := io.Copy(tmp, stub)
	if e != nil {
		return e
	}
	z := zip.NewWriter(tmp)
	z.SetOffset(n)
	for _, name := range managed {
		member, e := z.Create(name)
		if e != nil {
			return e
		}
		if _, e = member.Write(b[name]); e != nil {
			return e
		}
	}
	if e = z.Close(); e != nil {
		return e
	}
	if e = tmp.Sync(); e != nil {
		return e
	}
	if e = tmp.Close(); e != nil {
		return e
	}
	if _, e = loadSetup(tmp.Name()); e != nil {
		return e
	}
	return os.Link(tmp.Name(), dest)
}

func localDir(dir string) error {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || filepath.Dir(dir) == dir || runtime.GOOS == "windows" && (len(filepath.VolumeName(dir)) != 2 || strings.EqualFold(filepath.VolumeName(dir), "C:")) {
		return errors.New("请指定本地非 C 盘上的独立绝对目录")
	}
	parent := filepath.Dir(dir)
	actual, e := filepath.EvalSymlinks(parent)
	if e != nil || (actual != parent && (runtime.GOOS != "windows" || !strings.EqualFold(actual, parent))) {
		return errors.New("安装目录的上级必须已存在且无链接")
	}
	return nil
}

func run(args []string) error {
	if len(args) == 0 || !slices.Contains([]string{"pack", "install", "upgrade", "uninstall", "verify", "recover"}, args[0]) {
		return errors.New("用法：安装器 install|upgrade|verify|uninstall|recover -dir <独立安装目录>")
	}
	fs := flag.NewFlagSet("af-setup", flag.ContinueOnError)
	var dir, src, out string
	if args[0] == "pack" {
		fs.StringVar(&src, "source", "", "便携目录")
		fs.StringVar(&out, "out", "", "安装包路径")
	} else {
		fs.StringVar(&dir, "dir", "", "安装目录绝对路径")
	}
	if e := fs.Parse(args[1:]); e != nil || fs.NArg() != 0 {
		return errors.New("参数错误")
	}
	self, e := os.Executable()
	if e != nil {
		return e
	}
	if args[0] == "pack" {
		return pack(self, src, out)
	}
	b, e := loadSetup(self)
	if e != nil {
		return e
	}
	return deploy(args[0], dir, b)
}

func main() {
	if e := run(os.Args[1:]); e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
	fmt.Println("AgentFusion Go", os.Args[1], "OK")
}
