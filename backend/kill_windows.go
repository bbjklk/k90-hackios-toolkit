//go:build windows

package backend

import (
	"os"
	"os/exec"
	"strconv"
	"sync"
)

// killTree 杀掉一个进程及其整棵子进程树（仅 Windows）。
//
// 为什么不能只调 os.Process.Kill()：
// assemble.py 会派生子进程（aea.py 解密、mkcam 提固件等）。只 Kill 父进程，
// 子进程会继续跑并占着文件句柄 —— 用户以为中止了，实际解密还在进行，
// 甚至会在后续步骤里读到正在被写的半成品文件。
//
// Windows 上最直接的进程树终止方式是 taskkill /T /F。
func killTree(p *os.Process) {
	if p == nil {
		return
	}
	pid := strconv.Itoa(p.Pid)

	// /T 连子孙进程，/F 强杀。隐藏窗口避免闪黑框。
	cmd := hideWindow(exec.Command("taskkill", "/T", "/F", "/PID", pid))
	_ = cmd.Run()

	// taskkill 失败时（已退出、或权限不足）至少把父进程收掉
	_ = p.Kill()
}

// killTreeByPID 在只知道 PID 时杀进程树（用于已经 Wait 过的进程）
func killTreeByPID(pid int) {
	if pid <= 0 {
		return
	}
	cmd := hideWindow(exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(pid)))
	_ = cmd.Run()
}

// jobGuard 预留：后续若要更严格地绑定进程树，可在这里改成 Job Object。
// 目前 taskkill /T 已覆盖 assemble.py -> aea.py 这类两层派生。
var jobMu sync.Mutex
