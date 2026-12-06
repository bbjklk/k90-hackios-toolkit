package backend

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// ============================================================================
//  固件比对 —— 等价移植 Start-FirmwareCheck / Read-FwBaseline / Save-FwBaseline
//
//  PS1 的这套逻辑不只是「读几个哈希」，它做四件事：
//   1. 从 release 的 manifest.json 读 expected.firmware_sha256（这是权威清单）
//   2. 逐项在 fw\ / fw\_chk_wifi\ / fw\_chk_bt\ 里找文件，算哈希
//   3. 和「已知能跑」的基线比（本机保存的优先，回落到随包的 fw-baseline-known-good.json）
//   4. 可保存基线、可导出纯哈希清单（几十 KB，能直接发出去）
//  结论才是重点：和基线不同的那几项，才是「同样的机器为什么这台跑不起来」的线索。
// ============================================================================

// fwBaseline 基线文件结构
type fwBaseline struct {
	Saved    string            `json:"saved"`
	Model    string            `json:"model"`
	Version  string            `json:"version"`
	Firmware map[string]string `json:"firmware"`
	Source   string            `json:"-"`
}

// fwBaselinePath 本机基线位置（对应 Get-FwBaselinePath）
func fwBaselinePath() string {
	base := os.Getenv("LOCALAPPDATA")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		base = filepath.Join(home, ".local", "share")
	}
	return filepath.Join(base, "hackios", "fw-baseline.json")
}

// readFwBaseline 本机存过就用本机的；没有就回落到随包的「已知能跑」基线
func (a *App) readFwBaseline() *fwBaseline {
	if p := fwBaselinePath(); p != "" {
		if data, err := os.ReadFile(p); err == nil {
			var b fwBaseline
			if err := json.Unmarshal(data, &b); err == nil && len(b.Firmware) > 0 {
				b.Source = "本机保存的基线"
				return &b
			}
		}
	}
	// 随包基线可能在 WorkDir，也可能在 exe 旁边的 toolkit 目录
	for _, p := range []string{
		filepath.Join(a.cfg.WorkDir, "fw-baseline-known-good.json"),
		filepath.Join(a.cfg.WorkDir, "toolkit", "fw-baseline-known-good.json"),
	} {
		if data, err := os.ReadFile(p); err == nil {
			var b fwBaseline
			if err := json.Unmarshal(data, &b); err == nil && len(b.Firmware) > 0 {
				b.Source = "随包基线（作者能正常启动 iOS 的机器）"
				return &b
			}
		}
	}
	return nil
}

// saveFwBaseline 保存本机基线（对应 Save-FwBaseline）
func saveFwBaseline(table map[string]string, model, version string) (string, error) {
	p := fwBaselinePath()
	if p == "" {
		return "", fmt.Errorf("拿不到 LOCALAPPDATA，无法保存基线")
	}
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		return "", err
	}
	b := fwBaseline{
		Saved:    time.Now().Format("2006-01-02 15:04:05"),
		Model:    model,
		Version:  version,
		Firmware: table,
	}
	data, err := json.MarshalIndent(b, "", "    ")
	if err != nil {
		return "", err
	}
	if err := writeFileSafe(p, append(data, '\n')); err != nil {
		return "", err
	}
	return p, nil
}

// fwExpected 从 release 的 manifest.json 读 expected.firmware_sha256
func (a *App) fwExpected() (map[string]string, error) {
	mf := filepath.Join(a.cfg.RelDir, "manifest.json")
	data, err := os.ReadFile(mf)
	if err != nil {
		return nil, fmt.Errorf("找不到 %s，先解包", mf)
	}
	// 直接用 encoding/json 解析，不调 Python（stderr 会混进 stdout 把 JSON 弄脏）
	var doc struct {
		Expected struct {
			Firmware map[string]string `json:"firmware_sha256"`
		} `json:"expected"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("解析 manifest 失败：%s", fmtErr(err))
	}
	if len(doc.Expected.Firmware) == 0 {
		return nil, fmt.Errorf("manifest 里没有 firmware_sha256，release 可能不完整")
	}
	return doc.Expected.Firmware, nil
}

// fwFindLocal 在三个候选目录里找某个固件文件
func (a *App) fwFindLocal(name string) string {
	fw := filepath.Join(a.cfg.RelDir, "fw")
	for _, p := range []string{
		filepath.Join(fw, name),
		filepath.Join(fw, "_chk_wifi", name),
		filepath.Join(fw, "_chk_bt", name),
	} {
		if fileNonEmpty(p) {
			return p
		}
	}
	return ""
}

// startFirmwareCheck 等价 Start-FirmwareCheck
func (a *App) startFirmwareCheck(export bool) error {
	return a.firmwareCheck(export, false)
}

// startFirmwareCheckWithBaseline 等价 Start-FirmwareCheck -SaveBaseline
func (a *App) startFirmwareCheckWithBaseline(save bool) error {
	return a.firmwareCheck(false, save)
}

func (a *App) firmwareCheck(export, save bool) error {
	// PS1 的顺序：环境 → release 是否解包（必要时先校验再解，只动硬盘）→ 设备 → root
	if err := a.requireEnvReady(); err != nil {
		return err
	}
	if _, err := os.Stat(a.cfg.RelDir); err != nil {
		tar := filepath.Join(a.cfg.WorkDir, a.cfg.Release.Name)
		if _, e := os.Stat(tar); e != nil {
			a.log.Err("release 还没解包，也找不到 " + a.cfg.Release.Name)
			a.log.Note("先点「完整部署 iOS」，它会下载并解包（约 12 MB）。")
			return nil
		}
		a.log.Note("release 还没解包，先校验再解（只动硬盘）…")
		if err := a.stepVerify(tar); err != nil {
			return err
		}
		if err := a.stepUnpack(tar); err != nil {
			return err
		}
	}

	a.log.Big("FIRMWARE", "固件比对", "读 modem / bt / zap / iris，与 release 记录和基线比 SHA-256", "")
	if !a.testAdbDevice() {
		a.log.Err("没有检测到 Android 设备，先插线并授权 USB 调试")
		return nil
	}
	s := a.getDeviceState()
	if !s.Root {
		a.log.Err("这项检查需要 root：KernelSU 要在手机上给 adb shell 授权")
		a.log.Note("su 输出：" + s.RootOut)
		return nil
	}

	a.log.Emit("", ColorDefault)
	a.log.Step("从手机提取固件（只读，不改任何分区）")
	if err := a.stepFirmware(); err != nil {
		return err
	}

	want, err := a.fwExpected()
	if err != nil {
		a.log.Err(err.Error())
		return nil
	}

	a.log.Emit("", ColorDefault)
	a.log.Step("与 release 记录比对")

	baseline := a.readFwBaseline()
	baseTable := map[string]string{}
	if baseline != nil {
		for k, v := range baseline.Firmware {
			baseTable[k] = v
		}
		a.log.Note(fmt.Sprintf("基线来源：%s　机型 %s　存于 %s", baseline.Source, baseline.Model, baseline.Saved))
	}

	names := make([]string, 0, len(want))
	for n := range want {
		names = append(names, n)
	}
	sort.Strings(names)

	collected := map[string]string{}
	same, diff, miss, bsame, bdiff := 0, 0, 0, 0, 0
	total := 0
	for _, name := range names {
		total++
		expected := strings.ToLower(want[name])
		p := a.fwFindLocal(name)
		if p == "" {
			a.log.Emit(fmt.Sprintf("     %-18s %-14s %-14s %s", name, "-", short12(expected), "缺失"), ColorYellow)
			miss++
			continue
		}
		got, err := sha256Lower(p)
		if err != nil {
			a.log.Emit(fmt.Sprintf("     %-18s %-14s %-14s %s", name, "读取失败", short12(expected), "-"), ColorRed)
			miss++
			continue
		}
		collected[name] = got
		if got == expected {
			same++
		} else {
			diff++
		}
		bsText := "-"
		if len(baseTable) > 0 {
			if bv, ok := baseTable[name]; !ok {
				bsText = "基线未记录"
			} else if got == strings.ToLower(bv) {
				bsText = "与基线一致"
				bsame++
			} else {
				bsText = "与基线不同"
				bdiff++
			}
		}
		color := ColorGreen
		if got != expected {
			color = ColorYellow
		}
		a.log.Emit(fmt.Sprintf("     %-18s %-14s %-14s %s", name, short12(got), short12(expected), bsText), color)
	}

	a.log.Emit("", ColorDefault)
	a.log.Ok(fmt.Sprintf("共 %d 个固件：与 release 一致 %d、不同 %d、缺失 %d", total, same, diff, miss))

	if len(baseTable) > 0 {
		if bdiff == 0 && bsame > 0 {
			a.log.Ok(fmt.Sprintf("和基线完全一致（%d 个）——固件和能正常启动的机器相同，问题不在这里", bsame))
		} else if bdiff > 0 {
			a.log.Warn(fmt.Sprintf("有 %d 个和基线不同：", bdiff))
			for _, name := range names {
				if got, ok := collected[name]; ok {
					if bv, ok2 := baseTable[name]; ok2 && got != strings.ToLower(bv) {
						a.log.Note("  " + name)
					}
				}
			}
			a.log.Note("这些才是值得追的——同样的机器、同样的系统，为什么这台跑不起来")
		}
	} else {
		a.log.Emit("", ColorDefault)
		a.log.Note("还没有基线。")
		a.log.Note("如果这台机器能正常启动 iOS，点「保存固件基线」再跑一次：")
		a.log.Note("  以后别人跑就能直接对比「和能跑的机器差在哪」。")
	}

	if save || export {
		a.log.Emit("", ColorDefault)
		if len(collected) == 0 {
			a.log.Err("没读到任何固件，没有东西可以保存")
			return nil
		}
		modelName := strings.TrimSpace(a.invokeAdb("getprop ro.product.model", false, true))
		if modelName == "" {
			modelName = "unknown"
		}
		if save {
			if p, err := saveFwBaseline(collected, modelName, a.cfg.ToolVerFull()); err != nil {
				a.log.Err("保存基线失败：" + fmtErr(err))
			} else {
				a.log.Ok(fmt.Sprintf("已保存 %d 个固件哈希作为基线（机型 %s）", len(collected), modelName))
				a.log.Note("位置：" + p)
			}
		}
		if export {
			outFile := filepath.Join(a.cfg.WorkDir,
				fmt.Sprintf("fw-hashes_%s_%s.txt", modelName, time.Now().Format("20060102_150405")))
			lines := []string{
				"# REDMI K90 固件哈希清单",
				"# 机型: " + modelName,
				"# 时间: " + time.Now().Format("2006-01-02 15:04:05"),
				"# 工具: " + a.cfg.ToolVerFull(),
				"#",
				"# 用法：把这个文件发出去，对方就能和你逐项对比。",
				"# 里面只有哈希值，不含固件本体，也没有任何个人信息。",
				"",
			}
			keys := make([]string, 0, len(collected))
			for k := range collected {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				lines = append(lines, k+"\t"+collected[k])
			}
			if err := writeFileSafe(outFile, []byte(strings.Join(lines, "\r\n")+"\r\n")); err != nil {
				a.log.Err("导出失败：" + fmtErr(err))
			} else {
				st, _ := os.Stat(outFile)
				a.log.Ok(fmt.Sprintf("已导出哈希清单：%.1f KB", float64(st.Size())/1024))
				a.log.Note(outFile)
				a.log.Note("把这个文件发出去就行，不要发 fw 文件夹。")
			}
		}
	}
	return nil
}

// short12 取哈希前 12 位用于表格显示
func short12(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}