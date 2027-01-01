//go:build windows

package external

import "golang.org/x/sys/windows"

func processAlive(pid int) bool {
	h, e := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if e != nil {
		return false
	}
	defer windows.CloseHandle(h)
	n, e := windows.WaitForSingleObject(h, 0)
	return e == nil && n == uint32(windows.WAIT_TIMEOUT)
}
