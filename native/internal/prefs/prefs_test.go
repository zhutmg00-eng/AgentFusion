package prefs

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

// writeRaw 把原始字节写进 dir/prefs.json，绕过 Save 的校验（模拟损坏或未来版本文件）。
func writeRaw(t *testing.T, dir, content string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("MkdirAll 失败: %v", err)
	}
	if err := os.WriteFile(Path(dir), []byte(content), 0o600); err != nil {
		t.Fatalf("写入 %s 失败: %v", Path(dir), err)
	}
}

// readRaw 读回 dir/prefs.json 的原始字节。
func readRaw(t *testing.T, dir string) string {
	t.Helper()
	raw, err := os.ReadFile(Path(dir))
	if err != nil {
		t.Fatalf("读取 %s 失败: %v", Path(dir), err)
	}
	return string(raw)
}

// assertNoTempLeftovers 确认目录里没有 Save 留下的临时文件。
func assertNoTempLeftovers(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir 失败: %v", err)
	}
	for _, e := range entries {
		name := e.Name()
		if strings.HasSuffix(name, ".tmp") || strings.HasPrefix(name, "prefs-") && name != FileName && name != BackupName {
			t.Errorf("目录里残留临时文件: %s", name)
		}
	}
}

func TestDefaults(t *testing.T) {
	t.Parallel()

	d := Defaults()
	if d.Version != CurrentVersion {
		t.Errorf("Version = %d，期望 %d", d.Version, CurrentVersion)
	}
	if d.Theme != ThemeSystem {
		t.Errorf("Theme = %q，期望 %q", d.Theme, ThemeSystem)
	}
	if d.Effort != EffortMedium {
		t.Errorf("Effort = %q，期望 %q", d.Effort, EffortMedium)
	}
	if d.LastProjectID != "" || d.LastSessionID != "" {
		t.Errorf("上次项目/会话应为空，得到 %q / %q", d.LastProjectID, d.LastSessionID)
	}
}

func TestLoadMissingFileReturnsDefaults(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	got, warnings, err := Load(dir)
	if err != nil {
		t.Fatalf("文件不存在时不该报错: %v", err)
	}
	if len(warnings) != 0 {
		t.Fatalf("文件不存在时不该有警告: %v", warnings)
	}
	if !reflect.DeepEqual(got, Defaults()) {
		t.Fatalf("期望默认值，得到 %+v", got)
	}
	// 目录本身不存在也算“文件不存在”。
	missingDir := filepath.Join(dir, "nope", "deeper")
	got, warnings, err = Load(missingDir)
	if err != nil || len(warnings) != 0 || !reflect.DeepEqual(got, Defaults()) {
		t.Fatalf("目录不存在时应返回默认值且无错无警告，得到 %+v / %v / %v", got, warnings, err)
	}
}

func TestSaveLoadRoundTrip(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	want := &Preferences{
		Version:       CurrentVersion,
		Theme:         ThemeDark,
		Effort:        EffortHigh,
		LastProjectID: "proj-1",
		LastSessionID: "sess-9",
	}
	if err := Save(dir, want); err != nil {
		t.Fatalf("Save 失败: %v", err)
	}
	got, warnings, err := Load(dir)
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}
	if len(warnings) != 0 {
		t.Fatalf("往返后不该有警告: %v", warnings)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("往返不一致: 期望 %+v，得到 %+v", want, got)
	}
	// 空的上次项目/会话也是合法值。
	empty := &Preferences{Version: CurrentVersion, Theme: ThemeLight, Effort: EffortLow}
	if err := Save(dir, empty); err != nil {
		t.Fatalf("Save（空 ID）失败: %v", err)
	}
	got, warnings, err = Load(dir)
	if err != nil || len(warnings) != 0 || !reflect.DeepEqual(got, empty) {
		t.Fatalf("空 ID 往返失败: %+v / %v / %v", got, warnings, err)
	}
	assertNoTempLeftovers(t, dir)
}

func TestSaveNormalizesZeroVersion(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	if err := Save(dir, &Preferences{Theme: ThemeDark, Effort: EffortLow}); err != nil {
		t.Fatalf("Save（Version 0）失败: %v", err)
	}
	got, warnings, err := Load(dir)
	if err != nil || len(warnings) != 0 {
		t.Fatalf("Load 失败: %+v / %v / %v", got, warnings, err)
	}
	if got.Version != CurrentVersion {
		t.Fatalf("Version = %d，期望被规整为 %d", got.Version, CurrentVersion)
	}
}

func TestSaveFilePermissions(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" {
		t.Skip("Windows 上 Go 的权限位只映射只读属性，0600 无法从 Stat 观察")
	}
	dir := t.TempDir()
	if err := Save(dir, Defaults()); err != nil {
		t.Fatalf("Save 失败: %v", err)
	}
	info, err := os.Stat(Path(dir))
	if err != nil {
		t.Fatalf("Stat 失败: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("权限 = %04o，期望 0600", perm)
	}
}

func TestLoadCorruptLeavesFileUntouched(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	const corrupt = "{ this is not json"
	writeRaw(t, dir, corrupt)

	got, warnings, err := Load(dir)
	if err != nil {
		t.Fatalf("损坏文件不该返回 error（只给警告）: %v", err)
	}
	if len(warnings) == 0 {
		t.Fatal("损坏文件应给出可读警告")
	}
	if !strings.Contains(strings.Join(warnings, " "), "JSON") {
		t.Fatalf("警告没有说明是 JSON 损坏: %v", warnings)
	}
	if !reflect.DeepEqual(got, Defaults()) {
		t.Fatalf("损坏文件应返回默认值，得到 %+v", got)
	}
	if after := readRaw(t, dir); after != corrupt {
		t.Fatalf("Load 改动了损坏文件: %q", after)
	}
}

func TestLoadMissingVersionIsCorrupt(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	const raw = `{"theme":"dark","effort":"high"}`
	writeRaw(t, dir, raw)

	got, warnings, err := Load(dir)
	if err != nil {
		t.Fatalf("不该返回 error: %v", err)
	}
	if len(warnings) == 0 {
		t.Fatal("缺少 version 应给出警告")
	}
	if !reflect.DeepEqual(got, Defaults()) {
		t.Fatalf("缺少 version 时应使用默认值，得到 %+v", got)
	}
	if after := readRaw(t, dir); after != raw {
		t.Fatalf("Load 改动了文件: %q", after)
	}
}

func TestLoadInvalidFieldsFallBackPerField(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	const raw = `{"version":1,"theme":"neon","effort":"turbo","lastProjectId":"proj-7","lastSessionId":"sess-3"}`
	writeRaw(t, dir, raw)

	got, warnings, err := Load(dir)
	if err != nil {
		t.Fatalf("不该返回 error: %v", err)
	}
	if len(warnings) != 2 {
		t.Fatalf("期望 2 条字段警告（theme 与 effort），得到 %v", warnings)
	}
	if got.Theme != ThemeSystem {
		t.Errorf("非法 theme 应回落到 %q，得到 %q", ThemeSystem, got.Theme)
	}
	if got.Effort != EffortMedium {
		t.Errorf("非法 effort 应回落到 %q，得到 %q", EffortMedium, got.Effort)
	}
	if got.LastProjectID != "proj-7" || got.LastSessionID != "sess-3" {
		t.Errorf("合法字段应保留，得到 %+v", got)
	}
	if got.Version != CurrentVersion {
		t.Errorf("Version = %d，期望 %d", got.Version, CurrentVersion)
	}
	if after := readRaw(t, dir); after != raw {
		t.Fatalf("Load 改动了文件: %q", after)
	}
}

func TestLoadIgnoresUnknownFields(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeRaw(t, dir, `{"version":1,"theme":"dark","effort":"low","windowBounds":{"w":1320},"future":true}`)

	got, warnings, err := Load(dir)
	if err != nil {
		t.Fatalf("不该返回 error: %v", err)
	}
	if len(warnings) != 0 {
		t.Fatalf("未知字段应被忽略，得到警告: %v", warnings)
	}
	if got.Theme != ThemeDark || got.Effort != EffortLow {
		t.Fatalf("已知字段没读对: %+v", got)
	}
}

func TestFutureVersionLoadWarnsAndSaveRefuses(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	const raw = `{"version":99,"theme":"dark","effort":"high","lastProjectId":"p","lastSessionId":"s"}`
	writeRaw(t, dir, raw)

	got, warnings, err := Load(dir)
	if err != nil {
		t.Fatalf("未来版本不该返回 error（只给警告）: %v", err)
	}
	if len(warnings) == 0 || !strings.Contains(strings.Join(warnings, " "), "99") {
		t.Fatalf("未来版本应给出含版本号的警告: %v", warnings)
	}
	if !reflect.DeepEqual(got, Defaults()) {
		t.Fatalf("未来版本应返回默认值，得到 %+v", got)
	}

	// Load 返回的默认值（Version=1）不能覆盖未来版本文件。
	if err := Save(dir, got); !errors.Is(err, ErrFutureVersion) {
		t.Fatalf("Save 应拒绝覆盖未来版本文件，得到: %v", err)
	}
	if after := readRaw(t, dir); after != raw {
		t.Fatalf("Save 覆盖了未来版本文件: %q", after)
	}
	if _, statErr := os.Stat(BackupPath(dir)); statErr == nil {
		t.Fatal("未来版本文件不该被当作损坏文件备份走")
	}
	assertNoTempLeftovers(t, dir)
}

func TestSaveRejectsFutureVersionStruct(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	err := Save(dir, &Preferences{Version: CurrentVersion + 1, Theme: ThemeDark, Effort: EffortLow})
	if !errors.Is(err, ErrFutureVersion) {
		t.Fatalf("Save 应拒绝未来版本，得到: %v", err)
	}
	if _, statErr := os.Stat(Path(dir)); !os.IsNotExist(statErr) {
		t.Fatalf("被拒绝的 Save 不该留下文件: %v", statErr)
	}
}

func TestSaveRejectsInvalidFields(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		p    *Preferences
	}{
		{name: "theme 非法", p: &Preferences{Theme: "neon", Effort: EffortMedium}},
		{name: "theme 空", p: &Preferences{Theme: "", Effort: EffortMedium}},
		{name: "effort 非法", p: &Preferences{Theme: ThemeDark, Effort: "turbo"}},
		{name: "effort 空", p: &Preferences{Theme: ThemeDark, Effort: ""}},
		{name: "版本为负", p: &Preferences{Version: -1, Theme: ThemeDark, Effort: EffortHigh}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			err := Save(dir, tc.p)
			if err == nil {
				t.Fatal("非法字段应被 Save 拒绝")
			}
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("错误没有包装 ErrInvalid: %v", err)
			}
			if _, statErr := os.Stat(Path(dir)); !os.IsNotExist(statErr) {
				t.Fatalf("被拒绝的 Save 不该留下文件: %v", statErr)
			}
			assertNoTempLeftovers(t, dir)
		})
	}
}

func TestSaveRejectsNilAndEmptyDir(t *testing.T) {
	t.Parallel()

	if err := Save(t.TempDir(), nil); err == nil {
		t.Fatal("nil 偏好应被拒绝")
	}
	if err := Save("", Defaults()); err == nil {
		t.Fatal("空目录应被拒绝")
	}
	if _, _, err := Load(""); err == nil {
		t.Fatal("Load 空目录应报错")
	}
}

func TestSaveBacksUpCorruptFile(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	const corrupt = "\x00\x01 not json at all"
	writeRaw(t, dir, corrupt)

	want := &Preferences{Version: CurrentVersion, Theme: ThemeLight, Effort: EffortHigh, LastProjectID: "proj-2"}
	if err := Save(dir, want); err != nil {
		t.Fatalf("Save 失败: %v", err)
	}
	backup, err := os.ReadFile(BackupPath(dir))
	if err != nil {
		t.Fatalf("没有生成备份 %s: %v", BackupPath(dir), err)
	}
	if string(backup) != corrupt {
		t.Fatalf("备份内容不对: %q", string(backup))
	}
	got, warnings, err := Load(dir)
	if err != nil || len(warnings) != 0 {
		t.Fatalf("覆盖后应能干净读出: %+v / %v / %v", got, warnings, err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("覆盖后内容不对: %+v", got)
	}
	assertNoTempLeftovers(t, dir)
}

func TestSaveBacksUpInvalidFieldFile(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	const bad = `{"version":1,"theme":"neon","effort":"medium"}`
	writeRaw(t, dir, bad)

	if err := Save(dir, Defaults()); err != nil {
		t.Fatalf("Save 失败: %v", err)
	}
	backup, err := os.ReadFile(BackupPath(dir))
	if err != nil {
		t.Fatalf("字段非法的旧文件也应先备份: %v", err)
	}
	if string(backup) != bad {
		t.Fatalf("备份内容不对: %q", string(backup))
	}
}

func TestSaveOverwritesHealthyFileWithoutBackup(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	first := &Preferences{Version: CurrentVersion, Theme: ThemeDark, Effort: EffortLow, LastProjectID: "p1"}
	if err := Save(dir, first); err != nil {
		t.Fatalf("第一次 Save 失败: %v", err)
	}
	second := &Preferences{Version: CurrentVersion, Theme: ThemeLight, Effort: EffortHigh, LastProjectID: "p2"}
	if err := Save(dir, second); err != nil {
		t.Fatalf("第二次 Save 失败: %v", err)
	}
	if _, err := os.Stat(BackupPath(dir)); err == nil {
		t.Fatal("健康的偏好文件不该被备份成 prefs.corrupt.json")
	}
	got, warnings, err := Load(dir)
	if err != nil || len(warnings) != 0 {
		t.Fatalf("Load 失败: %+v / %v / %v", got, warnings, err)
	}
	if !reflect.DeepEqual(got, second) {
		t.Fatalf("内容不对: %+v", got)
	}
	assertNoTempLeftovers(t, dir)
}

func TestSaveCreatesDirectory(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "appdata", "prefs")
	if err := Save(dir, Defaults()); err != nil {
		t.Fatalf("Save 应创建目录: %v", err)
	}
	if _, err := os.Stat(Path(dir)); err != nil {
		t.Fatalf("偏好文件不存在: %v", err)
	}
	assertNoTempLeftovers(t, dir)
}

// TestSaveCleansTempOnFailure 让 rename 失败（目标位置是个目录），确认临时文件被清理。
func TestSaveCleansTempOnFailure(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	// 把目标路径占成目录，rename 到它必然失败（Linux/Windows 都成立）。
	if err := os.Mkdir(Path(dir), 0o755); err != nil {
		t.Fatalf("创建占位目录失败: %v", err)
	}
	if err := Save(dir, Defaults()); err == nil {
		t.Fatal("目标是目录时 Save 应失败")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir 失败: %v", err)
	}
	for _, e := range entries {
		if e.Name() != FileName {
			t.Errorf("Save 失败后残留了临时文件: %s", e.Name())
		}
	}
}
