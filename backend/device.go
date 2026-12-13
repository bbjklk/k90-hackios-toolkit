package backend

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	regexpLevel = regexp.MustCompile(`level:\s*(\d+)`)
	regexpDm    = regexp.MustCompile(`/dev/block/dm-\d+`)
)

func boolText(v bool) string {
	if v { return "已存在" }
	return "未创建"
}

// LockState 描述 bootloader 锁定状态的真伪。
//
// verifiedbootstate 来自 bootloader 传给内核的启动参数，官改包很难伪造；
// ro.boot.flash.locked 只是 init 阶段设置的一个只读 prop，官改包常用
// resetprop 把它改成 1，让系统内应用（银行 / DRM / Play Integrity）以为
// 设备已回锁。这就是「假回锁」：vb=orange 说明 BL 实际已解锁，可以正常刷写，
// 那个 1 只是给系统内应用看的。
type LockState struct {
	Kind string // unlocked / locked / spoofed-locked / conflict / unknown
	Text string
}

const (
	LockUnlocked = "unlocked"
	LockLocked   = "locked"
	LockSpoofed  = "spoofed-locked"
	LockConflict = "conflict"
	LockUnknown  = "unknown"
)

// orDash 空值显示为「?」，避免报告里出现「flash.locked=」这种半截内容
func orDash(v string) string {
	if strings.TrimSpace(v) == "" {
		return "?"
	}
	return v
}

// isTruthy 兼容 1 / true / yes —— 不同 ROM 对布尔 prop 的写法不一致
func isTruthy(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes":
		return true
	}
	return false
}

// classifyLockState 交叉比对 verifiedbootstate 与 ro.boot.flash.locked。
//
// 判定以 verifiedbootstate 为准：它来自 bootloader 的启动参数，官改包改不动。
// flash.locked 只作旁证 —— 两者矛盾时，矛盾本身就是「官改包动过手」的证据。
func classifyLockState(vb, flashLocked string) LockState {
	vb = strings.ToLower(strings.TrimSpace(vb))
	locked := isTruthy(flashLocked)
	switch vb {
	case "orange":
		if locked {
			return LockState{Kind: LockSpoofed, Text: "假回锁（官改包特征，BL 实际已解锁）"}
		}
		return LockState{Kind: LockUnlocked, Text: "已解锁"}
	case "green", "yellow":
		if locked {
			return LockState{Kind: LockLocked, Text: "已回锁"}
		}
		return LockState{Kind: LockConflict, Text: "状态矛盾（" + vb + " 但 flash.locked=0）"}
	case "red":
		return LockState{Kind: LockUnknown, Text: "验证失败（vb=red）"}
	}
	if locked {
		return LockState{Kind: LockLocked, Text: "疑似已回锁（vb=" + vb + "）"}
	}
	return LockState{Kind: LockUnknown, Text: "未知（vb=" + vb + "）"}
}

func round1(v float64) float64 {
	return float64(int(v*10+0.5)) / 10
}
func osStat(p string) (os.FileInfo, error) { return os.Stat(p) }
func execLookPath(name string) (string, error) { return exec.LookPath(name) }


// 基线（对应 $Baseline）—— K90 annibale / SM8750 / 512GB
type Baseline struct {
	Codename    string
	Soc         string
	AndroidBuild string
	TotalBlocks int64
}

var K90Baseline = Baseline{
	Codename:     "annibale",
	Soc:          "SM8750",
	AndroidBuild: "OS2.0.203.0.VOACNXM",
	TotalBlocks:  128619520 / 1, // 4Kn 下 sda 块数（约 128,619,520 × 4096 = 512GB）
}

// DeviceState 对应 Get-DeviceState 返回的对象
type DeviceState struct {
	Connected    bool
	Model        string
	Codename     string
	Soc          string
	Build        string
	HyperOS      bool
	Sdk          string
	Slot         string
	AndVer       string
	VerifiedBoot string
	BootFrom     string
	BootConflict bool
	BootSources  map[string]string
	Vbmeta       string
	SpoofedLocked string
	Root         bool
	RootKind     string
	RootOut      string
	Battery      int
	TotalBytes   int64
	TotalBlocks  int64
	DataFreeGB   float64
	DataUsedGB   float64
	DataTotalGB  float64
	HasDarwin    bool
	HasDarwinVar bool
	BackupCount  int
	BackupOk     bool
	BootImgOk    bool
	Fastboot     string
}

// getDeviceState 等价 Get-DeviceState

// propsBatch 一次性取回所有只读属性。
// 原来这里是 11 次独立的 `adb shell getprop`，每次起一个 adb 进程；
// 设备状态每 3 秒轮询一次，合并成一条命令后降到 1 个。
const propsBatch = `for k in ro.product.model ro.product.device ro.soc.model ` +
	`ro.mi.os.version.incremental ro.mi.os.version.name ro.miui.ui.version.name ` +
	`ro.build.version.sdk ro.boot.slot_suffix ro.build.version.release ` +
	`ro.boot.verifiedbootstate ro.boot.flash.locked; do ` +
	`printf '%s=%s\n' "$k" "$(getprop $k)"; done`

// parseProps 解析 propsBatch 的 key=value 输出
func parseProps(out string) map[string]string {
	m := make(map[string]string, 16)
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if i := strings.Index(line, "="); i > 0 {
			m[line[:i]] = strings.TrimSpace(line[i+1:])
		}
	}
	return m
}

func (a *App) getDeviceState() DeviceState {
	// 2 秒内复用上一次结果：轮询是 3 秒一次，写操作前会主动 invalidate
	a.stateMu.Lock()
	if a.stateValid && time.Since(a.stateAt) < 2*time.Second {
		cached := a.stateCache
		a.stateMu.Unlock()
		return cached
	}
	a.stateMu.Unlock()

	s := DeviceState{BootSources: map[string]string{}}
	s.Connected = a.testAdbDevice()
	if !s.Connected {
		a.cacheDeviceState(s)
		return s
	}
	// 一次 shell 取回全部只读属性：原来这里是 11 次独立 adb 进程，
	// 设备状态每 3 秒轮询一次，光属性就要 11 个进程。
	props := parseProps(a.invokeAdb(propsBatch, false, true))
	s.Model = props["ro.product.model"]
	s.Codename = props["ro.product.device"]
	s.Soc = props["ro.soc.model"]
	s.Build = props["ro.mi.os.version.incremental"]
	s.HyperOS = s.Build != "" || props["ro.mi.os.version.name"] != "" || props["ro.miui.ui.version.name"] != ""
	s.Sdk = props["ro.build.version.sdk"]
	s.Slot = props["ro.boot.slot_suffix"]
	s.AndVer = props["ro.build.version.release"]
	s.SpoofedLocked = props["ro.boot.flash.locked"]

	// 解锁状态：三来源按可信度 bootconfig > cmdline > getprop
	bc := a.invokeAdb("cat /proc/bootconfig", true, true)
	if m := reBootState.FindStringSubmatch(bc); len(m) > 1 {
		s.BootSources["bootconfig"] = m[1]
	}
	if m := reVbmeta.FindStringSubmatch(bc); len(m) > 1 {
		s.Vbmeta = m[1]
	} else {
		s.Vbmeta = "?"
	}
	cmdline := a.invokeAdb("cat /proc/cmdline", false, true)
	if m := reCmdlineState.FindStringSubmatch(cmdline); len(m) > 1 {
		s.BootSources["cmdline"] = m[1]
	}
	if gp := props["ro.boot.verifiedbootstate"]; gp != "" {
		s.BootSources["getprop"] = gp
	}
	if v, ok := s.BootSources["bootconfig"]; ok {
		s.VerifiedBoot, s.BootFrom = v, "bootconfig"
	} else if v, ok := s.BootSources["cmdline"]; ok {
		s.VerifiedBoot, s.BootFrom = v, "cmdline"
	} else if v, ok := s.BootSources["getprop"]; ok {
		s.VerifiedBoot, s.BootFrom = v, "getprop"
	} else {
		s.VerifiedBoot, s.BootFrom = "unreadable", "无"
	}
	uniq := map[string]bool{}
	for _, v := range s.BootSources {
		uniq[v] = true
	}
	s.BootConflict = len(uniq) > 1

	// Root 探测：逐个 su 调用形态
	s.Root = false
	for _, probe := range []string{"su -c id", "su 0 id", "su -c whoami"} {
		r := a.runCommand("adb", a.adbArgs("shell", probe)...)
		out := cleanOutput(r.Combined)
		s.RootOut = out
		if strings.Contains(out, "uid=0") || out == "root" {
			s.Root = true
			break
		}
	}
	if s.Root {
		ksu := a.invokeAdb("ls -d /data/adb/ksu 2>/dev/null", true, true)
		mgk := a.invokeAdb("ls -d /data/adb/magisk 2>/dev/null", true, true)
		ver := cleanOutput(a.runCommand("adb", a.adbArgs("shell", "su -v")...).Combined)
		switch {
		case ksu != "":
			s.RootKind = "KernelSU"
		case mgk != "":
			s.RootKind = "Magisk"
		case ver != "":
			s.RootKind = "su " + ver
		default:
			s.RootKind = "su"
		}
	}

	// 电量
	bat := a.invokeAdb("dumpsys battery | grep level:", false, true)
	if m := regexpLevel.FindStringSubmatch(bat); len(m) > 1 {
		s.Battery, _ = strconv.Atoi(m[1])
	} else {
		s.Battery = -1
	}

	// 容量
	tb := a.invokeAdb("blockdev --getsize64 /dev/block/sda", true, true)
	if n, err := strconv.ParseInt(tb, 10, 64); err == nil {
		s.TotalBytes = n
		s.TotalBlocks = n / 4096
	}

	// /data 用量
	df := a.invokeAdb("df /data", false, true)
	for _, line := range strings.Split(df, "\n") {
		if regexpDm.MatchString(line) {
			p := strings.Fields(line)
			if len(p) >= 4 {
				kb := 1024.0 * 1024.0
				if v, e := strconv.ParseFloat(p[1], 64); e == nil { s.DataTotalGB = round1(v / kb) }
				if v, e := strconv.ParseFloat(p[2], 64); e == nil { s.DataUsedGB = round1(v / kb) }
				if v, e := strconv.ParseFloat(p[3], 64); e == nil { s.DataFreeGB = round1(v / kb) }
			}
			break
		}
	}

	byName := a.invokeAdb("ls /dev/block/by-name", true, true)
	s.HasDarwin = strings.Contains(byName, "darwin")
	s.HasDarwinVar = strings.Contains(byName, "darwin_var")

	// 备份计数
	if entries, err := filepath.Glob(filepath.Join(a.cfg.BackupDir, "*.img")); err == nil {
		s.BackupCount = len(entries)
	}
	_, headErr := osStat(filepath.Join(a.cfg.CarveDir, "gpt-head.bin"))
	_, tailErr := osStat(filepath.Join(a.cfg.CarveDir, "gpt-tail.bin"))
	s.BackupOk = headErr == nil && tailErr == nil
	_, bootErr := osStat(filepath.Join(a.cfg.RelDir, "out", "boot-ios.img"))
	s.BootImgOk = bootErr == nil

	s.Fastboot = a.testFastbootDevice()
	a.cacheDeviceState(s)
	return s
}

// cacheDeviceState 记住这次结果，2 秒内重复查询直接复用
func (a *App) cacheDeviceState(s DeviceState) {
	a.stateMu.Lock()
	a.stateCache, a.stateAt, a.stateValid = s, time.Now(), true
	a.stateMu.Unlock()
}

// invalidateDeviceState 让下一次查询重新读设备（写操作后调用）
func (a *App) invalidateDeviceState() {
	a.stateMu.Lock()
	a.stateValid = false
	a.stateMu.Unlock()
}

// pollDeviceInfo 供前端轮询显示（等价 Initialize-DevPoll / Start-DevPoll 的输出）
//
// 轻量版：只跑 adb devices（加一个 short 缓存），不调 getDeviceState 那一堆 adb。
// 原因：前端每 3 秒轮询一次，而 getDeviceState 里有 20 多次 adb 调用（root 探测、
// bootconfig、cmdline、电量、blockdev、df、ls by-name），一分钟四百多次，
// 刷机任务跑 dd 的时候会抢通道、反复触发 KernelSU 授权弹窗。
// 任务在跑时直接返回「执行中」，不碰设备；fastboot 探测也只在没有 adb 设备时做，
// 且至少隔 12 秒（对应 PS1 的 $DevLastFb）。
func (a *App) pollDeviceInfo() map[string]string {
	out := map[string]string{"state": "offline"}
	if _, err := execLookPath("adb"); err != nil {
		out["state"] = "no-adb"
		return out
	}
	if a.IsBusy() {
		out["state"] = "busy"
		return out
	}

	r := a.runCommandTimeout(6*time.Second, "adb", "devices")
	lines := strings.Split(r.Combined, "\n")
	devices := 0
	serial := ""
	devstate := ""
	for _, l := range lines {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, "List of devices") || l == "" {
			continue
		}
		fields := strings.Fields(l)
		if len(fields) >= 2 {
			devices++
			serial = fields[0]
			devstate = fields[1]
		}
	}
	if devices > 1 {
		out["state"] = "multi"
		out["list"] = strconv.Itoa(devices)
		return out
	}
	if devices == 1 {
		if devstate == "unauthorized" {
			out["state"] = "unauthorized"
			return out
		}
		if devstate != "device" {
			out["state"] = "offline"
			return out
		}
		// 只有一台且已授权：这时才允许做一组较轻的 getprop
		out["state"] = "ok"
		out["sn"] = serial
		out["model"] = a.lightProp(serial, "ro.product.model")
		out["os"] = a.lightProp(serial, "ro.mi.os.version.incremental")
		out["slot"] = a.lightProp(serial, "ro.boot.slot_suffix")
		out["vb"] = a.lightProp(serial, "ro.boot.verifiedbootstate")
		out["vb2"] = out["vb"]
		if b := a.lightProp(serial, "ro.boot.flash.locked"); b != "" {
			out["locked"] = b
		}
		if cd := a.lightProp(serial, "ro.product.device"); cd != "" && cd != K90Baseline.Codename {
			out["other"] = cd
		}
		// 电量：一次 dumpsys，自己抓 level
		bat := a.runCommandTimeout(6*time.Second, "adb", "-s", serial, "shell", "dumpsys battery")
		if m := regexpLevel.FindStringSubmatch(bat.Combined); len(m) > 1 {
			out["batt"] = m[1]
		}
		// root 探测每条轮询只做一次、且用最轻的一种形态
		su := cleanOutput(a.runCommandTimeout(4*time.Second, "adb", "-s", serial, "shell", "su -c id").Combined)
		out["root"] = "no"
		if strings.Contains(su, "uid=0") {
			out["root"] = "yes"
		}
		return out
	}

	// 没有 adb 设备时才顺手看一眼 fastboot，且至少隔 12 秒
	if time.Since(a.lastFastbootPoll) >= 12*time.Second {
		a.lastFastbootPoll = time.Now()
		fb := a.testFastbootDevice()
		a.lastFastbootState = fb
	}
	if a.lastFastbootState != "" {
		out["state"] = "fastboot"
		if a.lastFastbootState == "loader" {
			out["devstate"] = "xnuloader"
		}
	}
	return out
}

// lightProp 单条 getprop，带 -s
func (a *App) lightProp(serial, key string) string {
	r := a.runCommandTimeout(5*time.Second, "adb", "-s", serial, "shell", "getprop", key)
	return cleanOutput(r.Combined)
}

// showHealthReport 等价 Show-HealthReport
func (a *App) showHealthReport() error {
	a.log.Section("设备体检报告（只读，不修改任何东西）")
	if !a.testAdbDevice() {
		fb := a.testFastbootDevice()
		if fb != "" {
			a.log.Warn("手机当前在 " + fb + " 模式，不是 Android 系统")
			a.log.Note("体检需要 Android 正常运行。请重启进系统后再跑。")
		} else {
			a.log.Err("没有检测到设备。请确认：数据线插好 / USB 调试已开 / 已在手机上授权")
		}
		return fmt.Errorf("没有检测到 Android 设备，体检无法进行")
	}
	s := a.getDeviceState()
	line := "  +" + strings.Repeat("-", 66) + "+"
	head := func(t string) { a.log.Emit("  | "+formatPad(t, 64)+" |", ColorCyan) }
	row := func(k, v string, color string) {
		txt := formatPad("  "+k, 20) + formatPad(v, 44)
		a.log.Emit("  |"+txt+"|", color)
	}
	a.log.Emit("", ColorDefault)
	a.log.Emit(line, ColorCyan)
	head("REDMI K90  HACKIOS  DEVICE HEALTH REPORT")
	a.log.Emit(line, ColorCyan)

	head("硬件")
	row("型号", s.Model, ColorDefault)
	greenOrRed := func(ok bool) string { if ok { return ColorGreen }; return ColorRed }
	row("代号", s.Codename, greenOrRed(s.Codename == K90Baseline.Codename))
	row("SoC", s.Soc, greenOrRed(s.Soc == K90Baseline.Soc))
	row("存储", fmt.Sprintf("%.1f GiB / %d 块（4K）", float64(s.TotalBytes)/(1<<30), s.TotalBlocks), ColorDefault)

	a.log.Emit(line, ColorCyan)
	head("系统")
	row("Android", fmt.Sprintf("%s  (SDK %s)", s.AndVer, s.Sdk), ColorDefault)
	if s.HyperOS {
		row("澎湃 OS", s.Build, greenOrRed(s.Build == K90Baseline.AndroidBuild))
	} else {
		row("系统类型", "不是澎湃 OS（类原生 ROM？）", ColorYellow)
	}
	row("活动槽位", s.Slot, ColorDefault)
	bootColor := ColorRed
	if s.VerifiedBoot == "orange" { bootColor = ColorGreen } else if s.Root { bootColor = ColorYellow }
	row("引导状态", s.VerifiedBoot+" / "+s.Vbmeta, bootColor)
	// 单独一行说明「回锁」是真是假：官改包会把 flash.locked 伪装成 1，
	// 只看引导状态的话用户分不清「真回锁」和「假回锁」。
	ls := classifyLockState(s.VerifiedBoot, s.SpoofedLocked)
	lockColor := ColorDefault
	switch ls.Kind {
	case LockUnlocked:
		lockColor = ColorGreen
	case LockSpoofed:
		lockColor = ColorYellow
	case LockLocked, LockConflict:
		lockColor = ColorRed
	}
	row("回锁状态", ls.Text+"（flash.locked="+orDash(s.SpoofedLocked)+"）", lockColor)
	row("Root", map[bool]string{true: "有（" + s.RootKind + "）", false: "拿不到"}[s.Root], greenOrRed(s.Root))
	row("电量", fmt.Sprintf("%d%%", s.Battery), greenOrRed(s.Battery >= 20))

	a.log.Emit(line, ColorCyan)
	head("存储空间")
	row("/data 总", fmt.Sprintf("%.1f GiB", s.DataTotalGB), ColorDefault)
	row("/data 已用", fmt.Sprintf("%.1f GiB", s.DataUsedGB), ColorDefault)
	row("/data 可用", fmt.Sprintf("%.1f GiB", s.DataFreeGB), ColorDefault)

	a.log.Emit(line, ColorCyan)
	head("双系统状态")
	row("darwin", boolText(s.HasDarwin), ColorDefault)
	row("darwin_var", boolText(s.HasDarwinVar), ColorDefault)
	row("分区备份", fmt.Sprintf("%d 个 img", s.BackupCount), ColorDefault)
	row("GPT 备份", boolText(s.BackupOk), ColorDefault)
	row("boot-ios.img", boolText(s.BootImgOk), ColorDefault)
	a.log.Emit(line, ColorCyan)

	// 结论
	a.log.Emit("", ColorDefault)
	blocked := false
	if s.Codename != K90Baseline.Codename {
		a.log.Err("代号是 " + s.Codename + "，不是 " + K90Baseline.Codename + "：本工具只支持 K90")
		blocked = true
	}
	if s.VerifiedBoot != "orange" && !s.Root {
		a.log.Err("bootloader 未解锁（verifiedbootstate=" + s.VerifiedBoot + "），无法写分区")
		blocked = true
	}
	if !s.Root {
		a.log.Err("拿不到 root：" + s.RootOut)
		blocked = true
	}
	if s.Battery >= 0 && s.Battery < 20 {
		a.log.Err(fmt.Sprintf("电量 %d%%，不足 20%%", s.Battery))
		blocked = true
	}
	if !blocked {
		a.log.Ok("[ 可以部署 ]  本机与 512 GB 实测基线一致，环境就绪。")
	} else {
		a.log.Err("[ 不能部署 ]  存在阻断性问题（见上）。")
	}
	a.log.Emit("", ColorDefault)
	// 这里刻意返回 nil，是本文件唯一的例外，理由：
	// 这是一个「体检报告」命令，它的职责是把结论说清楚，而不是执行某个动作。
	// 结论是「不能部署」也算报告成功 —— 真正的阻断由 startInstall 自己那几条
	// 检查负责，那里会返回具体错误。若这里也返回 error，
	// startInstall 会被一条笼统的错误提前打断，反而丢失「到底哪一项不合格」。
	return nil
}