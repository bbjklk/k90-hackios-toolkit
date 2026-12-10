package backend

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	wruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

// App 是 Wails 绑定的主对象，所有前端可调用方法都挂在它上面。
type App struct {
	ctx  context.Context
	cfg  *Config
	log  *LogSink
	gate *GateManager

	// Frameless 由 main.go 按窗口选项同步设置：前端据此决定是否自绘红绿灯。
	Frameless bool

	busyMu  sync.Mutex
	busy    bool
	cancel  context.CancelFunc // 中止当前任务
	aborted bool               // 用户点了中止

	// 轮询节流：没有 adb 设备时才看 fastboot，且至少隔 12 秒
	lastFastbootPoll  time.Time
	lastFastbootState string

	// 多设备保护：选定序列号后所有 adb / fastboot 统一带 -s
	serialMu      sync.Mutex
	serial        string
	serialChecked bool

	// 正在跑的外部进程，AbortTask 时真杀掉（等价 PS1 的 taskkill /T）
	procMu sync.Mutex
	procs  []*os.Process

	// 设备状态缓存：轮询 3 秒一次，但 getDeviceState 要跑十几次 adb，
	// 2 秒内的重复调用直接复用；写操作前用 invalidateDeviceState() 作废。
	stateMu    sync.Mutex
	stateCache DeviceState
	stateAt    time.Time
	stateValid bool

	// 进度：部署流程走到第几步 / 共几步
	progressMu    sync.Mutex
	progressIdx   int
	progressTotal int
	progressStage string

	// 部署断点：非 nil 时 runNode 会记录进度、跳过已完成节点
	deployState *DeployState
}

func NewApp() *App {
	exe, _ := os.Executable()
	workDir := ""
	// 命令行开关（对应 PS1 的 -SkipDownload / -BackupFull / -DryRun）
	var skipDownload, backupFull, dryRun bool
	var varGiB int
	for i, arg := range os.Args {
		switch arg {
		case "--workdir":
			if i+1 < len(os.Args) {
				workDir = os.Args[i+1]
			}
		case "--var-gib":
			// 数据盘容量（GiB）。不指定就在「完整部署」里问一次，默认推荐 32。
			if i+1 < len(os.Args) {
				if v, e := strconv.Atoi(os.Args[i+1]); e == nil && v >= 16 && v <= 1000 {
					varGiB = v
				}
			}
		case "--skip-download":
			skipDownload = true
		case "--backup-full":
			backupFull = true
		case "--dry-run":
			dryRun = true
		}
	}
	if workDir == "" {
		workDir = exeDir(exe)
	}
	cfg, err := NewConfig(workDir)
	if err != nil {
		// 极端情况下退回 exe 目录，保证应用仍能起来
		cfg = &Config{WorkDir: workDir, RelDir: workDir, Carve: DefaultCarve, Release: KnownReleases[LatestReleaseVer], ToolBuild: "unknown"}
	}
	cfg.SkipDownload = skipDownload
	cfg.BackupFull = backupFull
	cfg.DryRun = dryRun
	cfg.VarGiBOverride = varGiB
	return &App{
		cfg:  cfg,
		log:  NewLogSink(),
		gate: NewGateManager(),
	}
}

func exeDir(exe string) string {
	if exe == "" {
		wd, _ := os.Getwd()
		return wd
	}
	return filepathDir(exe)
}

func filepathDir(p string) string {
	for i := len(p) - 1; i >= 0; i-- {
		if p[i] == '/' || p[i] == '\\' {
			return p[:i]
		}
	}
	return "."
}

// OnStartup / OnShutdown 是 Wails 生命周期回调
func (a *App) OnStartup(ctx context.Context) {
	a.ctx = ctx
	a.log.SetContext(ctx)
	a.gate.SetContext(ctx)
	// 等窗口真正建好再调 DWM 加圆角：Frameless 模式下 Windows 给的是直角窗口，
	// CSS 的 border-radius 只能裁内容、裁不到窗口本身。Win10 不支持，静默忽略。
	go func() {
		time.Sleep(800 * time.Millisecond)
		applyRoundedCorner()
	}()
	// 启动横幅
	a.log.Emit("  REDMI K90 · HACKIOS DUAL-BOOT TOOLKIT  ("+a.cfg.ToolVerFull()+")", ColorCyan)
	a.log.Emit("  Go + Wails 桌面版 · 工作目录："+a.cfg.WorkDir, ColorDarkGray)
	for _, line := range WhatNew {
		a.log.Emit("    · "+line, ColorDarkGray)
	}
	a.log.Emit("", ColorDefault)
	if a.cfg.NewerUpstream != "" {
		a.log.Emit("  [!] 上游已发布 "+a.cfg.NewerUpstream+"，本工具适配到 "+a.cfg.Release.Ver+"，不会自动跟随。", ColorYellow)
		a.log.Note("     新版可能改了脚本参数，等适配版发布后再升级。")
	}
	if a.cfg.DryRun {
		a.log.Emit("  [DryRun] 已开启：下载镜像时只打印不落盘。", ColorYellow)
	}
	if a.cfg.SkipDownload {
		a.log.Emit("  [SkipDownload] 已开启：跳过 release 下载，直接用工作目录里的包。", ColorYellow)
	}
	if a.cfg.BackupFull {
		a.log.Emit("  [BackupFull] 已开启：备份将枚举所有 ≤2 GiB 的具名分区（约 138 个）。", ColorYellow)
	}
	if a.cfg.VarGiBOverride > 0 {
		a.log.Emit(fmt.Sprintf("  [VarGiB] 数据盘固定为 %d GiB（跳过部署时的询问）。", a.cfg.VarGiBOverride), ColorYellow)
	}
	// 启动时轻量探一下环境（不装东西、不起 adb server），缺了直接提示
	if hint := a.quickEnvHint(); hint != "" {
		a.log.Emit("  "+hint, ColorYellow)
		a.log.Note("点「一键部署环境（自动补齐）」可以自动装齐。")
		a.log.Emit("", ColorDefault)
	}
	a.log.Emit("  提示：刷写类操作会停在输入框等待确认，写操作不可中途拔出。", ColorYellow)
}

func (a *App) OnShutdown(ctx context.Context) {
	a.busyMu.Lock()
	cancel := a.cancel
	a.busyMu.Unlock()
	if cancel != nil {
		cancel()
	}
	// 关窗口时也要把在跑的 adb / fastboot 结束掉，别留后台孤儿进程
	a.killProcs()
}

// quickEnvHint 启动时的轻量环境探测：只查存在性，不装东西、不起 adb server
func (a *App) quickEnvHint() string {
	var miss []string
	if a.findPython() == "" {
		miss = append(miss, "Python")
	}
	if find7z() == "" {
		miss = append(miss, "7-Zip")
	}
	for _, n := range []string{"adb", "fastboot"} {
		if _, err := exec.LookPath(n); err != nil {
			miss = append(miss, n)
		}
	}
	if len(miss) == 0 {
		return ""
	}
	return "环境提示：未找到 " + strings.Join(miss, "、") + "。"
}

// ---- 前端绑定的只读信息方法 ----

func (a *App) GetVersion() string { return a.cfg.ToolVerFull() }

func (a *App) GetWorkDir() string { return a.cfg.WorkDir }

func (a *App) GetInfo() map[string]interface{} {
	return map[string]interface{}{
		"version":  a.cfg.ToolVerFull(),
		"workdir":  a.cfg.WorkDir,
		"platform":  runtime.GOOS + "/" + runtime.GOARCH,
		"release":   a.cfg.Release.Ver,
		"frameless": a.Frameless,
	}
}

func (a *App) GetHistory() []LogEntry { return a.log.History() }

func (a *App) ClearLog() { a.log.Clear() }

func (a *App) IsBusy() bool {
	a.busyMu.Lock()
	defer a.busyMu.Unlock()
	return a.busy
}

// SubmitInput 前端把输入框内容提交给当前闸门
func (a *App) SubmitInput(value string) bool { return a.gate.Submit(value) }

func (a *App) GateActive() bool { return a.gate.IsActive() }

// AbortTask 中止当前任务（对应 Abort-ChildTask / Stop-ChildTask -kill）
//
// PS1 那边是 taskkill /T 硬掐子进程树；这里等价做三件事：
// 置 aborted 标记、cancel 任务 context、把正在跑的外部进程全部 Kill。
// 注意：分区表写到一半、f2fs 缩容到一半掐断可能起不来，
// 只有确认它卡住了才该用（PS1 的 README 也是这么写的）。
func (a *App) AbortTask() {
	a.busyMu.Lock()
	cancel := a.cancel
	busy := a.busy
	a.aborted = true
	a.busyMu.Unlock()

	if !busy {
		return
	}
	a.log.Warn("用户请求中止任务，正在结束子进程…")
	if cancel != nil {
		cancel()
	}
	a.killProcs()
}

// Aborted 当前任务是否已被要求中止
func (a *App) Aborted() bool {
	a.busyMu.Lock()
	defer a.busyMu.Unlock()
	return a.aborted
}

// registerProc / unregisterProc 登记正在跑的外部进程，供 AbortTask / OnShutdown 杀掉
func (a *App) registerProc(p *os.Process) {
	if p == nil {
		return
	}
	a.procMu.Lock()
	a.procs = append(a.procs, p)
	a.procMu.Unlock()
}

func (a *App) unregisterProc(p *os.Process) {
	if p == nil {
		return
	}
	a.procMu.Lock()
	for i, x := range a.procs {
		if x == p {
			a.procs = append(a.procs[:i], a.procs[i+1:]...)
			break
		}
	}
	a.procMu.Unlock()
}

func (a *App) killProcs() {
	a.procMu.Lock()
	list := a.procs
	a.procs = nil
	a.procMu.Unlock()
	for _, p := range list {
		if p == nil {
			continue
		}
		// 杀进程树：assemble.py 会派生 aea.py 等子进程，
		// 只 Kill 父进程会让子进程继续跑，用户以为停了实际还在动
		killTree(p)
	}
}

// OpenPath 用系统默认程序打开路径或 URL（对应 Start-Process explorer / URL）
func (a *App) OpenPath(target string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = hideWindow(exec.Command("rundll32", "url.dll,FileProtocolHandler", target))
	case "darwin":
		cmd = hideWindow(exec.Command("open", target))
	default:
		cmd = hideWindow(exec.Command("xdg-open", target))
	}
	_ = cmd.Start()
}

// ---- 通用工具函数（供其他模块使用）----

// emit 通过 Wails 事件把数据推给前端
func emit(ctx context.Context, name string, data interface{}) {
	if ctx == nil {
		return
	}
	if data == nil {
		wruntime.EventsEmit(ctx, name)
	} else {
		wruntime.EventsEmit(ctx, name, data)
	}
}

// writeFileSafe 原子写文件：先写临时文件再改名，避免写一半留下残缺文件
func writeFileSafe(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
// ===== 进度事件 =====
//
// 前端订阅 "progress"，字段：
//   stage       —— 当前阶段名（和日志里的节点名一致）
//   stagePct    —— 当前阶段内的进度 0~100
//   overallPct  —— 整个任务的总进度 0~100
//   pct         —— 兼容字段，等于 overallPct
//   detail      —— 可选补充说明
//
// 两个百分比的分工：
//   overallPct 按「已完成阶段数 + 当前阶段内进度」折算成全流程百分比
//   stagePct   由阶段内部调 stageProgress 推进；不推进就一直是 0

// startProgress 开始一轮进度跟踪（total 是本轮阶段总数）
func (a *App) startProgress(total int) {
	a.progressMu.Lock()
	a.progressIdx = 0
	a.progressTotal = total
	a.progressStage = "准备"
	a.progressMu.Unlock()
	a.emitProgress("准备", 0, 0, "")
}

// progressTick 进入一个阶段：整体推进一格，阶段内进度归零
func (a *App) progressTick(stage, detail string) {
	a.progressMu.Lock()
	a.progressIdx++
	a.progressStage = stage
	idx, total := a.progressIdx, a.progressTotal
	a.progressMu.Unlock()
	overall := 0
	if total > 0 {
		overall = (idx - 1) * 100 / total
	}
	a.emitProgress(stage, 0, overall, detail)
}

// stageProgress 上报当前阶段内的细分进度（0~100），整体百分比自动折算
func (a *App) stageProgress(pct int, detail string) {
	a.progressMu.Lock()
	idx, total, stage := a.progressIdx, a.progressTotal, a.progressStage
	a.progressMu.Unlock()
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	overall := pct
	if total > 0 && idx > 0 {
		overall = ((idx-1)*100 + pct) / total
	}
	a.emitProgress(stage, pct, overall, detail)
}

// finishProgress 收尾：两个百分比都 100
func (a *App) finishProgress() {
	a.emitProgress("完成", 100, 100, "")
}

// emitProgress 推送一条进度事件
func (a *App) emitProgress(stage string, stagePct, overallPct int, detail string) {
	if a.ctx == nil {
		return
	}
	clamp := func(v int) int {
		if v < 0 {
			return 0
		}
		if v > 100 {
			return 100
		}
		return v
	}
	stagePct, overallPct = clamp(stagePct), clamp(overallPct)
	emit(a.ctx, "progress", map[string]interface{}{
		"stage":      stage,
		"stagePct":   stagePct,
		"overallPct": overallPct,
		"pct":        overallPct,
		"detail":     detail,
	})
}
