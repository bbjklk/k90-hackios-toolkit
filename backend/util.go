package backend

import (
	"io"
	"regexp"
	"strings"
	"unicode"
)

// copySafe 是 io.Copy 的包装，保持接口一致便于后续加日志
func copySafe(dst io.Writer, src io.Reader) (int64, error) {
	return io.Copy(dst, src)
}

// displayWidth 计算字符串显示宽度（对应 Get-DisplayWidth）
// 全角/CJK 字符占 2 列，其余占 1 列
func displayWidth(s string) int {
	w := 0
	for _, r := range s {
		if isWide(r) {
			w += 2
		} else {
			w += 1
		}
	}
	return w
}

// isWide 判断是否为宽字符（对应 Get-DisplayWidth 的码点区间判断）
func isWide(r rune) bool {
	return (r >= 0x1100 && r <= 0x115F) ||
		(r >= 0x2E80 && r <= 0xA4CF) ||
		(r >= 0xAC00 && r <= 0xD7A3) ||
		(r >= 0xF900 && r <= 0xFAFF) ||
		(r >= 0xFE30 && r <= 0xFE4F) ||
		(r >= 0xFF00 && r <= 0xFF60) ||
		(r >= 0xFFE0 && r <= 0xFFE6)
}

// formatPad 按显示宽度右填充空格（对应 Format-Pad）
func formatPad(s string, width int) string {
	pad := width - displayWidth(s)
	if pad < 0 {
		pad = 0
	}
	return s + strings.Repeat(" ", pad)
}

var ansiRe = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)

// stripAnsi 去掉 ANSI 转义序列
func stripAnsi(s string) string {
	return ansiRe.ReplaceAllString(s, "")
}

// cleanOutput 清理设备输出的 CR 与空白（对应 .Trim() -replace "`r"）
func cleanOutput(s string) string {
	s = stripAnsi(s)
	s = strings.ReplaceAll(s, "\r", "")
	return strings.TrimSpace(s)
}

// hasAll 检查字符串包含全部子串（大小写敏感，对应 -cne / -match 的精确场景）
func containsAll(s string, subs ...string) bool {
	for _, sub := range subs {
		if !strings.Contains(s, sub) {
			return false
		}
	}
	return true
}

// trimToken 安全裁剪 token，去掉首尾空白
func trimToken(s string) string {
	return strings.TrimFunc(s, unicode.IsSpace)
}
