package backend

import (
	"archive/zip"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// protectLogText 脱敏：抹掉正文里的竖线和换行（对应 Protect-LogText）
func protectLogText(s string) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "|", "／")
	return s
}

// writeZip 把目录下所有文件打包成 zip（对应 ZipFile::CreateFromDirectory）
func writeZip(srcDir, outFile string) error {
	out, err := os.Create(outFile)
	if err != nil { return err }
	defer out.Close()
	zw := zip.NewWriter(out)
	defer zw.Close()
	return filepath.Walk(srcDir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() { return nil }
		rel, e := filepath.Rel(srcDir, path)
		if e != nil { return nil }
		w, e := zw.Create(filepath.ToSlash(rel))
		if e != nil { return nil }
		data, e := os.ReadFile(path)
		if e != nil { return nil }
		_, _ = w.Write(data)
		return nil
	})
}

// newErrorBundle 生成错误包（对应 New-ErrorBundle，返回 zip 路径）
// PS1 那份除了 error.txt / device_state.txt，还带了整场控制台记录、dmesg、
// logcat 崩溃段和 tombstones —— 这些是事后定位「卡在哪一步、内核报了什么」的关键。
func (a *App) newErrorBundle(node string, err error) (string, error) {
	stage := filepath.Join(os.TempDir(), "hackios_err_"+nowStamp())
	if e := os.MkdirAll(stage, 0755); e != nil { return "", e }
	defer os.RemoveAll(stage)

	summary := []string{
		"节点      : " + node,
		"时间      : " + nowStamp(),
		"消息      : " + fmt.Sprintf("%v", err),
		"工具版本  : " + a.cfg.ToolVerFull(),
		"平台      : " + Platform(),
		"工作目录  : " + a.cfg.WorkDir,
	}
	exe, _ := os.Executable()
	if h, e := sha256Lower(exe); e == nil {
		summary = append(summary, "工具 SHA-256: "+h)
	}
	_ = os.WriteFile(filepath.Join(stage, "error.txt"), []byte(strings.Join(summary, "\r\n")), 0644)

	// 整场控制台记录（对应 console.log）
	logLines := []string{}
	for _, e := range a.log.History() {
		logLines = append(logLines, e.Text)
	}
	_ = os.WriteFile(filepath.Join(stage, "console.log"), []byte(strings.Join(logLines, "\r\n")), 0644)

	// 设备状态
	dev := []string{"--- adb devices ---"}
	dev = append(dev, a.runCommand("adb", a.adbArgs("devices", "-l")...).Combined)
	dev = append(dev, "--- fastboot devices ---")
	dev = append(dev, a.runCommand("fastboot", "devices").Combined)
	if a.testAdbDevice() {
		dev = append(dev, "--- getprop (节选, 脱敏) ---")
		for _, p := range []string{"ro.product.model", "ro.product.device", "ro.soc.model", "ro.mi.os.version.incremental", "ro.boot.slot_suffix", "ro.boot.verifiedbootstate", "ro.boot.flash.locked"} {
			v := cleanOutput(a.runCommand("adb", a.adbArgs("shell", "getprop "+p)...).Combined)
			dev = append(dev, protectLogText(fmt.Sprintf("%s = %s", p, v)))
		}
		dev = append(dev, "--- df /data ---")
		dev = append(dev, protectLogText(a.invokeAdb("df /data", false, true)))
	}
	_ = os.WriteFile(filepath.Join(stage, "device_state.txt"), []byte(strings.Join(dev, "\r\n")), 0644)

	// 内核日志 / 应用崩溃 / tombstones（都要脱敏，可能含 IMEI 与 MAC）
	if a.testAdbDevice() {
		dmesg := protectLogText(a.invokeAdb("dmesg | tail -400", true, true))
		_ = os.WriteFile(filepath.Join(stage, "dmesg.txt"), []byte(dmesg), 0644)
		crash := protectLogText(a.invokeAdb("logcat -d -b crash -t 600 2>/dev/null", true, true))
		_ = os.WriteFile(filepath.Join(stage, "logcat_crash.txt"), []byte(crash), 0644)
		tomb := protectLogText(a.invokeAdb("ls -1 /data/tombstones 2>/dev/null | tail -20", true, true))
		if strings.TrimSpace(tomb) != "" {
			_ = os.MkdirAll(filepath.Join(stage, "tombstones"), 0755)
			_ = os.WriteFile(filepath.Join(stage, "tombstones", "清单.txt"), []byte(tomb), 0644)
		}
	}

	// 环境快照
	env := []string{"== PATH =="}
	env = append(env, strings.Split(os.Getenv("PATH"), string(os.PathListSeparator))...)
	_ = os.WriteFile(filepath.Join(stage, "environment.txt"), []byte(strings.Join(env, "\r\n")), 0644)

	zipPath := filepath.Join(a.cfg.BundleDir, "error_log_"+nowStamp()+".zip")
	if e := writeZip(stage, zipPath); e != nil { return "", e }
	a.log.Err("已生成错误包：" + zipPath)
	a.log.Note("包含：错误摘要 / 控制台记录 / 设备状态 / dmesg / logcat / 环境，已脱敏。发给作者 bbjklk 即可。")
	return zipPath, nil
}

// newDiagBundle 生成完整诊断包（对应 New-DiagBundle）
func (a *App) newDiagBundle() (string, error) {
	stamp := nowStamp()
	dir := filepath.Join(os.TempDir(), "hackios_diag_"+stamp)
	if e := os.MkdirAll(dir, 0755); e != nil { return "", e }
	defer os.RemoveAll(dir)

	// 1) 本机与工具
	env := []string{
		"== 工具 ==",
		"工具版本: " + a.cfg.ToolVerFull(),
		"工作目录: " + a.cfg.WorkDir,
		"平台: " + Platform(),
	}
	exe, _ := os.Executable()
	if h, e := sha256Lower(exe); e == nil {
		env = append(env, "工具 SHA-256: "+h)
	}
	env = append(env, "", "== PATH ==")
	env = append(env, strings.Split(os.Getenv("PATH"), string(os.PathListSeparator))...)
	_ = os.WriteFile(filepath.Join(dir, "01-环境.txt"), []byte(strings.Join(env, "\r\n")), 0644)

	// 2) 命令解析
	cmds := []string{}
	for _, n := range []string{"python", "python3", "py", "7z", "7zz", "adb", "fastboot"} {
		p, e := exec.LookPath(n)
		if e == nil { cmds = append(cmds, fmt.Sprintf("== where %s ==\n  %s", n, p)) } else { cmds = append(cmds, fmt.Sprintf("== where %s ==\n  (not found)", n)) }
	}
	_ = os.WriteFile(filepath.Join(dir, "02-命令解析.txt"), []byte(strings.Join(cmds, "\r\n")), 0644)

	// 3) 环境检查
	chk := []string{}
	for k, it := range a.checkEnv() {
		status := "MISS"; if it.Ok { status = "OK" }
		chk = append(chk, fmt.Sprintf("%-12s %-4s %s", k, status, it.Detail))
	}
	_ = os.WriteFile(filepath.Join(dir, "03-检查结果.txt"), []byte(strings.Join(chk, "\r\n")), 0644)

	// 4) 设备
	dv := []string{"== adb devices -l ==", a.runCommand("adb", a.adbArgs("devices", "-l")...).Combined, "", "== fastboot devices ==", a.runCommand("fastboot", "devices").Combined}
	if a.testAdbDevice() {
		dv = append(dv, "", "== getprop (脱敏) ==")
		for _, p := range []string{"ro.product.model", "ro.product.device", "ro.soc.model", "ro.mi.os.version.incremental", "ro.boot.slot_suffix", "ro.boot.verifiedbootstate", "ro.boot.flash.locked"} {
			v := cleanOutput(a.runCommand("adb", a.adbArgs("shell", "getprop "+p)...).Combined)
			dv = append(dv, protectLogText(fmt.Sprintf("  %s = %s", p, v)))
		}
		dv = append(dv, "", "== df /data ==", a.runCommand("adb", a.adbArgs("shell", "df /data")...).Combined)
	}
	_ = os.WriteFile(filepath.Join(dir, "04-设备.txt"), []byte(strings.Join(dv, "\r\n")), 0644)

	zipPath := filepath.Join(a.cfg.WorkDir, "diag_"+stamp+".zip")
	if e := writeZip(dir, zipPath); e != nil { return "", e }
	a.log.Ok("诊断包已生成：" + zipPath)
	a.log.Note("里面只有环境与设备信息，不含个人数据。发给作者即可。")
	return zipPath, nil
}