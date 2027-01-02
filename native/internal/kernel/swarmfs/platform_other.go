//go:build !windows

package swarmfs

import (
	"os"
	"os/exec"
)

func hideWindow(*exec.Cmd) {}

func linkDir(target, link string) error { return os.Symlink(target, link) }
