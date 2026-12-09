//go:build !windows

package backend

import "os"

// killTree 非 Windows 平台直接杀进程。
// Linux/macOS 上子进程通常在父进程退出后跟着结束，或由调用方另行处理。
func killTree(p *os.Process) {
	if p == nil {
		return
	}
	_ = p.Kill()
}

// killTreeByPID 非 Windows 平台没有通用做法，no-op。
func killTreeByPID(pid int) {
}
