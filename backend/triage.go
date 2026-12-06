package backend

import (
	"os"
	"strings"
)

// readFileLimited 读取文件前 n 字节
func readFileLimited(path string, n int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil { return nil, err }
	defer f.Close()
	buf := make([]byte, n)
	got, err := f.Read(buf)
	if err != nil && got == 0 { return nil, err }
	return buf[:got], nil
}

// startTriage 等价 Start-Triage（只读分诊）
func (a *App) startTriage() {
	a.log.Big("TRIAGE", "手机状态分诊", "只读检测 · 不写任何分区 · 告诉你下一步", "")
	a.log.Emit("", ColorDefault)

	phone, root, slot, model := "none", false, "?", "?"
	darwin, darwinVar := false, false

	if a.testAdbDevice() {
		phone = "adb"
		model = a.invokeAdb("getprop ro.product.model", false, true)
		slot = a.invokeAdb("getprop ro.boot.slot_suffix", false, true)
		if slot == "" { slot = "?" }
		s := a.getDeviceState()
		root = s.Root
		if root {
			ls := a.invokeAdb("ls /dev/block/by-name", true, true)
			darwin = strings.Contains(ls, "darwin")
			darwinVar = strings.Contains(ls, "darwin_var")
		}
	} else if a.testFastbootDevice() != "" {
		phone = "fastboot"
		r := a.runCommand("fastboot", a.fastbootArgs("getvar", "current-slot")...)
		if m := reSlot.FindStringSubmatch(r.Combined); len(m) > 1 {
			slot = "_" + m[1]
		}
	}

	a.log.Step("检测结果")
	connText := map[string]string{"adb": "（Android 在跑）", "fastboot": "（bootloader / loader）", "none": "（没插线或没授权）"}[phone]
	a.log.Note("  连接方式   : " + phone + connText)
	if phone == "adb" {
		a.log.Note("  型号       : " + model)
		a.log.Note("  活动槽位   : " + slot)
		a.log.Note("  Root       : " + map[bool]string{true: "有", false: "拿不到（KernelSU 要在手机上授权）"}[root])
		if root {
			a.log.Note("  darwin     : " + boolText(darwin))
			a.log.Note("  darwin_var : " + boolText(darwinVar))
		}
	} else if phone == "fastboot" {
		a.log.Note("  活动槽位   : " + slot)
	}

	a.log.Emit("", ColorDefault)
	a.log.Step("结论与下一步")
	switch {
	case phone == "none":
		a.log.Warn("电脑看不到手机。")
		a.log.Note("  · 屏幕停在 loader 菜单（Select Boot System）→ 用音量键选 Boot Android")
		a.log.Note("  · 黑屏 / 卡死 → 长按电源 10 秒强制重启")
		a.log.Note("  · 想插线诊断 → 进 Android 后开 USB 调试再插线，重跑分诊")
	case phone == "fastboot":
		a.log.Warn("手机在 bootloader。")
		a.log.Note("  · 想回 Android → 跑「一键回安卓」（切 a 槽并重启）")
		a.log.Note("  · GPT 备份还原要在 Android 里做（需要 root），先进系统")
	case !root:
		a.log.Warn("能进 Android 但拿不到 root，分诊到此为止。")
		a.log.Note("  · 能进系统就是好状态；KernelSU 在手机上给 adb shell 授权后重跑可查得更细")
	case !darwin:
		a.log.Warn("darwin 分区不存在 —— 手机当前是纯 Android（未部署或已还原）。")
		a.log.Note("  · 想装 iOS → 跑「完整部署」")
		a.log.Note("  · 不想装 → 现在的状态就是标准 Android，不用任何操作")
	default:
		a.log.Ok("darwin 分区还在 —— 双系统部署完好。")
		a.log.Note("  · Android 在 " + slot + " 槽正常跑；iOS 系统盘数据没丢")
		a.log.Note("  · 想进 iOS → 「一键回安卓（切槽）」切到另一槽并重启进 boot menu（记得拔线）")
		a.log.Note("  · 切过去后 KERNEL FAULT → 「固件比对」看差异，再用「重刷 boot（快速通道）」")
		a.log.Note("  · OTA / 线刷后进不去 iOS → boot 槽被覆盖，darwin 还在，同样用「重刷 boot」恢复")
	}
}

// startMigrateDataVolume 等价 Start-MigrateDataVolume（只读检查）
func (a *App) startMigrateDataVolume() {
	a.log.Big("MIGRATE", "升级数据盘到 APFS", "v0.1.x 的 ANNFS → v0.2.0 的 APFS", "")
	a.log.Emit("", ColorDefault)
	if !a.testAdbDevice() {
		a.log.Err("没检测到 Android 设备。")
		return
	}
	s := a.getDeviceState()
	if !s.Root {
		a.log.Err("需要 root：KernelSU 要在手机上给 adb shell 授权。")
		return
	}
	ls := a.invokeAdb("ls /dev/block/by-name", true, true)
	if !strings.Contains(ls, "darwin_var") {
		a.log.Warn("没有 darwin_var 分区——这台机器还没部署过双系统，不需要迁移。")
		a.log.Note("直接跑「完整部署」即可，新部署默认就是 APFS。")
		return
	}

	// 读 darwin_var 第 0 块判断格式
	tmp := a.cfg.WorkDir + string(os.PathSeparator) + "dv-probe.bin"
	kind := "unknown"
	if err := a.invokeAdbBin("dd if=/dev/block/by-name/darwin_var bs=4096 count=1 2>/dev/null", tmp); err == nil {
		if data, err := readFileLimited(tmp, 4096); err == nil {
			head := string(data)
			if strings.Contains(head, "NXSB") { kind = "apfs" }
			if strings.Contains(head, "ANNFS") { kind = "annfs" }
		}
	}
	_ = os.Remove(tmp)

	a.log.Emit("", ColorDefault)
	a.log.Step("检测结果")
	switch kind {
	case "apfs":
		a.log.Ok("数据盘已经是 APFS（v0.2.0 格式），不需要迁移。")
	case "annfs":
		a.log.Warn("数据盘是 ANNFS001（v0.1.x 格式）。")
		a.log.Emit("", ColorDefault)
		a.log.Note("v0.2.0 要求 APFS 数据盘。转换要用上游的 tools/apfs/annfs-to-apfs.py，")
		a.log.Note("而它依赖 apfs-tool —— 只有 macOS / Linux 预编译版，Windows 需要自己构建。")
		a.log.Emit("", ColorDefault)
		a.log.Step("你有三个选择")
		a.log.Note("  1) 保持现状：继续用 v0.1.x 的镜像和工具")
		a.log.Note("  2) 在 Linux / macOS 上跑上游迁移脚本（见 docs/user-guide.md 第 12 节）")
		a.log.Note("  3) 重装：跑「恢复安卓」清掉 darwin，再重新完整部署（iOS 数据全丢）")
		a.log.Emit("", ColorDefault)
		a.log.Note("本工具不会替你伪造这个转换——做一半的 APFS 容器会让 iOS 起不来。")
	default:
		a.log.Warn("读不出数据盘格式（不是 NXSB 也不是 ANNFS）。")
		a.log.Note("可能分区还没格式化，或者读取失败。先跑「状态分诊」看整体情况。")
	}
}
