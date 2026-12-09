package backend

// 全新部署的收尾环节：刷新分区表 → 建空数据卷 → 再刷 loader。
// 对应上游 user-guide 第 9 步后半段与第 10 步。

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// stepRebootAndroid 重启 Android，让刚写入的分区表生效后再继续。
//
// 官方流程在「写系统盘」和「建数据卷」之间明确要求重启一次：
// 新 GPT 刚落到磁盘上时，Android 侧的 /dev/block/by-name 链接可能还是旧的，
// 这时候直接切 fastboot 容易踩到「分区不存在」。
func (a *App) stepRebootAndroid() error {
	a.log.Note("重启 Android，让新分区表生效…")
	r := a.runCommand("adb", a.adbArgs("reboot")...)
	if r.Err != nil && !strings.Contains(r.Combined, "no devices") {
		a.log.Warn("adb reboot 返回：" + strings.TrimSpace(r.Combined))
	}
	// 先等它真的掉线，避免后面 waitForAndroid 立刻命中旧连接
	time.Sleep(6 * time.Second)
	if !a.waitForAndroid(240) {
		return fmt.Errorf("重启后 240 秒内没等到 Android 上线。手机可能停在开机画面，看一眼屏幕。")
	}
	if !a.testAdbDevice() {
		return fmt.Errorf("Android 上线了但 adb 不可用，检查 USB 调试授权。")
	}
	a.log.Ok("Android 已重新上线")
	return nil
}

// stepFormatDataVolume 建/转换 darwin_var 的 APFS 数据卷（官方第 9 步）。
//
// 三种情况：
//   - 分区上已经是 APFS（NXSB）：警告会清空 iOS 数据，必须输入确认才格式化
//   - 旧版 ANNFS001：调脚本转成 APFS（保留文件，脚本会处理）
//   - 空分区：直接 --format 建空卷
func (a *App) stepFormatDataVolume() error {
	script := filepath.Join(a.cfg.RelDir, "hackios-xnu-userland", "tools", "apfs", "annfs-to-apfs.py")
	if _, err := os.Stat(script); err != nil {
		return fmt.Errorf("找不到 annfs-to-apfs.py：%s（release 解包不完整？）", script)
	}
	if !a.testAdbDevice() {
		return fmt.Errorf("需要 Android 在线才能建数据卷")
	}
	s := a.getDeviceState()
	if !s.Root {
		return fmt.Errorf("建数据卷需要 root")
	}

	// 读 darwin_var 第 0 块：NXSB = APFS，ANNFS = 旧版，其它 = 空
	tmp := filepath.Join(a.cfg.CarveDir, "darwin_var-head.bin")
	head := ""
	if err := a.invokeAdbBin("dd if=/dev/block/by-name/darwin_var bs=4096 count=1 2>/dev/null", tmp); err == nil {
		if data, e := os.ReadFile(tmp); e == nil && len(data) >= 5 {
			head = string(data[:5])
		}
	}

	format := false
	switch {
	case strings.HasPrefix(head, "NXSB"):
		a.log.Warn("darwin_var 上已经是 APFS 容器 —— 格式化会把 iOS 里的数据全部删掉。")
		if !a.assertToken("确认清空数据盘（iOS 里的所有数据都会丢失）", "FORMAT VAR") {
			a.log.Ok("已跳过格式化，保留现有数据卷。")
			return nil
		}
		format = true
	case strings.HasPrefix(head, "ANNFS"):
		a.log.Note("darwin_var 是旧版 ANNFS001 容器，转成 APFS（文件保留）。")
	default:
		a.log.Note("darwin_var 还没有文件系统，建一个空的 APFS 数据卷。")
		format = true
	}

	py := a.findPython()
	if py == "" {
		return fmt.Errorf("找不到 Python")
	}
	backupDir := filepath.Join(a.cfg.CarveDir, "var-backup")
	if err := os.MkdirAll(backupDir, 0755); err != nil {
		return err
	}

	args := []string{script, "--backup-dir", backupDir}
	if sn := a.AdbSerial(); sn != "" {
		args = append(args, "--serial", sn)
	}
	if format {
		args = append(args, "--format")
	}
	a.log.Note("annfs-to-apfs.py 参数：" + strings.Join(args, " "))
	cmd := hideWindow(exec.Command(py, args...))
	cmd.Dir = a.cfg.RelDir
	// 走统一执行器：建数据卷要跑几分钟，必须能在中止时被杀掉
	res := a.runCmdObj(cmd)
	out, err := res.Combined, res.Err
	for _, l := range strings.Split(out, "\n") {
		if strings.TrimSpace(l) != "" {
			a.log.Note(l)
		}
	}
	if err != nil {
		return fmt.Errorf("建数据卷失败：%s（脚本会先把前 512 MiB 备份到 %s）", fmtErr(err), backupDir)
	}
	a.log.Ok("数据卷就绪（前 512 MiB 已备份到 carve\\var-backup）")
	return nil
}

// checkPhoneFreeSpace 写系统盘前确认 /data 放得下暂存文件。
//
// 写系统盘是把 dmg 先 push 到 /data/local/tmp 再 dd，最大单个约 9.8 GB。
// /data 不够会在写到一半时失败，留下不完整的分区，比提前拒绝危险得多。
func (a *App) checkPhoneFreeSpace(needGB float64) error {
	out := a.invokeAdb("df /data", false, true)
	for _, line := range strings.Split(out, "\n") {
		if !strings.Contains(line, "/data") {
			continue
		}
		f := strings.Fields(line)
		if len(f) < 4 {
			continue
		}
		// df 的列是 1K 块：Filesystem 1K-blocks Used Available Use% Mounted
		free, err := strconv.ParseFloat(f[3], 64)
		if err != nil {
			continue
		}
		freeGB := free / (1024 * 1024)
		if freeGB < needGB {
			return fmt.Errorf("/data 只剩 %.1f GB，写系统盘要暂存约 %.1f GB。先清理手机空间再来。", freeGB, needGB)
		}
		a.log.Ok(fmt.Sprintf("/data 可用 %.1f GB（需要 %.1f GB）", freeGB, needGB))
		return nil
	}
	return fmt.Errorf("读不到 /data 剩余空间（df 输出异常），为安全起见先不写系统盘")
}

// checkHostFreeSpace 确认电脑侧磁盘放得下 IPSW 与解出来的 dmg。
//
// 官方要求约 30 GB：10.4 GB 下载 + 15 GB 解密后，再加镜像与临时文件。
func (a *App) checkHostFreeSpace(needGB float64) error {
	dir := a.cfg.WorkDir
	// 找一个存在的上级目录来查容量（WorkDir 自己可能还没建）
	for {
		if _, err := os.Stat(dir); err == nil {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return nil // 拿不到就跳过，不阻断
		}
		dir = parent
	}
	free, err := diskFreeGB(dir)
	if err != nil {
		a.log.Note("查不到磁盘剩余空间，跳过这项检查")
		return nil
	}
	if free < needGB {
		return fmt.Errorf("工作目录所在磁盘只剩 %.1f GB，下载并解密 IPSW 需要约 %.0f GB。先腾出空间。", free, needGB)
	}
	a.log.Ok(fmt.Sprintf("磁盘可用 %.1f GB（需要约 %.0f GB）", free, needGB))
	return nil
}

// printRecoveryHint 任一阶段失败后打印「现在该做什么」。
//
// 用户在这个时候最慌，最需要的是三件事：手机现在什么状态、备份在哪、怎么退回去。
func (a *App) printRecoveryHint(stage string) {
	a.log.Emit("", ColorDefault)
	a.log.Big("R E C O V E R Y", "先别慌，按顺序看", "手机现在的状态决定下一步", "")

	a.log.Emit("   1) 手机现在是什么状态？", ColorYellow)
	a.log.Note("· 能进 Android 系统     → 什么都不用修，重跑这一步就行")
	a.log.Note("· 停在 fastboot 黑屏     → fastboot set_active a && fastboot reboot")
	a.log.Note("· 停在 loader 菜单       → 菜单里选 [2] BOOT ANDROID")
	a.log.Note("· 完全黑屏、长按电源没反应 → 9008 线刷（本工具不提供救砖）")

	a.log.Emit("", ColorDefault)
	a.log.Emit("   2) 备份在哪", ColorYellow)
	a.log.Note("· GPT 原表：" + a.cfg.CarveDir)
	a.log.Note("· 关键分区：" + a.cfg.BackupDir)
	a.log.Note("· 日志与诊断：" + a.cfg.LogDir + " / " + a.cfg.BundleDir)

	a.log.Emit("", ColorDefault)
	a.log.Emit("   3) 怎么退回去", ColorYellow)
	a.log.Note("· 只改坏了 GPT 或想放弃 iOS → 点「恢复安卓（原厂 GPT）」，会写回原厂分区表")
	a.log.Note("· Android 还能进但槽位不对 → 点「一键回安卓（切 a 槽）」")
	a.log.Note("· 想重新来一遍             → 确认 fastboot 可用后重跑「完整部署 iOS」")

	a.log.Emit("", ColorDefault)
	a.log.Note("失败阶段：" + stage)
	a.log.Note("要报问题的话，点「导出诊断包」，把 zip 里的 logs 贴出来（记得先删掉 Wi-Fi MAC 和序列号）。")
	a.log.Emit("", ColorDefault)
}
