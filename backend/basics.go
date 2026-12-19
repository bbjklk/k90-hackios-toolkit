package backend

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// ===== 环境检查（对应 Invoke-EnvCheck / Show-EnvTable / Step-Environment）=====

type EnvItem struct {
	Ok       bool
	Detail   string
	Fix      string
	Optional bool
}

// stepEnvironment 等价 Step-Environment / Invoke-EnvCheck
//
// PS1 的这套检查有几处很实际的做法，这里逐条搬：
//   1. 把 PATH 拼成「Machine + User」再查（GUI 程序继承的 PATH 常常不全）
//   2. Python 找到后把它所在目录插进 PATH，子进程也能用
//   3. 7-Zip 不在 PATH 时去 C:\Program Files\7-Zip 找
//   4. adb / fastboot 都 OK 时顺手 `adb start-server`
//   5. cryptography 缺失时装（阿里云镜像）
//   6. 包里带 lzfse.dll + sitecustomize.py 时把 toolkit 目录挂到 PYTHONPATH
//   7. 缺必需组件时问一句「是否自动补齐」，Y 就逐个 winget install，装完重新检查
func (a *App) stepEnvironment(install bool) error {
	a.log.Section("环境检查")
	a.refreshEnvPath()
	items := a.checkEnv()
	a.showEnvTable(items)

	bad := a.missingRequired(items)
	if len(bad) == 0 {
		a.log.Ok("环境就绪，可以继续。")
		return nil
	}
	a.log.Warn(fmt.Sprintf("有 %d 项不满足：%s", len(bad), strings.Join(bad, "、")))
	if !install {
		// 只读诊断模式：只报不装
		for _, k := range bad {
			if it := items[k]; it.Fix != "" {
				a.log.Note("  " + k + "：" + it.Fix)
			}
		}
		a.log.Emit("", ColorDefault)
		a.log.Note("点「一键部署环境（自动补齐）」可以自动装上面这些。")
		return nil
	}

	// PS1 这里是一个 Read-Host 问 Y/n；GUI 走输入框
	a.log.Emit("", ColorDefault)
	ans, ok := a.askText("是否尝试自动补齐环境？(Y = 补齐 / n = 跳过)")
	if !ok {
		a.log.Warn("没有收到确认输入，按跳过处理。")
		return nil
	}
	if regexpNo.MatchString(strings.TrimSpace(ans)) {
		a.log.Note("已跳过。缺失项会影响后续步骤：")
		for _, k := range bad {
			if it := items[k]; it.Fix != "" {
				a.log.Note("  " + k + "：" + it.Fix)
			}
		}
		return nil
	}

	// 逐个补齐。
	// 顺序：国内镜像直下 → winget → pip。
	// 直下排最前是因为 winget 的 Google 包要连 dl.google.com，国内基本不通，
	// 而华为云/腾讯云的镜像实测都能连。体积上也更省：只下缺的那一个。
	ctx := context.Background()
	for _, k := range bad {
		it := items[k]
		switch k {
		case "Python", "adb", "fastboot", "7-Zip":
			if a.downloadEnvComponent(ctx, k) {
				continue
			}
			a.log.Note("直下没成功，退回 winget 再试一次")
		}
		if m := regexpWingetID.FindStringSubmatch(it.Fix); len(m) > 1 {
			a.repairWithWinget(m[1], 600)
			continue
		}
		switch k {
		case "cryptography":
			a.installPipPackage("cryptography")
		case "LZFSE":
			// aea.py 靠这个包解 IPSW；系统里的 lzfse.dll 实测会解错
			a.installPipPackage("lzfse")
		}
	}

	// 重新检查一次（PS1 也是重查而不是直接信任）
	a.log.Emit("", ColorDefault)
	a.log.Step("重新检查")
	a.refreshEnvPath()
	items2 := a.checkEnv()
	a.showEnvTable(items2)
	bad2 := a.missingRequired(items2)
	if len(bad2) == 0 {
		a.log.Ok("环境已补齐。")
		return nil
	}
	a.log.Warn(fmt.Sprintf("仍有 %d 项缺失：%s", len(bad2), strings.Join(bad2, "、")))
	a.log.Note("补齐后重开窗口再跑；也可以先进菜单查看设备情况。")
	return nil
}

// showEnvTable 按固定顺序打印环境表（对应 Show-EnvTable）
func (a *App) showEnvTable(items map[string]EnvItem) {
	a.log.Emit("", ColorDefault)
	for _, name := range envOrder {
		it, ok := items[name]
		if !ok {
			continue
		}
		mark := "OK  "
		color := ColorGreen
		switch {
		case it.Ok:
		case it.Optional:
			mark = "--  "
			color = ColorDarkGray
		default:
			mark = "MISS"
			color = ColorRed
		}
		a.log.Emit(fmt.Sprintf("  %-13s %s  %s", name, mark, it.Detail), color)
		if !it.Ok && it.Fix != "" {
			a.log.Note("     → " + it.Fix)
		}
	}
	a.log.Emit("", ColorDefault)
}

// missingRequired 返回缺的必需组件（保持 envOrder 顺序）
func (a *App) missingRequired(items map[string]EnvItem) []string {
	var bad []string
	for _, name := range envOrder {
		if it, ok := items[name]; ok && !it.Ok && !it.Optional {
			bad = append(bad, name)
		}
	}
	return bad
}

var regexpWingetID = regexp.MustCompile(`winget install\s+(\S+)`)

// findPlatformTools 在常见位置找 platform-tools 目录（返回 adb.exe 的路径）。
//
// 为什么不能只靠 exec.LookPath：大量用户其实已经装了 Android SDK 或
// 单独解压过 platform-tools，只是没加进 PATH。而 winget 的
// Google.PlatformTools 是从 dl.google.com 拉的，国内基本下不动，
// 所以「先找本地」比「先联网装」可靠得多。
func findPlatformTools() string {
	// 1) 明确可能的位置
	candidates := []string{
		filepath.Join(os.Getenv("LOCALAPPDATA"), "Android", "Sdk", "platform-tools", "adb.exe"),
		filepath.Join(os.Getenv("USERPROFILE"), "platform-tools", "adb.exe"),
		filepath.Join(os.Getenv("USERPROFILE"), "Downloads", "platform-tools", "adb.exe"),
		filepath.Join(os.Getenv("ProgramFiles"), "platform-tools", "adb.exe"),
		`C:\platform-tools\adb.exe`,
		`D:\platform-tools\adb.exe`,
		`E:\platform-tools\adb.exe`,
		`F:\platform-tools\adb.exe`,
		`C:\Android\platform-tools\adb.exe`,
	}
	for _, p := range candidates {
		if p != "" && fileNonEmpty(p) {
			return p
		}
	}
	// 2) winget 装的 PlatformTools 在 WinGet\Packages 下带哈希后缀，只能通配
	if local := os.Getenv("LOCALAPPDATA"); local != "" {
		pat := filepath.Join(local, "Microsoft", "WinGet", "Packages",
			`*Google.PlatformTools*\platform-tools\adb.exe`)
		if matches, err := filepath.Glob(pat); err == nil {
			for _, m := range matches {
				if fileNonEmpty(m) {
					return m
				}
			}
		}
	}
	// 3) 磁盘根目录下常见的两级目录（用户常把 zip 解压在 D:\xxx\platform-tools）
	roots := []string{`C:\`, `D:\`, `E:\`, `F:\`}
	suffixes := []string{
		`platform-tools\adb.exe`,
		`*\platform-tools\adb.exe`,
		`*\*\platform-tools\adb.exe`,
		`*\platform-tools-latest-windows\platform-tools\adb.exe`,
		`Android\platform-tools\adb.exe`,
		`*\Android\platform-tools\adb.exe`,
	}
	for _, root := range roots {
		for _, suf := range suffixes {
			matches, err := filepath.Glob(root + suf)
			if err != nil {
				continue
			}
			for _, m := range matches {
				if fileNonEmpty(m) {
					return m
				}
			}
		}
	}
	return ""
}

// repairWithWinget 等价 Repair-WithWinget：后台装 + 超时 + 只回显关键行
func (a *App) repairWithWinget(id string, timeoutSec int) {
	a.log.Step("winget install " + id)
	a.log.Note(fmt.Sprintf("  这一步没有进度条，最多等 %d 秒", timeoutSec))
	r := a.runCommandTimeout(time.Duration(timeoutSec)*time.Second, "winget", "install", id,
		"--source", "winget",
		"--accept-package-agreements",
		"--accept-source-agreements",
		"--silent")
	out := r.Combined
	if strings.Contains(out, "Successfully installed") || strings.Contains(out, "已成功安装") {
		a.log.Ok(id + " 安装成功")
		return
	}
	if r.Err != nil && strings.Contains(fmtErr(r.Err), "deadline") {
		a.log.Warn(fmt.Sprintf("%s 安装超时（%ds），可能是网络慢或需要手动确认", id, timeoutSec))
		a.log.ManualHelp(id)
		return
	}
	a.log.Warn(id + " 自动安装失败")
	shown := 0
	for _, l := range strings.Split(out, "\n") {
		low := strings.ToLower(l)
		if strings.Contains(low, "error") || strings.Contains(l, "错误") || strings.Contains(l, "0x") {
			a.log.Note(strings.TrimSpace(l))
			shown++
			if shown >= 3 {
				break
			}
		}
	}
	if shown == 0 {
		a.log.Note("没有可用的错误摘要，可能 winget 不可用或需要手动确认。")
	}
	a.log.ManualHelp(id)
}

// installPipPackage 装一个 Python 包。
//
// 先走阿里云镜像（国内快），失败再回退官方 PyPI；失败时把 pip 的错误行打出来，
// 否则用户只看到「还是缺」却不知道为什么。装完由调用方重查环境确认。
func (a *App) installPipPackage(pkg string) bool {
	py := a.findPython()
	if py == "" {
		a.log.Warn("还没有可用的 Python，先装 Python 再补 " + pkg + "。")
		return false
	}
	a.log.Step("pip install " + pkg)
	a.log.Note("使用 Python：" + py)

	// lzfse 带 C 扩展，强制只用预编译 wheel：
	// 用户机器多半没有 MSVC，走源码编译必然失败。
	var extra []string
	if pkg == "lzfse" {
		extra = append(extra, "--only-binary", ":all:")
	}

	sources := []struct {
		name string
		args []string
	}{
		{"阿里云镜像", []string{"-i", "https://mirrors.aliyun.com/pypi/simple/", "--trusted-host", "mirrors.aliyun.com"}},
		{"官方 PyPI", []string{"-i", "https://pypi.org/simple/"}},
	}

	for i, src := range sources {
		args := append([]string{"-m", "pip", "install", pkg}, extra...)
		args = append(args, src.args...)
		r := a.runCommandTimeout(300*time.Second, py, args...)
		if r.ExitCode == 0 {
			a.log.Ok(pkg + " 安装完成（" + src.name + "）")
			return true
		}
		next := "换官方 PyPI 再试"
		if i == len(sources)-1 {
			next = "两个源都失败，需要手动装"
		}
		a.log.Warn(fmt.Sprintf("%s装 %s 失败（exit %d），%s", src.name, pkg, r.ExitCode, next))
		// 打最后 12 行，足够看出是网络、找不到 matching distribution、还是权限问题
		lines := strings.Split(strings.TrimSpace(r.Combined), "\n")
		if len(lines) > 12 {
			lines = lines[len(lines)-12:]
		}
		for _, l := range lines {
			if s := strings.TrimSpace(l); s != "" {
				a.log.Note("  " + s)
			}
		}
	}

	a.log.Note("可以手动执行：" + filepath.Base(py) + " -m pip install " + pkg)
	return false
}

// envOrder 固定显示顺序，避免 map 迭代顺序每次都不同
var envOrder = []string{"Python", "7-Zip", "adb", "fastboot", "cryptography", "LZFSE"}

// refreshEnvPath 把 Machine + User 的 PATH 合到进程里（对应 PS1 开头那两行）
func (a *App) refreshEnvPath() {
	cur := os.Getenv("PATH")
	var extra []string
	for _, k := range []string{"ProgramFiles", "ProgramFiles(x86)", "LOCALAPPDATA"} {
		if v := os.Getenv(k); v != "" {
			extra = append(extra, v)
		}
	}
	// 常见 7-Zip 安装目录
	extra = append(extra, `C:\Program Files\7-Zip`)
	path := cur
	for _, d := range extra {
		if d == "" || !strings.Contains(path, d) {
			path = path + string(os.PathListSeparator) + d
		}
	}
	_ = os.Setenv("PATH", path)
}

// dmgsReady 三个 IPSW dmg 是否都已落盘。
// 都已就绪时用不到解密（aea.py / lzfse / cryptography 都可以跳过）。
func (a *App) dmgsReady() bool {
	for _, n := range []string{"os.dmg", "systemos.dmg", "appos.dmg"} {
		if !fileNonEmpty(filepath.Join(a.cfg.RelDir, "ipsw", n)) {
			return false
		}
	}
	return true
}

func (a *App) checkEnv() map[string]EnvItem {
	r := map[string]EnvItem{}
	// python：找到后把它所在目录插进 PATH，子进程也能用
	py := a.findPython()
	if py != "" {
		dir := filepath.Dir(py)
		if p := os.Getenv("PATH"); !strings.Contains(p, dir) {
			_ = os.Setenv("PATH", dir+string(os.PathListSeparator)+p)
		}
		r["Python"] = EnvItem{Ok: true, Detail: py}
	} else {
		r["Python"] = EnvItem{Ok: false, Detail: "未找到 3.10+（商店别名不算）", Fix: "winget install Python.Python.3.12"}
	}
	// 7z
	if p := find7z(); p != "" {
		r["7-Zip"] = EnvItem{Ok: true, Detail: p}
	} else {
		r["7-Zip"] = EnvItem{Ok: false, Detail: "不在 PATH（需 >= 23）", Fix: "winget install 7zip.7zip"}
	}
	// adb / fastboot：先看 PATH，再扫本地常见位置。
	// 很多用户其实装过 platform-tools，只是没进 PATH；
	// 而 winget 的 Google 包从 dl.google.com 拉，国内基本下不动。
	ptDir := ""
	if adbPath := findPlatformTools(); adbPath != "" {
		ptDir = filepath.Dir(adbPath)
		if p := os.Getenv("PATH"); !strings.Contains(strings.ToLower(p), strings.ToLower(ptDir)) {
			_ = os.Setenv("PATH", ptDir+string(os.PathListSeparator)+p)
			a.log.Note("在 " + ptDir + " 找到 platform-tools，已临时加进 PATH")
		}
	}
	bothOK := true
	for _, tool := range []string{"adb", "fastboot"} {
		if p, err := exec.LookPath(tool); err == nil {
			r[tool] = EnvItem{Ok: true, Detail: p}
		} else {
			detail := "不在 PATH"
			if ptDir != "" {
				detail = "在 " + ptDir + "，但没有 " + tool + ".exe"
			}
			r[tool] = EnvItem{Ok: false, Detail: detail, Fix: "winget install Google.PlatformTools"}
			bothOK = false
		}
	}
	// 两个都在时顺手起一下 adb server（对应 PS1 的 & adb start-server）
	if bothOK {
		_ = a.runCommandTimeout(15*time.Second, "adb", "start-server")
	}
	// cryptography（Python 模块，用 -c import 探测）
	// 解密 IPSW 的 aea.py 顶部就 import cryptography，所以缺了它部署一定卡在
	// 「准备 iOS 系统镜像」。只有三个 dmg 都已就绪（用不到解密）时才算可选。
	haveDmg := a.dmgsReady()
	if py != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		cryp := hideWindow(exec.CommandContext(ctx, py, "-c", "import cryptography"))
		err := cryp.Run()
		cancel()
		if err == nil {
			r["cryptography"] = EnvItem{Ok: true, Detail: "已安装"}
		} else {
			r["cryptography"] = EnvItem{Ok: false, Detail: "未安装", Fix: "pip install cryptography", Optional: haveDmg}
		}
	} else {
		r["cryptography"] = EnvItem{Ok: false, Detail: "无 Python", Optional: haveDmg}
	}
	// LZFSE：包里自带 lzfse.dll + sitecustomize.py 时挂 PYTHONPATH 给 aea.py 用
	r["LZFSE"] = a.checkLzfse(py)
	return r
}

// checkLzfse 对应 PS1 里那段 lzfse.dll / sitecustomize.py 的处理
func (a *App) checkLzfse(py string) EnvItem {
	toolkit := ""
	for _, d := range []string{a.cfg.WorkDir, filepath.Join(a.cfg.WorkDir, "toolkit")} {
		shim := filepath.Join(d, "sitecustomize.py")
		dll := filepath.Join(d, "lzfse.dll")
		if fileNonEmpty(shim) && fileNonEmpty(dll) {
			toolkit = d
			break
		}
	}
	if toolkit != "" {
		pp := os.Getenv("PYTHONPATH")
		if !strings.Contains(pp, toolkit) {
			if pp == "" {
				_ = os.Setenv("PYTHONPATH", toolkit)
			} else {
				_ = os.Setenv("PYTHONPATH", toolkit+string(os.PathListSeparator)+pp)
			}
		}
	}
	haveDmg := a.dmgsReady()
	if py == "" {
		if haveDmg {
			return EnvItem{Ok: true, Detail: "无 Python，但 dmg 已就绪，用不到", Optional: true}
		}
		return EnvItem{Ok: false, Detail: "无 Python", Optional: true}
	}
	// 优先用内置的 lzfse 扩展：随包解包，不依赖网络、pip 和系统 DLL。
	// aea.py 的补丁会优先 import lzfse，所以这里 import 成功就够了。
	if ok, detail := a.haveLzfseExt(); ok {
		return EnvItem{Ok: true, Detail: detail, Optional: true}
	}

	// 内置不行时，看用户是不是自己装过 Python 包
	if py != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		pkgCmd := hideWindow(exec.CommandContext(ctx, py, "-c", "import lzfse;print('ok')"))
		if out, err := pkgCmd.Output(); err == nil && strings.Contains(string(out), "ok") {
			return EnvItem{Ok: true, Detail: "Python lzfse 包已安装", Optional: true}
		}
	}

	if haveDmg {
		return EnvItem{Ok: true, Detail: "不可用，但 dmg 已就绪，用不到", Optional: true}
	}
	// 没有 dmg 就必须可用：解密 IPSW 没有它跑不了，不是可选项
	return EnvItem{
		Ok:       false,
		Detail:   "不可用（解密 IPSW 必需）",
		Fix:      "确认 Python 是 3.9–3.15 的 64 位版本；仍失败可 pip install lzfse",
		Optional: false,
	}
}

// requireEnvReady 只读诊断用：缺必需组件就拦住（对应 Invoke-EnvCheck -NoInstall）
func (a *App) requireEnvReady() error {
	a.refreshEnvPath()
	items := a.checkEnv()
	bad := a.missingRequired(items)
	if len(bad) > 0 {
		a.log.Err("这个诊断需要以下组件，当前环境缺：")
		for _, k := range bad {
			a.log.Note(fmt.Sprintf("  %s（%s）", k, items[k].Detail))
		}
		a.log.Note("可以装好再跑；或者点「一键部署环境（自动补齐）」。")
		return fmt.Errorf("环境不完整")
	}
	return nil
}

// ensureEnvForInstall 完整部署前的环境闸口：缺项就地问要不要自动补齐
// （对应 PS1 在 Start-Install 开头那段 Step-Environment + Y/n）
func (a *App) ensureEnvForInstall() error {
	a.refreshEnvPath()
	items := a.checkEnv()
	if len(a.missingRequired(items)) == 0 {
		return nil
	}
	a.log.Warn("环境不完整，先补齐再部署。")
	a.showEnvTable(items)
	if err := a.stepEnvironment(true); err != nil {
		return err
	}
	// 补齐后再确认一次，还缺就明确停下
	items = a.checkEnv()
	if bad := a.missingRequired(items); len(bad) > 0 {
		return fmt.Errorf("环境仍缺 %s，未开始任何刷写操作。补齐后重开窗口再跑。", strings.Join(bad, "、"))
	}
	return nil
}

// ===== 文案展示（对应 Show-Disclaimer / Show-CapabilityWarning / Show-BootInstructions）=====

func (a *App) showDisclaimer() {
	a.log.Section("免责声明与开源致谢")
	for _, l := range []string{
		"本工具永久免费开源，严禁商用。付费买到的都是被骗。",
		"刷机有风险，操作前请自行备份数据，风险自负。",
		"底层引导链 / XNU 移植 / 固件解包逻辑均来自原作者仓库。",
		"iola1999/hackios-redmi-k90-annibale —— 请去点 Star。",
		"Windows 适配与防呆封装：酷安 @bbjklk。",
	} {
		a.log.Line("  " + l)
	}
}

func (a *App) showCapabilityWarning() {
	W := 72
	bar := "  " + strings.Repeat("=", W)
	a.log.Emit("", ColorDefault)
	a.log.Emit(bar, ColorYellow)
	a.log.Emit("   动手之前，先看清这台机器跑 iOS v0.3.3 的实际状态", ColorYellow)
	a.log.Emit(bar, ColorYellow)
	a.log.Emit("", ColorDefault)
	a.log.Emit("   还不能用", ColorWhite)
	for _, x := range []string{
		"没有声音：扬声器、耳机都不行（上游 release notes 未提修复）",
		"蓝牙音频仍在开发中（配对可用）",
		"卫星定位、前摄人像模式仍在开发中",
		"方向、计步、光感、接近传感器在 iOS 里读不到样本",
	} {
		a.log.Emit("     · "+x, ColorDarkGray)
	}
	a.log.Emit("", ColorDefault)
	a.log.Emit("   能用但有毛病", ColorWhite)
	for _, x := range []string{
		"Wi-Fi 可用。注意：v0.3.x 默认启动参数又没有 wifi=1，本工具合成时自动补上",
		"蜂窝数据 / 通话 / 短信：v0.3.0 起打通（上游测试机无 SIM 卡，未复测）",
		"隔空投送、屏幕镜像（投屏到 Mac）可用",
		"触觉有层次了：底部上滑进多任务、长按图标、开关、键盘（键盘反馈要在设置里打开）",
		"插拔充电线 1 秒内更新电池图标与充电状态",
		"开机 logo 撤下后锁屏保持点亮，顶部常驻灵动岛药丸",
		"Safari 能开，多标签概览偶有局部显示异常",
		"设置里搜索页在键盘区域拖动会明显卡顿",
		"桌面天气小组件显示「天气不可用」",
	} {
		a.log.Emit("     · "+x, ColorDarkGray)
	}
	a.log.Emit("", ColorDefault)
	a.log.Emit("   体验与代价", ColorWhite)
	// 分区数字不写死：系统盘固定 16 GiB，数据盘在部署时可自选，默认推荐 32 GiB。
	for _, x := range []string{
		"开机要等几分钟；动画比真机粗糙，控制中心转场约 71 帧、App 回桌面约 69 帧",
		"切掉的空间 = 16 GiB 系统盘 + 自选数据盘。数据盘推荐 32 GiB，安卓那边不会丢太多",
		"数据盘给得越大，安卓可用空间越小；部署时会问一次，也可以命令行 --var-gib 指定",
		"改写 GPT、在线缩容 /data，全程约 1~2 小时",
		"iOS 里重启可能落到 fastboot，需要工具拉一把",
		"拔数据线时偶发整机复位（上游已知问题，原因未查明，与内核 panic 无关）",
		"温控放宽后机身温度比上一版高：42°C 开始限频，45°C 降到最低档",
		"上游这版只做过单机验证，发布镜像本身没有做功能复测",
	} {
		a.log.Emit("     · "+x, ColorDarkGray)
	}
	a.log.Emit("", ColorDefault)
	a.log.Emit(bar, ColorYellow)
	a.log.Emit("", ColorDefault)
}

func (a *App) showBootInstructions() {
	a.log.Big("I M P O R T A N T", "BOOT WITH USB UNPLUGGED", "or the loader waits for the host", "")
	a.log.Emit("     ✔ 进 iOS    ：拔线 → 按电源键 → 5 秒后自动进入", ColorGreen)
	a.log.Emit("     ✔ 回安卓    ：手机里五指同时按住 1.5 秒 → 菜单选 Boot Android", ColorGreen)
	a.log.Emit("     ✔ 再进 iOS  ：su -c 'bootctl set-active-boot-slot 1 && reboot'", ColorGreen)
	a.log.Emit("", ColorDefault)
	a.log.Emit("     ⚠ 从 iOS 回安卓若停在 fastboot：", ColorRed)
	a.log.Emit("         fastboot set_active a && fastboot reboot", ColorRed)
	a.log.Emit("     ⚠ 拔数据线时偶发整机复位（上游已知问题），重启后回到菜单重选即可", ColorRed)
	a.log.Emit("     ⚠ 澎湃完整包 OTA 会覆盖 loader 槽位，更新后要重刷 boot-ios.img", ColorRed)
	a.log.Emit("     ⚠ 进 iOS 前务必拔线：插着线时 loader 会停在 WAITING FOR HOST，不会自动进系统", ColorRed)
	a.log.Emit("", ColorDefault)
}

// ===== 清理缓存（对应 Clear-CacheResidue）=====

func (a *App) clearCacheResidue(preview bool) {
	keep := map[string]bool{
		"ipsw": true, "backup": true, "toolkit": true, "patches": true,
		"hackios-k90-" + a.cfg.Release.Ver: true,
	}
	exts := map[string]bool{".part": true, ".tmp": true, ".probe": true}

	var files []string
	var total int64
	_ = filepath.Walk(a.cfg.WorkDir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() { return nil }
		rel, e := filepath.Rel(a.cfg.WorkDir, path)
		if e != nil { return nil }
		top := strings.Split(rel, string(os.PathSeparator))[0]
		if keep[top] { return nil }
		if exts[strings.ToLower(filepath.Ext(path))] {
			files = append(files, rel)
			total += info.Size()
		}
		return nil
	})
	// 7 天前的旧日志
	var logs []string
	if entries, err := os.ReadDir(a.cfg.LogDir); err == nil {
		cutoff := time.Now().Add(-7 * 24 * time.Hour)
		for _, e := range entries {
			if e.IsDir() { continue }
			if info, err := e.Info(); err == nil && info.ModTime().Before(cutoff) {
				logs = append(logs, e.Name())
				total += info.Size()
			}
		}
	}

	a.log.Emit("", ColorDefault)
	if preview {
		a.log.Step("预览：以下文件会被删除（不会真的删）")
	} else {
		a.log.Step("清理缓存")
	}
	if len(files) == 0 && len(logs) == 0 {
		a.log.Ok("没有需要清理的东西，干净得可以照镜子")
		return
	}
	sizeText := humanSize(total)
	for _, f := range files {
		a.log.Note("  " + f)
		if !preview { _ = os.Remove(filepath.Join(a.cfg.WorkDir, f)) }
	}
	for _, l := range logs {
		a.log.Note("  logs\\" + l)
		if !preview { _ = os.Remove(filepath.Join(a.cfg.LogDir, l)) }
	}
	a.log.Emit("", ColorDefault)
	if preview {
		a.log.Ok(fmt.Sprintf("可以清出 %s，共 %d 个文件（%d 临时 + %d 旧日志）", sizeText, len(files)+len(logs), len(files), len(logs)))
	} else {
		a.log.Ok(fmt.Sprintf("已清理 %s —— %d 个临时文件、%d 个旧日志", sizeText, len(files), len(logs)))
		a.log.Note("保留了 ipsw\\、hackios-k90-*、backup\\")
	}
}

func humanSize(b int64) string {
	if b >= 1<<30 { return fmt.Sprintf("%.2f GB", float64(b)/(1<<30)) }
	if b >= 1<<20 { return fmt.Sprintf("%.1f MB", float64(b)/(1<<20)) }
	return fmt.Sprintf("%.0f KB", float64(b)/(1<<10))
}