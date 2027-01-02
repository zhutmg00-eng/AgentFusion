//go:build windows

package swarmfs

import (
	"os/exec"
	"syscall"
)

func hideWindow(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true} }

// linkDir creates a directory junction (no administrator rights needed).
func linkDir(target, link string) error {
	cmd := exec.Command("cmd", "/c", "mklink", "/J", link, target)
	hideWindow(cmd)
	return cmd.Run()
}
