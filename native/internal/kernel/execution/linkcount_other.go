//go:build !windows && !linux && !darwin && !freebsd && !netbsd && !openbsd && !dragonfly

package execution

import "os"

func singleLink(_ *os.File, _ os.FileInfo) bool { return false }
