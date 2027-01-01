//go:build windows

package persistence

import "golang.org/x/sys/windows"

func loadLibrary() (uintptr, error) {
	d := windows.NewLazySystemDLL("winsqlite3.dll")
	if err := d.Load(); err != nil {
		return 0, err
	}
	return d.Handle(), nil
}
