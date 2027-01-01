package host

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"
)

// encodeUTF16LE builds the "带 BOM 的 UTF-16LE" form the installer writes.
func encodeUTF16LE(s string) []byte {
	units := utf16.Encode([]rune(s))
	out := make([]byte, 0, 2+2*len(units))
	out = append(out, 0xFF, 0xFE)
	for _, u := range units {
		out = append(out, byte(u), byte(u>>8))
	}
	return out
}

// These vectors are the Go port of tests/desktop_install_data.test.mjs.
func TestDecodeInstalledDataRootMatchesNodeVectors(t *testing.T) {
	const name = `E:\桌面应用\调研数据`
	if got, err := DecodeInstalledDataRoot([]byte("\ufeff" + name + "\r\n")); err != nil || got != name {
		t.Fatalf("UTF-8 with BOM: got %q err %v", got, err)
	}
	if got, err := DecodeInstalledDataRoot(encodeUTF16LE("\ufeff" + name + "\r\n")); err != nil || got != name {
		t.Fatalf("UTF-16LE with BOM: got %q err %v", got, err)
	}
	for _, bad := range []string{"relative", `D:\`, `\\share\data`, "D:\\A\nE:\\B", `E:\A\..`} {
		if _, err := DecodeInstalledDataRoot([]byte(bad)); err == nil {
			t.Fatalf("expected error for %q", bad)
		}
	}
}

func TestDecodeInstalledDataRootEdgeCases(t *testing.T) {
	if _, err := DecodeInstalledDataRoot(nil); !errors.Is(err, ErrDataRootTooShort) {
		t.Fatalf("empty: %v", err)
	}
	if _, err := DecodeInstalledDataRoot(make([]byte, DataRootConfigMaxBytes+1)); !errors.Is(err, ErrDataRootTooShort) {
		t.Fatalf("too long: %v", err)
	}
	// UTF-16LE bytes without a BOM are read as UTF-8 (NUL bytes are valid UTF-8)
	// and then fail the path shape check, exactly like the Node decoder.
	if _, err := DecodeInstalledDataRoot(encodeUTF16LE("E:\\Data")[2:]); !errors.Is(err, ErrDataRootNotAbsolute) {
		t.Fatalf("utf-16le without BOM: %v", err)
	}
	// Really invalid UTF-8 is an encoding error.
	if _, err := DecodeInstalledDataRoot([]byte{0x45, 0x3A, 0x5C, 0xC3, 0x28}); !errors.Is(err, ErrDataRootEncoding) {
		t.Fatalf("invalid utf-8: %v", err)
	}
	// Lone surrogate is rejected by the fatal decoder.
	lone := []byte{0xFF, 0xFE, 0x41, 0x00, 0x00, 0xD8, 0x42, 0x00}
	if _, err := DecodeInstalledDataRoot(lone); !errors.Is(err, ErrDataRootEncoding) {
		t.Fatalf("lone surrogate: %v", err)
	}
	// Drive root is rejected after normalization.
	if _, err := DecodeInstalledDataRoot([]byte(`E:\A\..`)); !errors.Is(err, ErrDataRootIsDriveRoot) {
		t.Fatalf("drive root: %v", err)
	}
	// C: is allowed here (the sidecar is verified by VerifyDataRoot only for the
	// protected-drive rule, exactly like the Node split between decode/verify).
	if got, err := DecodeInstalledDataRoot([]byte(`C:\Data`)); err != nil || got != `C:\Data` {
		t.Fatalf("C: decode: %q %v", got, err)
	}
	if _, err := DecodeInstalledDataRoot([]byte(`E:/a/b/../c/`)); err != nil {
		t.Fatalf("slashes: %v", err)
	} else if got, _ := DecodeInstalledDataRoot([]byte(`E:/a/b/../c/`)); got != `E:\a\c` {
		t.Fatalf("normalize: %q", got)
	}
}

type fakeFS struct {
	info    FileInfo
	statErr error
	content []byte
	reads   int
	path    string
}

func (f *fakeFS) Stat(name string) (FileInfo, error) {
	f.path = name
	if f.statErr != nil {
		return FileInfo{}, f.statErr
	}
	return f.info, nil
}

func (f *fakeFS) ReadFile(name string) ([]byte, error) {
	f.reads++
	return f.content, nil
}

func TestResolveDataRootMatchesNodeVectors(t *testing.T) {
	const installDir = `E:\Program Files\AgentFusion`
	const execPath = `E:\Program Files\AgentFusion\AgentFusion.exe`
	fsys := &fakeFS{info: FileInfo{IsFile: true, Size: 100}, content: []byte(`E:\Research data`)}
	opts := DataRootOptions{
		Packaged:   true,
		Platform:   "win32",
		ExecPath:   execPath,
		Fallback:   `D:\AgentFusion`,
		FileSystem: fsys,
	}

	override := opts
	override.Override = `F:\Override`
	if got, err := ResolveDataRoot(override); err != nil || got != `F:\Override` {
		t.Fatalf("override: %q %v", got, err)
	}
	if fsys.reads != 0 {
		t.Fatalf("override must not read the sidecar, reads=%d", fsys.reads)
	}
	if fsys.path != "" {
		t.Fatalf("override must not stat the sidecar, stat=%q", fsys.path)
	}

	if got, err := ResolveDataRoot(opts); err != nil || got != `E:\Research data` {
		t.Fatalf("sidecar: %q %v", got, err)
	}
	if !strings.HasSuffix(fsys.path, `\`+DataRootConfigName) {
		t.Fatalf("sidecar path: %q", fsys.path)
	}

	portable := opts
	portable.Packaged = false
	if got, err := ResolveDataRoot(portable); err != nil || got != `D:\AgentFusion` {
		t.Fatalf("portable: %q %v", got, err)
	}
	portable.ConfigDir = `D:\Source`
	if got, err := ResolveDataRoot(portable); err != nil || got != `E:\Research data` || fsys.path != `D:\Source\agentfusion-data-root.txt` {
		t.Fatalf("source sidecar: %q from %q err %v", got, fsys.path, err)
	}

	fsys.content = []byte(`C:\No`)
	if _, err := ResolveDataRoot(opts); !errors.Is(err, ErrDataRootProtected) {
		t.Fatalf("C: drive: %v", err)
	}
	fsys.content = []byte(`E:\Program Files\agentfusion\data`)
	if _, err := ResolveDataRoot(opts); !errors.Is(err, ErrDataRootNested) {
		t.Fatalf("nested inside install dir: %v", err)
	}
	fsys.content = []byte(`E:\Program Files`)
	if _, err := ResolveDataRoot(opts); !errors.Is(err, ErrDataRootNested) {
		t.Fatalf("install dir inside data dir: %v", err)
	}
}

func TestResolveDataRootFallbackAndErrors(t *testing.T) {
	// Missing sidecar -> default fallback; empty/whitespace override -> fallback.
	fsys := &fakeFS{statErr: os.ErrNotExist}
	opts := DataRootOptions{Packaged: true, Platform: "windows", ExecPath: `E:\App\AgentFusion.exe`, FileSystem: fsys}
	if got, err := ResolveDataRoot(opts); err != nil || got != DefaultDataRoot {
		t.Fatalf("missing sidecar: %q %v", got, err)
	}
	for _, empty := range []string{"", "   ", "\t\n"} {
		o := opts
		o.Override = empty
		o.Packaged = false
		if got, err := ResolveDataRoot(o); err != nil || got != DefaultDataRoot {
			t.Fatalf("empty override %q: %q %v", empty, got, err)
		}
	}
	// Non-ENOENT stat failures must surface, never fall back.
	fsys.statErr = errors.New("拒绝访问")
	if _, err := ResolveDataRoot(opts); err == nil {
		t.Fatal("stat failure must be reported")
	}
	// Broken sidecar content.
	fsys = &fakeFS{info: FileInfo{IsFile: true, Size: 10}, content: []byte("relative\\path")}
	opts.FileSystem = fsys
	if _, err := ResolveDataRoot(opts); !errors.Is(err, ErrDataRootNotAbsolute) {
		t.Fatalf("relative sidecar: %v", err)
	}
	fsys = &fakeFS{info: FileInfo{IsFile: true, Size: 0}}
	opts.FileSystem = fsys
	if _, err := ResolveDataRoot(opts); !errors.Is(err, ErrDataRootConfigBroken) {
		t.Fatalf("empty sidecar file: %v", err)
	}
	fsys = &fakeFS{info: FileInfo{IsFile: true, Size: DataRootConfigMaxBytes + 1}}
	opts.FileSystem = fsys
	if _, err := ResolveDataRoot(opts); !errors.Is(err, ErrDataRootConfigBroken) {
		t.Fatalf("oversized sidecar: %v", err)
	}
	fsys = &fakeFS{info: FileInfo{IsFile: false, Size: 10}}
	opts.FileSystem = fsys
	if _, err := ResolveDataRoot(opts); !errors.Is(err, ErrDataRootConfigBroken) {
		t.Fatalf("directory instead of file: %v", err)
	}
	// An invalid override is an error, not a silent fallback.
	for _, bad := range []string{`relative`, `C:\Data`, `D:\`, `\\server\share`, `E:\A\..`} {
		o := DataRootOptions{Override: bad, FileSystem: &fakeFS{statErr: os.ErrNotExist}}
		if got, err := ResolveDataRoot(o); err == nil {
			t.Fatalf("invalid override %q resolved to %q", bad, got)
		}
	}
	// Non-Windows platforms never read the sidecar.
	fsys = &fakeFS{statErr: os.ErrNotExist}
	o := DataRootOptions{Packaged: true, Platform: "linux", ExecPath: "/opt/AgentFusion/agentfusion", FileSystem: fsys}
	if got, err := ResolveDataRoot(o); err != nil || got != DefaultDataRoot {
		t.Fatalf("linux: %q %v", got, err)
	}
	if fsys.path != "" {
		t.Fatalf("linux must not stat the sidecar: %q", fsys.path)
	}
}

func TestVerifyDataRoot(t *testing.T) {
	ok := map[string]string{
		`E:\Research data`:  `E:\Research data`,
		`e:/a/b/../c/`:      `e:\a\c`,
		`F:\srv\..\..\data`: `F:\data`,
		`D:\AgentFusion`:    `D:\AgentFusion`,
		`E:\A\B\..\.\C`:     `E:\A\C`,
	}
	for in, want := range ok {
		got, err := VerifyDataRoot(in)
		if err != nil || got != want {
			t.Fatalf("VerifyDataRoot(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{
		``, `   `, `relative`, `C:\Data`, `c:\data`, `E:\`, `E:\A\..`,
		`E:\A\B\..\..\..`, `\\server\share\data`, `E:\a` + "\x00" + `b`,
		"E:\\a\nb", `/home/user/data`,
	} {
		if got, err := VerifyDataRoot(bad); err == nil {
			t.Fatalf("VerifyDataRoot(%q) = %q, want error", bad, got)
		}
	}
}

// Keep a Windows drive path in the sidecar and resolver on every platform.
// Map only the expected sidecar to a real temporary file for POSIX hosts.
type mappedSidecarFS struct {
	OSFileSystem
	logical, physical string
}

func (f mappedSidecarFS) Stat(name string) (FileInfo, error) {
	if name != f.logical {
		return FileInfo{}, errors.New("unexpected sidecar path")
	}
	return f.OSFileSystem.Stat(f.physical)
}

func (f mappedSidecarFS) ReadFile(name string) ([]byte, error) {
	if name != f.logical {
		return nil, errors.New("unexpected sidecar path")
	}
	return f.OSFileSystem.ReadFile(f.physical)
}

func TestResolveDataRootWithRealFilesystem(t *testing.T) {
	t.Run("mapped", func(t *testing.T) { testRealSidecar(t, true) })
	if filepath.Separator == '\\' {
		t.Run("windows", func(t *testing.T) { testRealSidecar(t, false) })
	}
}

func testRealSidecar(t *testing.T, mapped bool) {
	dir := t.TempDir()
	execPath := filepath.Join(dir, "AgentFusion.exe")
	if err := os.WriteFile(execPath, []byte("stub"), 0o600); err != nil {
		t.Fatal(err)
	}
	opts := DataRootOptions{Packaged: true, Platform: "windows", ExecPath: execPath}
	installDir := dir
	sidecar := filepath.Join(dir, DataRootConfigName)
	if mapped {
		installDir = `D:\Program Files\AgentFusion`
		opts.ExecPath = installDir + `\AgentFusion.exe`
		opts.FileSystem = mappedSidecarFS{logical: installDir + `\` + DataRootConfigName, physical: sidecar}
	}

	// No sidecar -> fallback default.
	if got, err := ResolveDataRoot(opts); err != nil || got != DefaultDataRoot {
		t.Fatalf("no sidecar: %q %v", got, err)
	}
	// Write a sidecar whose data root is outside the install dir.
	if err := os.WriteFile(sidecar, encodeUTF16LE(`E:\桌面数据`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := ResolveDataRoot(opts); err != nil || got != `E:\桌面数据` {
		t.Fatalf("sidecar: %q %v", got, err)
	}
	// A sidecar pointing back into the install dir is rejected.
	if err := os.WriteFile(sidecar, []byte(installDir), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveDataRoot(opts); !errors.Is(err, ErrDataRootNested) {
		t.Fatalf("sidecar inside install dir must be rejected as nested: %v", err)
	}
}
