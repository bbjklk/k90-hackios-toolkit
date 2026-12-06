//go:build !windows

package backend

import "os/exec"

// hideWindow 在非 Windows 平台上没有需要处理的窗口问题。
func hideWindow(cmd *exec.Cmd) *exec.Cmd {
	return cmd
}
