// Package prefs 读写 AgentFusion 的版本化 JSON 偏好文件 `<dir>/prefs.json`
// （MYGO_DESKTOP §3「凭据与升级」：主题与窗口布局写入独立版本化偏好文件）。
//
// 这里只放可重建的界面偏好：主题、思考强度、上次打开的项目与会话。凭据、令牌、业务
// 数据一概不进这个文件（凭据走 DPAPI，业务库仍由 Node 独占，DEV_CONVENTIONS §2.2）。
//
// 读写语义：
//   - 文件不存在 → 默认值，无错无警告。
//   - JSON 损坏 / 缺 version / 字段值非法 → 默认值（非法字段逐项回落默认）+ 可读警告，
//     **不修改磁盘上的原文件**；下次 Save 会先把原文件备份成 prefs.corrupt.json 再写。
//   - version > CurrentVersion（更新的 AgentFusion 写的）→ 默认值 + 警告，Save 拒绝
//     覆盖（返回 ErrFutureVersion），避免把新版本写下的偏好降级丢失。
//   - Save 先校验字段、再原子替换（同目录临时文件 + rename，Windows 共享冲突小退避重试），
//     失败清理临时文件，权限 0600。
//
// 未知的额外字段被忽略（便于同一 version 内向前加字段）；这里不解释它们的语义。
package prefs

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	// CurrentVersion 是当前写出的 schema 版本。
	CurrentVersion = 1
	// FileName 是偏好文件名，位于调用方给出的目录下。
	FileName = "prefs.json"
	// BackupName 是读不懂的偏好文件在 Save 前的备份名（同目录）。
	BackupName = "prefs.corrupt.json"

	// ThemeSystem 跟随系统明暗（默认）。
	ThemeSystem = "system"
	// ThemeLight 固定明色。
	ThemeLight = "light"
	// ThemeDark 固定暗色。
	ThemeDark = "dark"

	// EffortLow 是本轮思考强度低。
	EffortLow = "low"
	// EffortMedium 是中（默认）。
	EffortMedium = "medium"
	// EffortHigh 是高。
	EffortHigh = "high"
)

// 默认值。主题跟随系统；思考强度取中档，与 internal/views 的默认
// （views.EffortMedium）一致。
const (
	defaultTheme  = ThemeSystem
	defaultEffort = EffortMedium
)

// 哨兵错误。调用方用 errors.Is 判定。
var (
	// ErrFutureVersion 表示偏好文件（磁盘上的或待保存的）版本高于 CurrentVersion。
	// 未来版本的偏好文件永远不被覆盖。
	ErrFutureVersion = errors.New("prefs: 偏好版本高于当前支持的版本")
	// ErrInvalid 表示待保存的字段值不在合法取值内。
	ErrInvalid = errors.New("prefs: 偏好字段值非法")
)

// Preferences 是 prefs.json 的内容。
//
// 字段合法值：
//   - Version：CurrentVersion（1）。构造时留 0 表示“用 CurrentVersion 写”。
//   - Theme：ThemeSystem / ThemeLight / ThemeDark。
//   - Effort：EffortLow / EffortMedium / EffortHigh，与 internal/views 的
//     EffortLow/EffortMedium/EffortHigh 三档一一对应。prefs 只存字符串，不 import 视图包
//     （依赖方向见 DEV_CONVENTIONS §2.2）。
//   - LastProjectID / LastSessionID：任意字符串，空串表示“没有上次”。
type Preferences struct {
	Version       int    `json:"version"`
	Theme         string `json:"theme"`
	Effort        string `json:"effort"`
	LastProjectID string `json:"lastProjectId"`
	LastSessionID string `json:"lastSessionId"`
}

// Defaults 返回全默认的偏好（版本、主题、思考强度都取默认值，上次项目与会话为空）。
func Defaults() *Preferences {
	return &Preferences{
		Version: CurrentVersion,
		Theme:   defaultTheme,
		Effort:  defaultEffort,
	}
}

// Path 返回 dir 下偏好文件的路径。
func Path(dir string) string { return filepath.Join(dir, FileName) }

// BackupPath 返回 dir 下损坏偏好文件备份的路径。
func BackupPath(dir string) string { return filepath.Join(dir, BackupName) }

// Load 读取 dir 下的偏好文件。
//
// 返回的 error 只用于“读不了文件”（目录为空、权限、IO 错误，且此时同时返回默认值）；
// 文件内容层面的问题（JSON 损坏、缺 version、字段值非法、未来版本）不报错，而是返回
// 默认值/逐项回落后的偏好 + 可读警告，磁盘上的文件保持原样。文件不存在时返回默认值，
// 无警告无错误。
func Load(dir string) (*Preferences, []string, error) {
	if strings.TrimSpace(dir) == "" {
		return Defaults(), nil, errors.New("prefs: 目录为空")
	}
	raw, err := os.ReadFile(Path(dir))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Defaults(), nil, nil
		}
		return Defaults(), nil, fmt.Errorf("prefs: 读取 %s 失败: %w", Path(dir), err)
	}
	a := analyze(raw)
	return a.prefs, a.warnings, nil
}

// Save 把 p 原子地写入 dir 下的偏好文件。
//
// p 为 nil、目录为空、字段值非法（Theme/Effort 不在合法取值内）或版本高于
// CurrentVersion 时返回错误且不动磁盘。磁盘上已有的偏好文件如果版本更高，Save 直接
// 拒绝（ErrFutureVersion），绝不覆盖；如果读不懂（JSON 损坏 / 缺 version / 字段值非法），
// 先把原文件备份成 prefs.corrupt.json 再写新内容。
func Save(dir string, p *Preferences) error {
	if strings.TrimSpace(dir) == "" {
		return errors.New("prefs: 目录为空")
	}
	if p == nil {
		return errors.New("prefs: 偏好为空")
	}
	out := *p
	if out.Version == 0 {
		out.Version = CurrentVersion
	}
	if err := validate(&out); err != nil {
		return err
	}
	exists, corrupt, future, err := inspectDisk(dir)
	if err != nil {
		return err
	}
	if exists && future {
		return fmt.Errorf("%w: 磁盘上的 %s 由更新的版本写入，拒绝覆盖", ErrFutureVersion, Path(dir))
	}
	if exists && corrupt {
		if err := renameWithRetry(Path(dir), BackupPath(dir)); err != nil {
			return fmt.Errorf("prefs: 备份损坏的偏好文件失败: %w", err)
		}
	}
	payload, err := json.MarshalIndent(&out, "", "  ")
	if err != nil {
		return fmt.Errorf("prefs: 序列化偏好失败: %w", err)
	}
	payload = append(payload, '\n')
	if err := writeAtomic(dir, payload); err != nil {
		return err
	}
	return nil
}

// validate 校验待写出的字段合法值。Version 必须已被规整为具体值。
func validate(p *Preferences) error {
	if p.Version > CurrentVersion {
		return fmt.Errorf("%w: %d > %d", ErrFutureVersion, p.Version, CurrentVersion)
	}
	if p.Version < CurrentVersion {
		return fmt.Errorf("%w: version 必须为 %d，得到 %d", ErrInvalid, CurrentVersion, p.Version)
	}
	if !validTheme(p.Theme) {
		return fmt.Errorf("%w: theme %q 不是 %s/%s/%s 之一", ErrInvalid, p.Theme, ThemeSystem, ThemeLight, ThemeDark)
	}
	if !validEffort(p.Effort) {
		return fmt.Errorf("%w: effort %q 不是 %s/%s/%s 之一", ErrInvalid, p.Effort, EffortLow, EffortMedium, EffortHigh)
	}
	return nil
}

func validTheme(v string) bool {
	return v == ThemeSystem || v == ThemeLight || v == ThemeDark
}

func validEffort(v string) bool {
	return v == EffortLow || v == EffortMedium || v == EffortHigh
}

// analysis 是一次文件内容判定的结果。
type analysis struct {
	prefs    *Preferences
	warnings []string
	future   bool // 文件版本高于 CurrentVersion
	corrupt  bool // 读不懂当前 schema：JSON 损坏 / 缺 version / 字段值非法
}

// analyze 解析磁盘上的偏好文件内容。它永不修改磁盘，也永不 panic。
func analyze(raw []byte) analysis {
	var parsed Preferences
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return analysis{
			prefs:    Defaults(),
			warnings: []string{fmt.Sprintf("偏好文件不是合法的 JSON（%v），已使用默认值；原文件未改动", err)},
			corrupt:  true,
		}
	}
	switch {
	case parsed.Version > CurrentVersion:
		return analysis{
			prefs: Defaults(),
			warnings: []string{fmt.Sprintf(
				"偏好文件版本 %d 高于当前支持的 %d（可能来自更新的 AgentFusion），已使用默认值；保存时会拒绝覆盖",
				parsed.Version, CurrentVersion,
			)},
			future: true,
		}
	case parsed.Version < 1:
		return analysis{
			prefs: Defaults(),
			warnings: []string{fmt.Sprintf(
				"偏好文件缺少有效的 version（读到 %d），已使用默认值；原文件未改动", parsed.Version,
			)},
			corrupt: true,
		}
	}
	// 版本 1：逐字段校验，非法字段回落默认值并留下警告，其余字段保留。
	out := *Defaults()
	var warnings []string
	out.LastProjectID = parsed.LastProjectID
	out.LastSessionID = parsed.LastSessionID
	if validTheme(parsed.Theme) {
		out.Theme = parsed.Theme
	} else {
		warnings = append(warnings, fmt.Sprintf(
			"偏好文件的 theme %q 不是 %s/%s/%s 之一，已使用 %q",
			parsed.Theme, ThemeSystem, ThemeLight, ThemeDark, defaultTheme,
		))
	}
	if validEffort(parsed.Effort) {
		out.Effort = parsed.Effort
	} else {
		warnings = append(warnings, fmt.Sprintf(
			"偏好文件的 effort %q 不是 %s/%s/%s 之一，已使用 %q",
			parsed.Effort, EffortLow, EffortMedium, EffortHigh, defaultEffort,
		))
	}
	return analysis{
		prefs:    &out,
		warnings: warnings,
		corrupt:  len(warnings) > 0,
	}
}

// inspectDisk 判定磁盘上已有偏好文件的状态，供 Save 决定“拒绝覆盖 / 先备份 / 直接覆盖”。
func inspectDisk(dir string) (exists, corrupt, future bool, err error) {
	raw, readErr := os.ReadFile(Path(dir))
	if readErr != nil {
		if errors.Is(readErr, os.ErrNotExist) {
			return false, false, false, nil
		}
		return false, false, false, fmt.Errorf("prefs: 读取 %s 失败: %w", Path(dir), readErr)
	}
	a := analyze(raw)
	return true, a.corrupt, a.future, nil
}

// writeAtomic 用同目录临时文件 + rename 原子替换偏好文件。
//
// 临时文件由 os.CreateTemp 以 0600 创建，写完 Sync 再 Chmod 0600 后 rename；任何一步
// 失败都会关闭并删除临时文件，目录里不留残骸。rename 在 Windows 上遇到共享冲突
// （杀毒/索引器/另一个读者短时间打开着目标）会小退避重试若干次。
func writeAtomic(dir string, payload []byte) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("prefs: 创建目录 %s 失败: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, "prefs-*.json.tmp")
	if err != nil {
		return fmt.Errorf("prefs: 创建临时文件失败: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(payload); err != nil {
		return fmt.Errorf("prefs: 写入临时文件失败: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		return fmt.Errorf("prefs: 刷写临时文件失败: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("prefs: 关闭临时文件失败: %w", err)
	}
	if err := os.Chmod(tmpName, 0o600); err != nil {
		return fmt.Errorf("prefs: 设置临时文件权限失败: %w", err)
	}
	if err := renameWithRetry(tmpName, Path(dir)); err != nil {
		return fmt.Errorf("prefs: 替换 %s 失败: %w", Path(dir), err)
	}
	cleanup = false
	return nil
}

// renameAttempts 是 rename 遇到 Windows 共享冲突时的重试次数与初始退避。
const (
	renameAttempts = 6
	renameBackoff  = 5 * time.Millisecond
)

// renameWithRetry 执行 rename，只在可重试的共享冲突上小步退避重试。
func renameWithRetry(from, to string) error {
	backoff := renameBackoff
	var err error
	for attempt := 0; attempt < renameAttempts; attempt++ {
		if err = os.Rename(from, to); err == nil {
			return nil
		}
		if !retryableRenameError(err) {
			return err
		}
		if attempt == renameAttempts-1 {
			break
		}
		time.Sleep(backoff)
		backoff *= 2
	}
	return err
}
