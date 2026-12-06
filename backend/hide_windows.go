//go:build windows

package backend

import (
	"os/exec"
	"syscall"
)

// hideWindow 让子进程不弹出控制台窗口。
//
// 本程序用 -H windowsgui 编译，自身没有控制台；但每次 exec.Command 启动的
// 子进程（adb / fastboot / python）默认会分配一个新控制台，在 GUI 程序里就表现
// 为黑框一闪。设备轮询每 3 秒调一次 adb，于是会连续弹窗。
func hideWindow(cmd *exec.Cmd) *exec.Cmd {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
	return cmd
}
