package backend

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
)

// 工具版本信息
//
// 版本号规则（沿用 PowerShell 版的约定，阈值从低到高，越往上动得越少）：
//
//	微调（文案、提示语）          → 版本号不动，只变构建号
//	小修（单点校验、行为调整）    → 2.4.1 -> 2.4.2
//	中修（功能、流程）            → 2.4   -> 2.5
//	大改（根因、重构、上游版本）  → 2.x   -> 3.0
//
// 构建号 = exe 自身 SHA-256 前 8 位，内容一变它跟着变，
// 所以同一个版本号的两个包也能分清（v2.2+9d32e72e 与 v2.2+b5de79c0）。
//
// 每次发版必须同步：这里的 ToolVer、GitHub 的 tag、Release 标题三者一致。
const (
	ToolVer = "4.1.0"
)

var WhatNew = []string{
	// ———— v4.1.0（7-Zip 直下 + 恢复 GPT 扩容 + 上游版本可选）————
	"7-Zip 支持国内直下：官方安装包静默安装，winget 连不上时也能补上。",
	"cryptography 改为必需项：缺了在环境检查就拦下并自动 pip 安装，不再等下载完 8 GB 才报错。",
	"修：恢复原厂 GPT 后 /data 容量没扩回。重启后自动检查，没扩回就扩回原厂大小。",
	"部署时可选择上游版本：v0.3.3（正式版）或 v0.3.4-rpmb.1（测试包，修基带掉线，未上机验证）。",
	// ———— v4.0.0（跟随上游 v0.3.3）————
	"跟随上游到 v0.3.3：蜂窝数据 / 通话 / 短信、隔空投送、屏幕镜像、PiliPlus 修复、温控放宽。",
	"适配 v0.3.3 的默认启动参数：上游把 wifi 锚点换成了 wifi_awdl=1，wifi=1 仍由本工具注入。",
	"v0.3.3 的 assemble.py 参数、校验结构、分区默认布局与 v0.2.8 一致，无需重新分区。",
	// ———— v3.3.0（假回锁识别 + 前端重构）————
	"新增假回锁识别：官改包把 flash.locked 伪装成 1 时，能区分「真回锁」和「假回锁」，体检报告和部署日志都会明确说明。",
	"没 root 现在在部署最前面就拦下并说清原因，不再放行到中途才失败。",
	"日志区重做：支持搜索、按等级筛选、一键复制，每条带时间戳和等级标签。",
	"设备状态栏移到顶部，型号加粗、参数弱化，电量换成动态电池图标。",
	"无日志时显示空状态提示，小窗口下侧栏和留白自动收窄。",
	// ———— v3.2.1（三个会导致刷错分区/假报成功的严重缺陷）————
	"修：续接部署必定崩溃。上次卡在「写入 iOS 系统盘」后再续接，会因分区规划丢失而空指针，崩在最危险的一步。",
	"修：自定义数据盘容量不生效。选了 32 GiB 实际仍按上游默认 104 GiB 分区，安卓侧白白多被切走 70+ GiB。",
	"修：合成失败被当成成功。改过固件重跑时，会静默刷入上一版内核，且回读校验也会通过。",
	"修：GPT / 系统盘写入失败漏判。权限不足时日志仍打「已写入」，随后继续往旧布局写 15 GB。",
	"修：13 处「拒绝执行却报告跑完了」。没做成的事现在会明确显示失败，不再绿字骗人。",
	"新增 23 个单元测试，覆盖续接、数据盘容量、写入判定三块。",
	// ———— v3.2 ————
	"新增「续接当前部署」：中断后从上次的节点继续，不用从头再跑 1~2 小时。",
	"环境补齐新增国内镜像直下：Python 走华为云/阿里云，adb 走腾讯云，只下缺的那个。",
	// ———— v3.1 ————
	"环境补齐改为先扫本地：已装过 platform-tools 但没进 PATH 的，现在能自动找到。",
	"winget 装不上时给手动方案（PlatformTools 走 dl.google.com，国内经常不通）。",
	// ———— v3.0 ————
	"跟随上游到 v0.2.8：默认启动参数已内置 wifi=1，并新增基带参数 modem=3 bb=1。",
	"v0.2.8 的 release 校验结构变了（去掉了 PATCHED 机制），豁免逻辑重新适配了两种写法。",
	"补上 mkpayload.py 的 os.fchmod 补丁：Windows 没有这个函数，合成会崩在写 payload。",
	"补上 mkapfs.py 的进程池补丁：Windows 的 spawn 会让子进程在导入阶段崩，改用线程池。",
	// ———— v2.2 ————
	"内置各 Python 版本的 lzfse 扩展：解密 IPSW 不再依赖 pip、镜像源和系统 DLL。",
	"修：读不到出厂 Wi-Fi MAC 导致合成中断（ethtool 需要 root，另加 sysfs / persist 两路回退）。",
	"拒绝随机化 MAC（首字节 U/L 位为 1），避免 iOS 用假地址连不上路由器里绑定的那条记录。",
	"修：adb 设备掉线被误报成「/data 不是 F2FS」，现在能识别掉线并自动重置设备选择。",
	"中止现在真正杀掉整棵进程树（taskkill /T）：IPSW 下载、解密、合成、建数据卷都能中断。",
	"二进制备份改为流式落盘，Full 模式备份大分区不再把整个镜像读进内存。",
	// ———— 能力说明 ————
	"完整部署链路：ipsw 下载解密、固件采集、boot 合成、分区改写、数据卷建立、刷入 loader。",
	"二进制分区读取走 exec-out，不做换行改写，回读校验才准。",
	"验屏闸门：只 boot loader-shell.img，必须输入 SAW MENU 才继续。",
	"备份清单：默认 18 个关键分区，Full 模式枚举全部 ≤2 GiB 分区。",
	"多设备保护：多台时只认 annibale，所有 adb/fastboot 自动带 -s。",
	"只使用内置表里验证过的上游版本；上游发新版只提示，不自动跟随。",
	"Go + Wails 单文件 exe，双击即用，不需要装任何运行时。",
}

// 三个 dmg 的 SHA-256（对应 $DmgSha）
var DmgSha = map[string]string{
	"os.dmg":       "6fd8b6cfea6cdca8b3ef6e6e5847cd12f7a301207cd8c31b1877600d3dfcb2e7",
	"systemos.dmg": "48f22bc4e265db11d42f5604f36e77cbac94b5ab372ecf9dceb88079a1aa346d",
	"appos.dmg":    "a2feda1141c5ee58eb0fd75660b95a3ba69b52c95f2ecf2eaa2dc4a14bf7ec2b",
}

// GitHub 国内镜像（对应 $Mirrors）
var Mirrors = []string{
	"https://ghproxy.net/",
	"https://ghfast.top/",
	"",
}

// 已知 release 版本表（对应 $KnownReleases）
type Release struct {
	Ver   string
	Name  string
	Sha   string
	Repo  string
}

var KnownReleases = map[string]Release{
	"v0.2.6": {Ver: "v0.2.6", Name: "hackios-k90-v0.2.6.tar.gz", Sha: "6e640687d41e47375c0d59ca9acf88ab4fc57027972e91c0d16a0646963ea82f", Repo: "https://github.com/iola1999/hackios-redmi-k90-annibale/releases/download"},
	"v0.2.8": {Ver: "v0.2.8", Name: "hackios-k90-v0.2.8.tar.gz", Sha: "6d2ff0a79496c416f20988cc7bc3f4724e2dfc869ff1c42d6b18ab03a0a26b9f", Repo: "https://github.com/iola1999/hackios-redmi-k90-annibale/releases/download"},
	"v0.3.3": {Ver: "v0.3.3", Name: "hackios-k90-v0.3.3.tar.gz", Sha: "36473ba7ed2378e469b626275d6bad522e32902cb2c8ec5324136759abb61d79", Repo: "https://github.com/iola1999/hackios-redmi-k90-annibale/releases/download"},
	// v0.3.4-rpmb.1 是上游的 pre-release 测试包（修 #20 基带掉线，作者注明未上机验证）。
	// 默认不选它；部署时可在版本选择里切过去尝鲜。
	"v0.3.4-rpmb.1": {Ver: "v0.3.4-rpmb.1", Name: "hackios-k90-v0.3.4-rpmb.1.tar.gz", Sha: "3724216735c0bf578a35101eaa22c9b3453a1c95201ee22cd0c397bdf0d54a34", Repo: "https://github.com/iola1999/hackios-redmi-k90-annibale/releases/download"},
}

// LatestReleaseVer 默认使用的上游版本。
//
// v0.3.3 相对 v0.2.8：
//   - DEFAULT_CMDLINE 去掉了 wifi_mlo/wifi_station，换成 wifi_awdl=1；
//     wifi=1 仍需本工具注入（wifi.plist 要求），锚点走 wifi_awdl=1
//   - 新增基带/蜂窝参数 ipa_data=1 bb_sim_activation=1，modem_no_wds 改为 0
//   - assemble.py 参数、校验结构、carve 默认布局（16+104 GiB + darwin_nvram）不变
//   - mkapfs.py 仍用 ProcessPoolExecutor，Windows 线程池补丁照旧
//
// v0.2.6 / v0.2.8 保留在表里，方便回退到已知可用的旧版本。
const LatestReleaseVer = "v0.3.3"

// 分区布局常量（对应 $Carve）
type CarveLayout struct {
	RootGiB  int
	VarGiB   int
	HasNvram bool
}

// 默认分区布局：系统盘固定 16 GiB；数据盘可自定义，默认推荐 32 GiB。
// 上游 v0.2.6 的 carve 工具默认给 104 GiB，但数据盘越大，安卓那边被切走的就越多，
// 32 GiB 对 iOS 日常使用足够，还能给安卓多留下几十 GiB。
var DefaultCarve = CarveLayout{RootGiB: 16, VarGiB: 32, HasNvram: true}

// getCarveLayout 等价 Get-CarveLayout：从 release 里的 carve 工具探测真实布局，
// 不写死常量。上游以后改默认值也能跟上，旧版本（无 darwin_nvram）按 32 GiB 处理。
func (a *App) getCarveLayout() CarveLayout {
	layout := CarveLayout{RootGiB: 16, VarGiB: 32, HasNvram: false}
	tool := filepath.Join(a.cfg.RelDir, "hackios-xnu-kernel", "tools", "userdata-dual-carve.py")
	data, err := os.ReadFile(tool)
	if err != nil {
		if rel := KnownReleases[a.cfg.Release.Ver]; rel.Ver != "" {
			// release 还没解包时退回内置默认
			return DefaultCarve
		}
		return DefaultCarve
	}
	src := string(data)
	if reNvramName.MatchString(src) || strings.Contains(src, "split.nvram") {
		layout.HasNvram = true
	}
	if m := reRootGibDefault.FindStringSubmatch(src); len(m) > 1 {
		if v, e := strconv.Atoi(m[1]); e == nil {
			layout.RootGiB = v
		}
	}
	if m := reVarGibDefault.FindStringSubmatch(src); len(m) > 1 {
		if v, e := strconv.Atoi(m[1]); e == nil {
			layout.VarGiB = v
		}
	}
	// 没有 nvram 的旧版本，实际部署值是 32 GiB（v0.1.x）
	if !layout.HasNvram {
		layout.VarGiB = 32
	}
	return layout
}

var (
	reNvramName     = regexp.MustCompile(`NVRAM_NAME\s*=`)
	reRootGibDefault = regexp.MustCompile(`--root-gib'[^\r\n]*default\s*=\s*(\d+)`)
	reVarGibDefault  = regexp.MustCompile(`--var-gib'[^\r\n]*default\s*=\s*(\d+)`)
)

// Config 保存运行时路径与配置（对应 hackios.ps1 的路径初始化区）
type Config struct {
	WorkDir    string
	BackupDir  string
	CarveDir   string
	LogDir     string
	BundleDir  string
	RelDir     string
	Release    Release
	Carve      CarveLayout
	// CarveChosen 表示 Carve 里的容量是「用户明确选定的」，而不是上游默认值。
	//
	// 为什么需要这个标记：DefaultCarve 是 16+32，用户也完全可能就选 32，
	// 光看数值分不出「没选过」和「选了 32」。而 stepPlan 需要在
	// 「跟着上游默认走」和「用用户选的」之间做选择，必须有明确信号。
	CarveChosen  bool
	SkipDownload bool
	BackupFull   bool
	DryRun       bool
	ToolBuild    string
	// VarGiBOverride 命令行指定的数据盘容量（0 = 没指定，部署时问一次）
	VarGiBOverride int
	// NewerUpstream 上游有更新版本但本工具还没适配时的版本号（仅用于提示）
	NewerUpstream string
}

// NewConfig 初始化路径（等价 hackios.ps1 line 163-185）
func NewConfig(workDir string) (*Config, error) {
	if workDir == "" {
		exe, err := os.Executable()
		if err != nil {
			return nil, err
		}
		workDir = filepath.Dir(exe)
	}
	abs, err := filepath.Abs(workDir)
	if err != nil {
		return nil, err
	}
	// 版本策略：只用白名单里验证过的版本；上游有新版只提示不自动跟。
	rel, notice := resolveRelease()
	// 用户上次在部署时选过的上游版本优先（只认白名单里的）。
	// 选了测试包时清掉「上游已发布 xxx」提示，避免自相矛盾。
	if v := loadReleaseChoice(); v != "" && v != rel.Ver {
		if r, ok := KnownReleases[v]; ok {
			rel = r
			notice = nil
		}
	}
	c := &Config{
		WorkDir:   filepath.Clean(abs),
		BackupDir: filepath.Join(abs, "backup"),
		CarveDir:  filepath.Join(abs, "carve"),
		LogDir:    filepath.Join(abs, "logs"),
		BundleDir: filepath.Join(abs, "error_logs"),
		Carve:     DefaultCarve,
		Release:   rel,
	}
	if notice != nil {
		c.NewerUpstream = notice.Latest
	}
	for _, d := range []string{c.BackupDir, c.CarveDir, c.LogDir, c.BundleDir} {
		if err := os.MkdirAll(d, 0755); err != nil {
			return nil, err
		}
	}
	c.RelDir = filepath.Join(c.WorkDir, "hackios-k90-"+c.Release.Ver)

	// 构建号 = 工具自身 SHA-256 前 8 位（对应 $ToolBuild）
	if exe, err := os.Executable(); err == nil {
		if h, err := sha256File(exe); err == nil {
			c.ToolBuild = h[:8]
		}
	}
	if c.ToolBuild == "" {
		c.ToolBuild = "unknown"
	}
	return c, nil
}

// ToolVerFull 返回 v2.1+xxxxxxxx（与 GitHub Release 的 tag 对齐）
func (c *Config) ToolVerFull() string {
	return "v" + ToolVer + "+" + c.ToolBuild
}

// sha256File 计算文件 SHA-256，返回小写十六进制
func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := copySafe(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Platform 返回运行平台描述（用于诊断报告）
func Platform() string {
	return runtime.GOOS + "/" + runtime.GOARCH
}