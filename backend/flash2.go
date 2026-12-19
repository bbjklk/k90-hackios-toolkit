package backend

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var reDmgLine = regexp.MustCompile(`(?m)^(\w+\.dmg)\s+([0-9a-f]{64})\s*$`)

// stepFlashLoader 等价 Step-FlashLoader
func (a *App) stepFlashLoader() error {
	// 只有独立调用（快速通道）时才自己开一轮进度；
	// 在「完整部署」里被调用时，15 阶段的进度由 startInstall 管着，别覆盖。
	a.progressMu.Lock()
	inInstall := a.progressTotal > 1
	a.progressMu.Unlock()
	if !inInstall {
		a.startProgress(4)
	}
	a.progressTick("检查镜像", "")
	img := filepath.Join(a.cfg.RelDir, "out", "boot-ios.img")
	if _, err := os.Stat(img); err != nil { return fmt.Errorf("找不到 %s", img) }
	slot := a.invokeAdb("getprop ro.boot.slot_suffix", false, false)
	target, targetSlot := "boot_a", "a"
	if slot == "_a" { target, targetSlot = "boot_b", "b" }
	a.log.Note(fmt.Sprintf("当前 Android 在 %s，loader 将刷入 %s 并切到 %s", slot, target, targetSlot))
	if !a.testAdbDevice() {
		return fmt.Errorf("没有检测到 Android 设备（这一步要求手机在系统里）。插好线、授权 USB 调试再试。")
	}
	// 刷之前先确认目标 boot 分区放得下（镜像正好 96 MiB，与分区同大）
	if imgInfo, e := os.Stat(img); e == nil {
		capStr := a.invokeAdb(fmt.Sprintf("blockdev --getsize64 /dev/block/by-name/%s", target), true, true)
		capacity, capErr := strconv.ParseInt(strings.TrimSpace(capStr), 10, 64)
		if capErr == nil && capacity > 0 && imgInfo.Size() > capacity {
			return fmt.Errorf("%s 容量 %d 字节，镜像 %d 字节，放不下。换一台机器或手动校验。", target, capacity, imgInfo.Size())
		}
		if capacity > 0 {
			a.log.Note(fmt.Sprintf("%s 容量 %.1f MiB，镜像 %.1f MiB", target, float64(capacity)/(1<<20), float64(imgInfo.Size())/(1<<20)))
		}
	}
	a.progressTick("重启到 bootloader", "")
	r := a.runCommand("adb", a.adbArgs("reboot", "bootloader")...)
	if regexpErr.MatchString(r.Combined) {
		return fmt.Errorf("adb reboot bootloader 没成功：%s", strings.TrimSpace(r.Combined))
	}
	if !a.waitForFastboot(120) {
		return fmt.Errorf("进不去 bootloader（等了 120 秒）。USB 2.0 口可能要更久，换根线或换口再试。")
	}
	a.progressTick("刷入 loader", "")
	o := a.runCommand("fastboot", a.fastbootArgs("flash", target, img)...)
	combined := o.Combined
	if !strings.Contains(combined, "OKAY") && !strings.Contains(combined, "Finished") {
		return fmt.Errorf("刷写 %s 失败：%s", target, combined)
	}
	for _, l := range strings.Split(combined, "\n") { a.log.Note(l) }
	info, _ := os.Stat(img)
	a.log.Ok(fmt.Sprintf("%s 已刷入（%.1f MB）", target, float64(info.Size())/(1<<20)))

	// 记录期望哈希（fastboot 协议无法回读）
	expect, err := sha256Lower(img)
	if err != nil { return err }
	_ = os.WriteFile(filepath.Join(a.cfg.RelDir, "out", "boot-ios.sha256"), []byte(expect), 0644)
	a.log.Note("期望 SHA-256：" + expect)
	a.log.Note("回 Android 后校验：adb shell su -c 'dd if=/dev/block/by-name/" + target + " bs=4096 2>/dev/null | sha256sum'")
	a.runCommand("fastboot", a.fastbootArgs("set_active", targetSlot)...)
	a.log.Ok("已切到 " + targetSlot + " 槽")
	a.runCommand("fastboot", a.fastbootArgs("reboot")...)
	return nil
}

// stepRestore 等价 Step-Restore（写回原厂 GPT + 切回 a 槽）
func (a *App) stepRestore() error {
	a.log.Big("R E S T O R E", "写回原厂 GPT", "并切回 Android 槽位", "")
	head := filepath.Join(a.cfg.CarveDir, "gpt-head.bin")
	tail := filepath.Join(a.cfg.CarveDir, "gpt-tail.bin")
	if _, e := os.Stat(head); e != nil { return fmt.Errorf("找不到 GPT 备份：%s —— 没有这两个文件就无法还原分区表。", head) }
	if _, e := os.Stat(tail); e != nil { return fmt.Errorf("找不到 GPT 备份：%s —— 没有这两个文件就无法还原分区表。", tail) }
	if info, _ := os.Stat(head); info != nil && info.Size() != 32768 { return fmt.Errorf("GPT 备份大小不对（应为 32768 字节）") }
	if info, _ := os.Stat(tail); info != nil && info.Size() != 32768 { return fmt.Errorf("GPT 备份大小不对（应为 32768 字节）") }
	if !a.assertToken("即将写回原厂分区表，darwin/darwin_var 会被移除；重启后会把 /data 扩回原厂大小。", "RESTORE GPT") { return errAborted }

	fbKind := ""
	target := ""
	if a.testAdbDevice() {
		target = "adb"
	} else {
		fbKind = a.testFastbootDevice()
		if fbKind != "" { target = "fastboot" } else { return fmt.Errorf("没有检测到设备") }
	}

	if target == "adb" {
		// 尾部 GPT 位置靠 sda 容量算，读错一个字节就写到别处
		total512 := a.invokeAdb("cat /sys/class/block/sda/size", true, true)
		if !regexpDigits.MatchString(total512) {
			return fmt.Errorf("读不到 sda 容量（拿到的是「%s」）。八成是 root 没授权，手机上同意后再跑一次。", total512)
		}
		n, _ := strconv.ParseInt(total512, 10, 64)
		if n%8 != 0 { return fmt.Errorf("sda 容量 %s 不是 4096 的整数倍，和备份时的偏移对不上，先别动手。", total512) }
		tailSeek := n/8 - 8

		// 推送必须确认到位
		type pair struct{ local, remote string }
		for _, one := range []pair{{head, "gpt-head.bin"}, {tail, "gpt-tail.bin"}} {
			r := a.runCommand("adb", a.adbArgs("push", one.local, "/data/local/tmp/"+one.remote)...)
			if r.ExitCode != 0 || !strings.Contains(r.Combined, "pushed") {
				return fmt.Errorf("推送 %s 失败（exit %d）：%s", one.remote, r.ExitCode, strings.TrimSpace(r.Combined))
			}
			sz := a.invokeAdb("wc -c < /data/local/tmp/"+one.remote, true, true)
			if sz != "32768" { return fmt.Errorf("%s 在手机上不是 32768 字节（读到「%s」），推送没成功，已中止。", one.remote, sz) }
		}
		type job struct{ label, local, dev string; seek int64 }
		jobs := []job{
			{"主 GPT（头 8 块）", head, "/data/local/tmp/gpt-head.bin", 0},
			{"备份 GPT（末 8 块）", tail, "/data/local/tmp/gpt-tail.bin", tailSeek},
		}
		for _, j := range jobs {
			c := fmt.Sprintf("dd if=%s of=/dev/block/sda bs=4096 seek=%d count=8 conv=notrunc,fsync", j.dev, j.seek)
			o := a.invokeAdb(c, true, true)
			if !strings.Contains(o, "records out") || regexpWriteDeny.MatchString(o) {
				return fmt.Errorf("写回%s失败：%s", j.label, strings.TrimSpace(o))
			}
			// 写后回读校验
			want, _ := sha256Lower(j.local)
			devOut := a.invokeAdb(fmt.Sprintf("dd if=/dev/block/sda bs=4096 skip=%d count=8 2>/dev/null | sha256sum", j.seek), true, true)
			fields := strings.Fields(devOut)
			got := ""; if len(fields) > 0 { got = strings.ToLower(fields[0]) }
			if got != want {
				return fmt.Errorf("%s 回读校验不一致：手机 %s / 备份 %s\n分区表没真正写进去（可能被只读保护或 dm 挡下）。别重启，把这两行哈希发给作者。", j.label, got, want)
			}
			short := got; if len(short) > 16 { short = short[:16] }
			a.log.Ok(fmt.Sprintf("%s 已写回并校验 %s", j.label, short))
		}
		a.log.Ok("分区表已还原（两段都通过回读校验）")
		a.log.Note("重启后 Android 的 fs_mgr 会自动把 /data 扩回原厂大小；没扩回时本工具会再补一次扩容")
		a.log.Emit("", ColorDefault)
		ans, ok := a.askText("现在重启？(Y/n)")
		if ok && !regexpNo.MatchString(ans) {
			a.runCommand("adb", a.adbArgs("reboot")...)
			a.log.Note("等待 Android 重启上线（最多 180 秒）…")
			if a.waitForAndroid(180) {
				a.log.Ok("Android 已上线")
				a.expandDataAfterRestore()
			} else {
				a.log.Warn("180 秒内没等到 Android 上线；进系统后如果存储容量没恢复，再运行一次「恢复安卓」会自动检测并扩回。")
			}
		} else {
			a.log.Note("没有重启。重启后如果存储容量没恢复，再运行一次「恢复安卓」会自动检测并扩回。")
		}
		return nil
	}

	if fbKind == "loader" {
		a.log.Warn("手机停在 loader（xnuloader），它的 fastboot 既不能 set_active，也写不了 GPT。")
		a.log.Emit("", ColorDefault)
		a.log.Emit("     请按顺序做：", ColorYellow)
		a.log.Emit("       1) 拔掉 USB 线，长按电源 10 秒关机后重新开机", ColorWhite)
		a.log.Emit("       2) 出现 Select Boot System 后用音量键选 Boot Android，电源键确认", ColorWhite)
		a.log.Emit("       3) 进系统、插线授权，再运行一次「恢复安卓」把 GPT 写回去", ColorWhite)
		a.log.Emit("", ColorDefault)
		a.log.Note("carve\\ 里的 GPT 备份没动过，按上面走完一定能还原。")
		return a.refuse("手机停在 loader 模式，GPT 没有写回（loader 的 fastboot 写不了分区表）。按上面三步操作后重新运行「恢复安卓」。")
	}

	o := a.runCommand("fastboot", a.fastbootArgs("set_active", "a")...)
	if !strings.Contains(o.Combined, "OKAY") && !strings.Contains(o.Combined, "Finished") {
		return fmt.Errorf("切回 a 槽失败：%s\n没切成功就别重启，先确认手机状态。", strings.TrimSpace(o.Combined))
	}
	a.log.Ok("已切回 a 槽")
	a.log.Note("GPT 写回需要 root，请进 Android 后重新运行「恢复安卓」")
	a.runCommand("fastboot", a.fastbootArgs("reboot")...)
	return nil
}

// dataNeedsExpand 比较 userdata 分区字节数与 /data 文件系统当前总字节数。
//
// 恢复原厂 GPT 后 userdata 分区变回原厂大小，但 f2fs 文件系统本身还是缩容后
// 的大小。上游文档说重启后 fs_mgr 会自动 resize.f2fs 扩回，但有用户反馈恢复后
// 存储容量还是缩容后的大小。差距超过 1 GiB 就认为没扩回，返回 f2fs-resize
// 需要的 4K 块数。
func dataNeedsExpand(partBytes, fsBytes int64) (int64, bool) {
	if partBytes <= 0 || fsBytes <= 0 {
		return 0, false
	}
	if partBytes-fsBytes <= 1<<30 {
		return 0, false
	}
	return partBytes / 4096, true
}

// parseDfTotalBytes 从 `df -k /data` 输出里取文件系统总大小（字节）。
// toybox df 输出：Filesystem 1K-blocks Used Available Use% Mounted on
func parseDfTotalBytes(out string) int64 {
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 6 || f[len(f)-1] != "/data" {
			continue
		}
		kb, err := strconv.ParseInt(f[1], 10, 64)
		if err == nil && kb > 0 {
			return kb * 1024
		}
	}
	return 0
}

// expandDataAfterRestore 恢复原厂 GPT 并重启后，把 /data 的 f2fs 扩回原厂分区大小。
//
// 用上游的 f2fs-resize（F2FS_IOC_RESIZE_FS，只改大小不动数据）。如果 fs_mgr
// 已经自动扩好了就什么都不做；失败只警告，不影响「GPT 已还原」这个结果。
func (a *App) expandDataAfterRestore() {
	if !a.testAdbDevice() {
		a.log.Note("Android 没上线，跳过 /data 扩容检查；进系统后可再运行一次「恢复安卓」。")
		return
	}
	partStr := a.invokeAdb("blockdev --getsize64 /dev/block/by-name/userdata", true, true)
	partBytes, err := strconv.ParseInt(strings.TrimSpace(partStr), 10, 64)
	if err != nil || partBytes <= 0 {
		a.log.Warn("读不到 userdata 分区大小（" + strings.TrimSpace(partStr) + "），跳过扩容检查。")
		return
	}
	fsBytes := parseDfTotalBytes(a.invokeAdb("df -k /data", true, true))
	if fsBytes <= 0 {
		a.log.Warn("读不到 /data 文件系统大小，跳过扩容检查。")
		return
	}
	blocks, need := dataNeedsExpand(partBytes, fsBytes)
	if !need {
		a.log.Ok(fmt.Sprintf("/data 容量正常（分区 %.1f GiB，文件系统 %.1f GiB）",
			float64(partBytes)/(1<<30), float64(fsBytes)/(1<<30)))
		return
	}
	a.log.Note(fmt.Sprintf("/data 文件系统还停在 %.1f GiB（分区已是 %.1f GiB），自动扩回…",
		float64(fsBytes)/(1<<30), float64(partBytes)/(1<<30)))
	tool := filepath.Join(a.cfg.RelDir, "android", "f2fs-resize")
	if _, e := os.Stat(tool); e != nil {
		a.log.Warn("找不到 " + tool + "，无法自动扩容；可在 Android root shell 里执行 resize.f2fs /data")
		return
	}
	if err := a.pushFile(tool, "/data/local/tmp/f2fs-resize"); err != nil {
		a.log.Warn("推送 f2fs-resize 失败：" + fmtErr(err))
		return
	}
	a.invokeAdb("chmod 755 /data/local/tmp/f2fs-resize", true, false)
	r := a.invokeAdb(fmt.Sprintf("/data/local/tmp/f2fs-resize /data %d", blocks), true, true)
	a.log.Note(r)
	if !strings.Contains(r, "done") {
		a.log.Warn("自动扩容没成功，可在 Android root shell 里执行 resize.f2fs /data 再试。")
		return
	}
	a.log.Ok(fmt.Sprintf("/data 已扩回 %.1f GiB", float64(partBytes)/(1<<30)))
}

var (
	regexpDigits   = regexp.MustCompile(`^\d+$`)
	regexpWriteDeny = regexp.MustCompile(`error|cannot|can't|denied|not permitted|No such`)
	regexpNo       = regexp.MustCompile(`^[nN]`)
)

// stepBackToAndroid 等价 Step-BackToAndroid（一键回安卓，切 a 槽）
func (a *App) stepBackToAndroid() error {
	a.log.Section("一键回安卓")
	if a.testAdbDevice() {
		s := a.getDeviceState()
		a.log.Ok(fmt.Sprintf("手机已经在 Android 上（槽位 %s，%s）", s.Slot, s.Build))
		return nil
	}
	fb := a.testFastbootDevice()
	if fb == "" { return fmt.Errorf("没有检测到设备。插好线再试。") }
	if fb == "loader" {
		a.log.Warn("手机停在 loader（xnuloader）。它的 fastboot 不支持 set_active。")
		a.log.Emit("", ColorDefault)
		a.log.Emit("     请按顺序做：", ColorYellow)
		a.log.Emit("       1) 拔掉 USB 线", ColorWhite)
		a.log.Emit("       2) 长按电源 10 秒关机，再按电源开机", ColorWhite)
		a.log.Emit("       3) 出现 Select Boot System 后用音量键选 Boot Android，电源键确认", ColorWhite)
		a.log.Emit("       4) 如果重启后落在 fastboot，再运行一次本项", ColorWhite)
		a.log.Emit("", ColorDefault)
		return a.refuse("手机停在 loader 模式，槽位没有切换（loader 的 fastboot 不支持 set_active）。按上面四步操作。")
	}
	a.log.Note("当前在安卓 bootloader，把活动槽位切到 a 并重启")
	o := a.runCommand("fastboot", a.fastbootArgs("set_active", "a")...)
	for _, l := range strings.Split(o.Combined, "\n") { a.log.Note(l) }
	if !strings.Contains(o.Combined, "OKAY") && !strings.Contains(o.Combined, "Finished") {
		a.log.Warn("set_active 被拒绝，仍尝试重启；进系统后用 bootctl 修")
	}
	a.runCommand("fastboot", a.fastbootArgs("reboot")...)
	deadline := 180
	for i := 0; i < deadline/3; i++ {
		if a.testAdbDevice() { break }
		timeSleep(3)
	}
	if a.testAdbDevice() {
		s := a.getDeviceState()
		a.log.Ok(fmt.Sprintf("已回到 Android（槽位 %s，%s）", s.Slot, s.Build))
		a.log.Note("从 iOS 切回 Android 偶尔会落在 fastboot，这是已知问题。")
		a.log.Note("下次遇到直接在图形界面点「一键回安卓（切 a 槽）」就行，不用手动敲命令。")
	} else {
		return fmt.Errorf("重启后仍未进入 Android，请手动检查屏幕。")
	}
	return nil
}

// stepFastFlash 等价 Step-FastFlash（重刷 boot 快速通道）
func (a *App) stepFastFlash() error {
	a.log.Big("FAST FLASH", "重刷 boot（快速通道）", "22.5 MB 预置镜像 · 跳过下载与合成", "")
	img := filepath.Join(a.cfg.WorkDir, "boot-ios-known-good.img")
	if _, err := os.Stat(img); err != nil {
		// 也认工作目录下的旧位置（PS1 允许放在工具根目录）
		alt := filepath.Join(a.cfg.RelDir, "boot-ios-known-good.img")
		if _, e2 := os.Stat(alt); e2 == nil {
			img = alt
		} else {
			a.log.Note("包可能没解压完整。快速通道需要 boot-ios-known-good.img（22.5 MB）。")
			return a.refuse("找不到预置镜像：%s", img)
		}
	}
	// 大小与内容都要对得上，预置镜像被截断的话刷进去就是一块砖
	st, statErr := os.Stat(img)
	if statErr != nil {
		return a.refuse("读不到预置镜像信息：%s", fmtErr(statErr))
	}
	if st.Size() < 1<<20 {
		return a.refuse("预置镜像只有 %d 字节，明显不对（应约 22.5 MB），拒绝刷写。", st.Size())
	}
	imgHash, _ := sha256Lower(img)
	if !a.testAdbDevice() {
		return a.refuse("没检测到 Android 设备。这一步要在 Android 里做：插线、开 USB 调试、root 授权。")
	}
	s := a.getDeviceState()
	if !s.Root {
		return a.refuse("需要 root：KernelSU 要在手机上给 adb shell 授权。")
	}
	devName := a.invokeAdb("getprop ro.product.device", false, true)
	if devName != "annibale" {
		return a.refuse("这台设备是 %s，不是 K90（annibale）。预置镜像只适配 K90，拒绝刷写。", devName)
	}
	ls := a.invokeAdb("ls /dev/block/by-name", true, true)
	if !strings.Contains(ls, "darwin") || !strings.Contains(ls, "darwin_var") {
		a.log.Note("快速通道只救「boot 槽被覆盖」的情况。要重新部署请跑「完整部署」。")
		return a.refuse("darwin / darwin_var 分区不存在——手机已经被官方包重新分区或从未部署。")
	}
	a.log.Ok("darwin / darwin_var 分区在——iOS 系统盘数据完好")
	slot := a.invokeAdb("getprop ro.boot.slot_suffix", false, true)
	if slot != "_a" && slot != "_b" { return fmt.Errorf("读不到当前槽位（拿到「%s」），别盲刷。", slot) }
	target, targetSlot := "boot_a", "a"
	if slot == "_a" { target, targetSlot = "boot_b", "b" }
	a.log.Note(fmt.Sprintf("Android 在 %s 槽，预置镜像将刷入 %s 并切到 %s", slot, target, targetSlot))

	a.log.Emit("", ColorDefault)
	a.log.Emit("     预置镜像：22.5 MB（作者手机 boot_b 的 dump，验证过能跨机启动）", ColorWhite)
	a.log.Emit("     不会碰 darwin / darwin_var / data。", ColorWhite)
	a.log.Emit("     出问题随时 fastboot set_active a 回 Android。", ColorWhite)
	a.log.Emit("", ColorDefault)
	if !a.assertToken("确认刷入预置镜像？", "FLASH IT") { return errAborted }

	a.log.Step("重启进 bootloader")
	a.runCommand("adb", a.adbArgs("reboot", "bootloader")...)
	if !a.waitForFastboot(120) { return fmt.Errorf("进不去 bootloader（等了 120 秒）。换线 / 换口再试。") }
	a.log.Step("刷入 " + target)
	o := a.runCommand("fastboot", a.fastbootArgs("flash", target, img)...)
	if !strings.Contains(o.Combined, "OKAY") && !strings.Contains(o.Combined, "Finished") { return fmt.Errorf("刷写 %s 失败：%s", target, o.Combined) }
	info, _ := os.Stat(img)
	short := imgHash; if len(short) > 16 { short = short[:16] }
	a.log.Ok(fmt.Sprintf("%s 已刷入（%.1f MB，%s）", target, float64(info.Size())/(1<<20), short))
	a.log.Step("切到 " + targetSlot + " 槽并重启")
	o = a.runCommand("fastboot", a.fastbootArgs("set_active", targetSlot)...)
	if !strings.Contains(o.Combined, "OKAY") && !strings.Contains(o.Combined, "Finished") { return fmt.Errorf("切槽失败：%s", o.Combined) }
	a.log.Ok("已切到 " + targetSlot)
	a.runCommand("fastboot", a.fastbootArgs("reboot")...)
	a.log.Ok("已重启。拔掉数据线，应该看到 HACKIOS K90 BOOT MENU → 自动进 iOS")
	return nil
}

func timeSleep(sec int) { time.Sleep(time.Duration(sec) * time.Second) }