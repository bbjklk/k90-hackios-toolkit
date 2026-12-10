package backend

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

// ============================================================================
//  管道封装 —— 对应 hackios.ps1 的 Q-Text / Invoke-Adb / Invoke-AdbBin /
//  Select-AdbSerial / Test-AdbDevice / Test-FastbootDevice 全套
//  要点：
//   1. 二进制一律走 adb exec-out，绝不做 \r\n 替换（PS1 用 cmd 重定向绕开文本管道）
//   2. 多设备时只认 ro.product.device == annibale，分不清就拒绝往下走
//   3. 所有 adb / fastboot 命令统一带 -s <serial>
//   4. 每条外部命令登记到 abort 表，中止时真杀进程（不是只 cancel context）
// ============================================================================

// ProcResult 外部命令执行结果
type ProcResult struct {
	Stdout   string
	Stderr   string
	Combined string
	ExitCode int
	Err      error
}

// Q-Text：把一个 shell 命令包成 adb shell su -c '...' 需要的形态（内部单引号转义）
func qText(cmd string) string {
	return strings.ReplaceAll(cmd, "'", `'\''`)
}

// runCommand 执行外部命令，返回合并输出（adb/fastboot 大量输出走 stderr，必须合并）。
// 对应 PowerShell 里 (& adb ... 2>&1) -join "`n" 的模式。
// 命令会登记到 App 的 aborter，AbortTask 时能被真杀掉。
func (a *App) runCommand(name string, args ...string) ProcResult {
	cmd := hideWindow(exec.Command(name, args...))
	return a.runCmdObj(cmd)
}

// runCommandTimeout 带超时的命令执行
func (a *App) runCommandTimeout(timeout time.Duration, name string, args ...string) ProcResult {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := hideWindow(exec.CommandContext(ctx, name, args...))
	return a.runCmdObj(cmd)
}

// runCmdObj 统一执行 + 登记中止 + 合并输出
func (a *App) runCmdObj(cmd *exec.Cmd) ProcResult {
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf

	err := cmd.Start()
	var proc *os.Process
	if err == nil {
		proc = cmd.Process
		a.registerProc(proc)
		err = cmd.Wait()
		a.unregisterProc(proc)
	}

	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		code = -1
	}
	stdout := strings.ReplaceAll(out.String(), "\r\n", "\n")
	stderr := strings.ReplaceAll(errBuf.String(), "\r\n", "\n")
	return ProcResult{
		Stdout:   stdout,
		Stderr:   stderr,
		Combined: stdout + stderr,
		ExitCode: code,
		Err:      err,
	}
}

// adbArgs 给所有 adb 调用加上 -s <serial>（对应 $adbPre）
func (a *App) adbArgs(rest ...string) []string {
	if sn := a.AdbSerial(); sn != "" {
		out := make([]string, 0, len(rest)+2)
		out = append(out, "-s", sn)
		out = append(out, rest...)
		return out
	}
	return rest
}

// Invoke-Adb：adb shell 封装，root 时前缀 su -c
// 对应 function Invoke-Adb($cmd, -Root, -AllowFail)
func (a *App) invokeAdb(cmd string, root bool, allowFail bool) string {
	full := cmd
	if root {
		full = "su -c \"" + qText(cmd) + "\""
	}
	r := a.runCommand("adb", a.adbArgs("shell", full)...)
	if !allowFail && r.Err != nil {
		a.log.Warn(fmt.Sprintf("adb shell 失败（exit %d）：%s", r.ExitCode, cmd))
	}
	out := cleanOutput(r.Combined)
	// 设备掉线时作废缓存的序列号，下一次调用重新探测。
	// 否则整轮任务会一直带着一个不存在的 -s，所有命令都返回
	// "device 'xxx' not found"，而这个错误很容易被当成业务结果。
	if msg, gone := adbDeviceGone(out); gone {
		a.invalidateSerial()
		a.log.Warn("adb 报告设备已断开：" + msg + "（已重置设备选择，下一步会重新探测）")
	}
	return out
}

// adbDeviceGone 判断 adb 输出是不是「设备不在了」这类连接错误。
//
// 把这些和业务输出分开很重要：例如读 /data 挂载信息时如果 adb 失败，
// 返回值里是 "adb.exe: device 'xxx' not found"，直接当挂载信息用
// 就会误报成「/data 不是 F2FS」。
func adbDeviceGone(out string) (string, bool) {
	s := strings.TrimSpace(out)
	if s == "" {
		return "", false
	}
	first := s
	if i := strings.IndexByte(first, '\n'); i >= 0 {
		first = first[:i]
	}
	first = strings.TrimSpace(first)
	low := strings.ToLower(first)
	// adb 的措辞会把序列号夹在中间，例如 "device '9f1ec9e3' not found"，
	// 所以不能只匹配完整短语，还要处理「device + not found」同时出现的情况。
	if strings.Contains(low, "device") && strings.Contains(low, "not found") {
		return first, true
	}
	for _, pat := range []string{
		"device offline",
		"no devices/emulators found",
		"no devices found",
		"more than one device",
		"unauthorized",
		"cannot connect to daemon",
	} {
		if strings.Contains(low, pat) {
			return first, true
		}
	}
	return "", false
}

// Invoke-AdbBin：把设备端的二进制输出原样落到文件。
//
// 关键：必须用 adb exec-out。adb shell 在 USB / Windows 平台上会做换行转换，
// 把二进制里恰好出现的 CR LF 字节对改写成单个 LF —— dmg、分区 dump、GPT 备份
// 里出现 CR LF 的概率极高，一旦被改写，写后回读的 SHA-256 会全部对不上，
// 用户会误以为是写坏了。这里一个字节都不碰。
//
// 输出直接流式写入临时文件，不再先进 bytes.Buffer：
// Full 备份模式会 dump 最大到 2 GiB 的分区，先收进内存再落盘等于峰值占用
// 两倍分区大小（Buffer 扩容还会反复重分配），在低配机器上会明显卡顿甚至换页。
func (a *App) invokeAdbBin(cmd, outFile string) error {
	// exec-out 里不能再走 adb shell 的参数拼接，root 场景用 su -c '...' 包起来
	wrapped := "su -c '" + qText(cmd) + "'"
	args := a.adbArgs("exec-out", wrapped)
	cmdObj := hideWindow(exec.Command("adb", args...))

	tmp := outFile + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return fmt.Errorf("创建临时文件失败：%s（%s）", tmp, fmtErr(err))
	}
	// 无论成功失败都清掉临时文件；成功路径已在 rename 前删除
	defer func() {
		_ = f.Close()
		_ = os.Remove(tmp)
	}()

	var stderr bytes.Buffer
	cmdObj.Stdout = f // 流式落盘
	cmdObj.Stderr = &stderr

	if err := cmdObj.Start(); err != nil {
		return fmt.Errorf("adb 二进制导出失败：%s（%s）", cmd, fmtErr(err))
	}
	a.registerProc(cmdObj.Process)
	runErr := cmdObj.Wait()
	a.unregisterProc(cmdObj.Process)

	// 数据已经由 adb 写进文件，必须先把句柄关掉再判断/改名，
	// Windows 不允许重命名仍被打开的文件
	closeErr := f.Close()
	if runErr != nil {
		msg := cleanOutput(stderr.String())
		if msg == "" {
			msg = fmtErr(runErr)
		}
		return fmt.Errorf("adb 二进制导出失败：%s（%s）", cmd, msg)
	}
	if closeErr != nil {
		return fmt.Errorf("写入 %s 失败：%s", outFile, fmtErr(closeErr))
	}
	st, statErr := os.Stat(tmp)
	if statErr != nil {
		return fmt.Errorf("导出后读不到临时文件：%s", fmtErr(statErr))
	}
	if st.Size() == 0 {
		return fmt.Errorf("adb 二进制导出为空：%s（设备端可能没有 root 权限）", cmd)
	}
	// 原子替换，避免留下写了一半的目标文件
	if err := os.Rename(tmp, outFile); err != nil {
		return fmt.Errorf("保存 %s 失败：%s", outFile, fmtErr(err))
	}
	return nil
}

// pushFile 推送文件到设备并确认真的到位（对应 Step-Restore 里的 pushed + wc -c 校验）
func (a *App) pushFile(local, remote string) error {
	r := a.runCommand("adb", a.adbArgs("push", local, remote)...)
	if r.ExitCode != 0 || !strings.Contains(strings.ToLower(r.Combined), "pushed") {
		return fmt.Errorf("推送 %s 失败（exit %d）：%s", remote, r.ExitCode, strings.TrimSpace(r.Combined))
	}
	st, err := os.Stat(local)
	if err != nil {
		return err
	}
	got := a.invokeAdb("wc -c < "+remote, true, true)
	if strings.TrimSpace(got) != fmt.Sprintf("%d", st.Size()) {
		return fmt.Errorf("%s 在手机上不是 %d 字节（读到「%s」），推送没成功，已中止。", remote, st.Size(), strings.TrimSpace(got))
	}
	return nil
}

// ============================================================================
//  多设备保护：同时接了两台以上时，绝不猜（对应 Select-AdbSerial）
// ============================================================================
func (a *App) selectAdbSerial() error {
	a.serialMu.Lock()
	checked := a.serialChecked
	a.serialMu.Unlock()
	if checked {
		return nil
	}

	r := a.runCommand("adb", "devices")
	var devs []string
	for _, line := range strings.Split(r.Combined, "\n") {
		f := strings.Fields(strings.TrimSpace(line))
		if len(f) >= 2 && f[1] == "device" {
			devs = append(devs, f[0])
		}
	}

	setSerial := func(sn string) {
		a.serialMu.Lock()
		a.serial = sn
		a.serialChecked = true
		a.serialMu.Unlock()
	}

	if len(devs) == 0 {
		setSerial("")
		return nil
	}
	if len(devs) == 1 {
		setSerial(devs[0])
		return nil
	}
	// 多台：只认 ro.product.device = annibale 的那台
	var k90 []string
	for _, d := range devs {
		out := a.runCommand("adb", "-s", d, "shell", "getprop ro.product.device")
		if cleanOutput(out.Combined) == "annibale" {
			k90 = append(k90, d)
		}
	}
	if len(k90) == 1 {
		setSerial(k90[0])
		a.log.Ok(fmt.Sprintf("检测到 %d 台设备，已自动选中 K90：%s", len(devs), k90[0]))
		return nil
	}
	return fmt.Errorf("检测到 %d 台设备（%s），但分不清哪台是 K90。\n请拔掉其它设备，只留这台 K90 再运行。",
		len(devs), strings.Join(devs, ", "))
}

// AdbSerial 返回已选定的序列号（可能为空：没有设备）
func (a *App) AdbSerial() string {
	a.serialMu.Lock()
	defer a.serialMu.Unlock()
	return a.serial
}

// invalidateSerial 设备状态变化后允许重新选择（比如换线、插拔）
//
// 必须同时清掉序列号本身：只把 serialChecked 置 false 的话，下一次
// selectAdbSerial 会重新选，但在此之前任何 AdbSerial() 调用仍返回旧值，
// adbArgs/fastbootArgs 就会继续拼上那个已经不存在的 -s。
func (a *App) invalidateSerial() {
	a.serialMu.Lock()
	a.serialChecked = false
	a.serial = ""
	a.serialMu.Unlock()
}

// Test-AdbDevice
func (a *App) testAdbDevice() bool {
	if err := a.selectAdbSerial(); err != nil {
		a.log.Err(err.Error())
		return false
	}
	if !a.refreshAdbDevices() {
		return false
	}
	return true
}

// refreshAdbDevices 跑一次 adb devices，必要时作废缓存的序列号
func (a *App) refreshAdbDevices() bool {
	r := a.runCommandTimeout(6*time.Second, "adb", "devices")
	cur := a.AdbSerial()
	found := false
	any := false
	for _, line := range strings.Split(r.Combined, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "List of devices") {
			continue
		}
		f := strings.Fields(line)
		if len(f) >= 2 && f[1] == "device" {
			any = true
			if f[0] == cur || cur == "" {
				found = true
			}
		}
	}
	if !any {
		return false
	}
	if !found {
		// 插拔过：缓存的序列号失效，重新选一次
		a.invalidateSerial()
		if err := a.selectAdbSerial(); err != nil {
			a.log.Err(err.Error())
			return false
		}
	}
	return true
}

// fastbootArgs 同样带上序列号（fastboot 用 -s，且 loader 的设备名是 xnuloader）
func (a *App) fastbootArgs(rest ...string) []string {
	sn := a.AdbSerial()
	if sn == "" {
		return rest
	}
	out := make([]string, 0, len(rest)+2)
	out = append(out, "-s", sn)
	out = append(out, rest...)
	return out
}

// Get-FastbootDevices：没有设备或 USB 栈有残留接口时 fastboot devices 会一直等，必须套超时
func (a *App) getFastbootDevices(timeoutSec int) string {
	r := a.runCommandTimeout(time.Duration(timeoutSec)*time.Second, "fastboot", "devices")
	return cleanOutput(r.Combined)
}

// Test-FastbootDevice：返回 loader / bootloader / fastboot / 空
func (a *App) testFastbootDevice() string {
	out := strings.ToLower(a.getFastbootDevices(6))
	if out == "" {
		return ""
	}
	if strings.Contains(out, "xnuloader") || strings.Contains(out, "xnu") {
		return "loader"
	}
	if strings.Contains(out, "fastboot") {
		return "bootloader"
	}
	if strings.Contains(out, "recovery") {
		return "recovery"
	}
	return ""
}

// fastboot getvar 探测
func (a *App) fastbootHasVar(key, contains string) bool {
	r := a.runCommandTimeout(5*time.Second, "fastboot", a.fastbootArgs("getvar", key)...)
	return strings.Contains(strings.ToLower(r.Combined), strings.ToLower(contains))
}

// 等待设备进入 fastboot（对应 Step-FlashLoader / Step-SmokeTest 里的等待循环）
func (a *App) waitForFastboot(timeoutSec int) bool {
	deadline := time.Now().Add(time.Duration(timeoutSec) * time.Second)
	lastNote := time.Now()
	start := time.Now()
	for time.Now().Before(deadline) {
		if a.Aborted() {
			return false
		}
		if a.testFastbootDevice() != "" {
			return true
		}
		if time.Since(lastNote) >= 10*time.Second {
			el := int(time.Since(start).Seconds())
			a.log.Note(fmt.Sprintf("正在等待设备进入 Fastboot，已等待 %d 秒…（最长 %d 秒，别拔线）", el, timeoutSec))
			lastNote = time.Now()
		}
		time.Sleep(2 * time.Second)
	}
	return false
}

// waitForAndroid 等待设备回到 Android（对应 Step-SmokeTest / Step-BackToAndroid 的等待）
func (a *App) waitForAndroid(timeoutSec int) bool {
	deadline := time.Now().Add(time.Duration(timeoutSec) * time.Second)
	for time.Now().Before(deadline) {
		if a.Aborted() {
			return false
		}
		a.invalidateSerial()
		if a.testAdbDevice() {
			return true
		}
		time.Sleep(3 * time.Second)
	}
	return false
}

// 正则提取辅助（对应 PowerShell 的 -match + $Matches）
var reBootState = regexp.MustCompile(`verifiedbootstate\s*=\s*"(\w+)"`)
var reVbmeta = regexp.MustCompile(`vbmeta\.device_state\s*=\s*"(\w+)"`)
var reCmdlineState = regexp.MustCompile(`androidboot\.verifiedbootstate=(\w+)`)
var reSlot = regexp.MustCompile(`current-slot:\s*(\w)`)