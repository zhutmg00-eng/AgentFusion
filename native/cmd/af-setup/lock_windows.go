package main

import (
	"errors"
	"golang.org/x/sys/windows"
	"strings"
)

// Lifetime follows the last handle even if the owner is force-terminated.
func setupLock(dir string) (func(), error) {
	name, _ := windows.UTF16PtrFromString("Global\\AgentFusion-Go-setup-" + digest([]byte(strings.ToLower(dir))))
	h, e := windows.CreateMutex(nil, false, name)
	if e != nil {
		if h != 0 {
			_ = windows.CloseHandle(h)
		}
		return nil, errors.New("同一目录已有安装或恢复操作")
	}
	return func() { _ = windows.CloseHandle(h) }, nil
}
