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

// 工具版本信息（对应 hackios.ps1 的 $ToolVer / $ToolVerFull / $WhatNew）
const (
	ToolVer = "5.1"
)

var WhatNew = []string{
	"只支持上游 v0.2.6（不再内置旧版本，体积和误操作面都更小）。",
	"补全完整部署链路：ipsw 下载解密、固件采集、boot 合成真正接通。",
	"新增出厂 Wi-Fi MAC 采集（v0.2.3 起上游要求，合成必需）。",
	"自动注入 wifi=1 启动参数：上游 v0.2.6 默认缺失，不补则 iOS 搜不到任何 Wi-Fi。",
	"启动时查询上游最新版本，有新版自动跟随（查不到就用内置记录）。",
	"修：合成本身只跑了个空命令，参数从未传给 assemble.py。",
	"新增「一键部署环境」：缺 Python / 7-Zip / adb / fastboot 会问一句即自动 winget 补齐。",
	"移植回 PS1 的固件比对全流程：读 manifest、逐项比对、对比基线、保存/导出哈希。",
	"移植回 PS1 的安全语义：二进制走 exec-out 不做换行改写。",
	"移植回 PS1 的验屏闸门：只 boot loader-shell.img，必须输入 SAW MENU。",
	"移植回 PS1 的备份清单：默认 18 个关键分区，Full 模式枚举全部 ≤2 GiB 分区。",
	"移植回 PS1 的多设备保护：多台时只认 annibale，所有 adb/fastboot 带 -s。",
	"中止按钮现在真杀子进程；轮询改轻量，任务跑时不碰设备。",
	"错误包补回控制台记录 / dmesg / logcat / tombstones。",
	"Go + Wails 单文件 exe，无 VBS / 无 PowerShell 前端。",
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
}

// LatestReleaseVer 当前唯一支持的版本（只保留最新，不再内置旧版）
const LatestReleaseVer = "v0.2.6"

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
	SkipDownload bool
	BackupFull   bool
	DryRun       bool
	ToolBuild    string
	// VarGiBOverride 命令行指定的数据盘容量（0 = 没指定，部署时问一次）
	VarGiBOverride int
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
	// 先取内置默认，再尝试跟随上游（失败就用内置，不阻塞）
	rel := KnownReleases[LatestReleaseVer]
	if up, ok := fetchUpstreamRelease(); ok {
		rel = up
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

// ToolVerFull 返回 v5.0+xxxxxxxx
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