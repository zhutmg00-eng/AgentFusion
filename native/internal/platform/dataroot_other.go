//go:build !windows

package platform

// DataRootLock 在非 Windows 平台是空占位：AcquireDataRootLock 返回 ErrUnsupported，
// 调用方据此退化为“不锁数据根”（体验仍由单实例机制负责，数据安全只在 Windows 上由
// OS 排他文件锁保证，见 MYGO_DESKTOP §2.5）。
type DataRootLock struct{}

// AcquireDataRootLock 在非 Windows 平台没有实现，返回 ErrUnsupported。
func AcquireDataRootLock(dataRoot string) (*DataRootLock, error) {
	return nil, ErrUnsupported
}

// Release 在非 Windows 平台同样返回 ErrUnsupported，多次调用结果一致。
func (l *DataRootLock) Release() error { return ErrUnsupported }
