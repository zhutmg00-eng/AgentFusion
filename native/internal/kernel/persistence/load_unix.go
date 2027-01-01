//go:build linux || darwin

package persistence

import (
	"github.com/ebitengine/purego"
	"runtime"
)

func loadLibrary() (uintptr, error) {
	n := "libsqlite3.so.0"
	if runtime.GOOS == "darwin" {
		n = "/usr/lib/libsqlite3.dylib"
	}
	return purego.Dlopen(n, purego.RTLD_NOW|purego.RTLD_LOCAL)
}
