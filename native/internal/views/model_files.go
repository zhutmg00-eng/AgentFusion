// 视图模型 · 文件与上下文占用。

package views

import ()

// FileRole 区分输入资料与交付物。检查器分两组列出，不混在一起。
type FileRole int

const (
	// FileInput 是输入资料。
	FileInput FileRole = iota
	// FileDeliverable 是交付物。
	FileDeliverable
)

// FileStatus 让「文件已移除」「损坏文件」与正常文件区分开。
type FileStatus int

const (
	// FileReady 是可预览的正常文件。
	FileReady FileStatus = iota
	// FileMissing 是文件已移除。
	FileMissing
	// FileBroken 是损坏文件。
	FileBroken
)

// Label 是给用户看的文件状态文字；FileReady 没有额外提示。
func (s FileStatus) Label() string {
	switch s {
	case FileMissing:
		return "已移除"
	case FileBroken:
		return "文件损坏"
	default:
		return ""
	}
}

// FileItem 是检查器列出的一个文件。
type FileItem struct {
	ID        string
	Name      string
	UpdatedAt string
	Role      FileRole
	Size      int64
	Status    FileStatus
}

// SizeLabel 是文件大小标签，未知大小返回空串（不显示成 0 B）。
func (f FileItem) SizeLabel() string {
	if f.Size <= 0 {
		return ""
	}
	switch {
	case f.Size < 1024:
		return itoa(int(f.Size)) + " B"
	case f.Size < 1024*1024:
		return itoa(int(f.Size/1024)) + " KB"
	default:
		return itoa(int(f.Size/(1024*1024))) + " MB"
	}
}

// ContextUsage 是上下文水位与用量。HasData 为假时不显示数字：
// 「尚无数据不显示为 0」（MYGO_SCREENS §2）。
type ContextUsage struct {
	HasData   bool
	Used      int // 已用 tokens
	Limit     int // 上下文上限
	Main      int // 主代理用量
	Sub       int // 子代理用量
	Compacted bool
}

// Percent 返回上下文占用的整数百分比；没有数据或上限未知时返回 -1。
func (u ContextUsage) Percent() int {
	if !u.HasData || u.Limit <= 0 {
		return -1
	}
	p := u.Used * 100 / u.Limit
	if p < 0 {
		p = 0
	}
	if p > 100 {
		p = 100
	}
	return p
}
