package backend

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"
)

// 日志颜色（对应 Initialize-GuiPalette / Resolve-GuiColor）
const (
	ColorDefault  = "#E1E1E1"
	ColorGreen    = "#78DC78"
	ColorYellow   = "#F0C85A"
	ColorRed      = "#F06E6E"
	ColorCyan     = "#78C8F0"
	ColorDarkGray = "#969696"
	ColorWhite    = "#FFFFFF"
	ColorAccent   = "#FF7A29"
	ColorPrimary  = "#3884FF"
)

// LogSink 把日志通过 Wails Events 推送到前端（替代 Write-Line / Write-Host / W-* 系列）
type LogSink struct {
	ctx      context.Context
	mu       sync.Mutex
	history  []LogEntry
	maxLines int
}

type LogEntry struct {
	Text  string `json:"text"`
	Color string `json:"color"`
}

func NewLogSink() *LogSink {
	return &LogSink{maxLines: 20000}
}

func (l *LogSink) SetContext(ctx context.Context) {
	l.mu.Lock()
	l.ctx = ctx
	l.mu.Unlock()
}

// Emit 推送一行日志到前端并保存到历史
func (l *LogSink) Emit(text, color string) {
	if color == "" {
		color = ColorDefault
	}
	l.mu.Lock()
	l.history = append(l.history, LogEntry{Text: text, Color: color})
	if len(l.history) > l.maxLines {
		l.history = l.history[len(l.history)-l.maxLines:]
	}
	ctx := l.ctx
	l.mu.Unlock()

	if ctx != nil {
		emit(ctx, "log", LogEntry{Text: text, Color: color})
	}
}

// 对应 W-* 系列函数
func (l *LogSink) Line(t string)        { l.Emit(t, ColorDefault) }
func (l *LogSink) Step(t string)        { l.Emit("\n  >> "+t, ColorYellow) }
func (l *LogSink) Ok(t string)          { l.Emit("     [OK] "+t, ColorGreen) }
func (l *LogSink) Warn(t string)        { l.Emit("     [!!] "+t, ColorYellow) }
func (l *LogSink) Err(t string)         { l.Emit("     [XX] "+t, ColorRed) }
func (l *LogSink) Note(t string)        { l.Emit("          "+t, ColorDarkGray) }
func (l *LogSink) Section(t string) {
	l.Emit("", ColorDefault)
	l.Emit("  "+strings.Repeat("─", 74), ColorDarkGray)
	l.Emit("  "+t, ColorCyan)
	l.Emit("  "+strings.Repeat("─", 74), ColorDarkGray)
}

// Big 对应 W-Big：居中的红色警示框
func (l *LogSink) Big(lines ...string) {
	inner := 66
	bar := "  +" + strings.Repeat("=", inner) + "+"
	l.Emit("", ColorDefault)
	l.Emit(bar, ColorRed)
	for _, line := range lines {
		pad := inner - displayWidth(line)
		if pad < 0 {
			pad = 0
		}
		left := pad / 2
		right := pad - left
		l.Emit("  |"+strings.Repeat(" ", left)+line+strings.Repeat(" ", right)+"|", ColorRed)
	}
	l.Emit(bar, ColorRed)
	l.Emit("", ColorDefault)
}

// Progress 推送进度条更新（替代下载里的 \r 进度显示）
func (l *LogSink) Progress(label string, pct int, detail string) {
	if l.ctx != nil {
		emit(l.ctx, "progress", map[string]interface{}{
			"label":  label,
			"pct":    pct,
			"detail": detail,
		})
	}
}

// History 返回历史日志快照
func (l *LogSink) History() []LogEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]LogEntry, len(l.history))
	copy(out, l.history)
	return out
}

// Clear 清空日志（对应 Clear-GuiLog）
func (l *LogSink) Clear() {
	l.mu.Lock()
	l.history = nil
	l.mu.Unlock()
	if l.ctx != nil {
		emit(l.ctx, "log-clear", nil)
	}
}

// taskNotify 推送任务状态（替代 Set-GuiBusy / Set-GuiChildRunning）
func (l *LogSink) TaskStart(label string) {
	emit(l.ctx, "task:start", map[string]string{"label": label})
}
func (l *LogSink) TaskDone(label string, ok bool) {
	emit(l.ctx, "task:done", map[string]interface{}{"label": label, "ok": ok})
}

// nowStamp 用于日志时间戳
func nowStamp() string {
	return time.Now().Format("20060102_150405")
}

// fmtErr 格式化错误首行（对应 $_.Exception.Message.Split("`n")[0]）
func fmtErr(err error) string {
	if err == nil {
		return ""
	}
	parts := strings.Split(strings.ReplaceAll(err.Error(), "\r\n", "\n"), "\n")
	return fmt.Sprintf("%s", strings.TrimSpace(parts[0]))
}

// ManualHelp winget 自动安装失败时给手动方案。
//
// 主要针对国内网络：Google.PlatformTools 的包从 dl.google.com 拉，
// 基本下不动；Python 从 python.org 拉，慢但一般能通。
func (l *LogSink) ManualHelp(id string) {
	l.Emit("", ColorDefault)
	switch id {
	case "Google.PlatformTools":
		l.Emit("     Google 的 platform-tools 从 dl.google.com 下载，国内经常不通。", ColorYellow)
		l.Note("     手动装（任选一种）：")
		l.Note("       1. 浏览器打开 https://developer.android.google.cn/studio/releases/platform-tools")
		l.Note("       2. 下载 Windows 版 zip，解压到比如 D:\\platform-tools")
		l.Note("       3. 把 D:\\platform-tools 加进系统 PATH（或者解压到工具目录旁边也行）")
		l.Note("       4. 重开本工具，再跑一次环境检查")
		l.Note("     如果已经装过 Android Studio，platform-tools 一般在：")
		l.Note("       %LOCALAPPDATA%\\Android\\Sdk\\platform-tools")
	case "Python.Python.3.12":
		l.Emit("     Python 从 python.org 下载，慢但通常能通；不行就手动装。", ColorYellow)
		l.Note("     1. 打开 https://www.python.org/downloads/windows/")
		l.Note("     2. 下载最新的 3.12 或 3.13（64-bit installer）")
		l.Note("     3. 安装时务必勾选 “Add python.exe to PATH”")
		l.Note("     4. 重开本工具，再跑一次环境检查")
	case "7zip.7zip":
		l.Emit("     7-Zip 自动安装失败（winget 连不上服务器时常见），手动装很快：", ColorYellow)
		l.Note("     1. 浏览器打开 https://www.7-zip.org/download.html")
		l.Note("        或直接下载 64 位安装包：https://www.7-zip.org/a/7z2501-x64.exe")
		l.Note("     2. 双击安装，默认装到 C:\\Program Files\\7-Zip 即可")
		l.Note("     3. 装完重开本工具，再跑一次环境检查")
	default:
		l.Emit("     可以到对应软件的官网手动下载安装，装完重开本工具。", ColorYellow)
	}
	l.Emit("", ColorDefault)
}