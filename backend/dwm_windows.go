//go:build windows

package backend

import (
	"os"
	"syscall"
	"unsafe"
)

var (
	user32DWM = syscall.NewLazyDLL("user32.dll")
	dwmapiDLL = syscall.NewLazyDLL("dwmapi.dll")

	procEnumWindows              = user32DWM.NewProc("EnumWindows")
	procGetWindowThreadProcessId = user32DWM.NewProc("GetWindowThreadProcessId")
	procIsWindowVisible          = user32DWM.NewProc("IsWindowVisible")
	procGetClassNameW            = user32DWM.NewProc("GetClassNameW")
	procDwmSetWindowAttribute    = dwmapiDLL.NewProc("DwmSetWindowAttribute")
)

const (
	dwmwaWindowCornerPreference = 33 // DWMWA_WINDOW_CORNER_PREFERENCE
	dwmwaBorderColor            = 34 // DWMWA_BORDER_COLOR（Win11）
	dwmwcpRound                 = 2  // DWMWCP_ROUND
	// DWMWA_COLOR_NONE：让 DWM 不画窗口边框。
	// 不关的话，Win11 会给无边框窗口加一条 1px 白色高光，在深色界面上很显眼。
	dwmwaColorNone = 0xFFFFFFFE
)

// applyRoundedCorner 给本进程的主窗口加 Win11 圆角。
//
// Frameless 模式下 Windows 给的是直角窗口，CSS 的 border-radius 只能作用在
// 内容上、窗口本身还是方的。Win11 的 DWM 支持按窗口设置圆角，调一次即可。
// Win10 上这个属性不存在，DwmSetWindowAttribute 会返回失败，直接忽略。
func applyRoundedCorner() {
	pid := uint32(os.Getpid())
	var target uintptr

	cb := syscall.NewCallback(func(hwnd uintptr, _ uintptr) uintptr {
		var wpid uint32
		procGetWindowThreadProcessId.Call(hwnd, uintptr(unsafe.Pointer(&wpid)))
		if wpid != pid {
			return 1
		}
		if v, _, _ := procIsWindowVisible.Call(hwnd); v == 0 {
			return 1
		}
		// 只要 WebView2 宿主那一层顶层窗口，避免选中子窗口
		var buf [256]uint16
		n, _, _ := procGetClassNameW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
		if n == 0 {
			return 1
		}
		name := syscall.UTF16ToString(buf[:n])
		if name == "Chrome_WidgetWin_1" || name == "WailsWindow" {
			target = hwnd
			return 0 // 停止枚举
		}
		return 1
	})
	procEnumWindows.Call(cb, 0)
	if target == 0 {
		return
	}

	pref := int32(dwmwcpRound)
	// 返回值非 0 说明系统不支持（Win10），静默忽略
	procDwmSetWindowAttribute.Call(
		target,
		uintptr(dwmwaWindowCornerPreference),
		uintptr(unsafe.Pointer(&pref)),
		unsafe.Sizeof(pref),
	)

	// 去掉那圈 1px 白边（Win11 才有）
	border := uint32(dwmwaColorNone)
	procDwmSetWindowAttribute.Call(
		target,
		uintptr(dwmwaBorderColor),
		uintptr(unsafe.Pointer(&border)),
		unsafe.Sizeof(border),
	)
}
