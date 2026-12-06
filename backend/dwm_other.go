//go:build !windows

package backend

// applyRoundedCorner 只在 Windows 上做窗口圆角，其它平台不需要。
func applyRoundedCorner() {}
