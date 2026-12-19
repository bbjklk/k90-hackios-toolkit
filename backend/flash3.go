package backend

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ============================================================================
//  完整部署流程 —— 等价 Start-Install + Step-Download/Verify/Unpack/Ipsw/Firmware/Assemble/SmokeTest/Backup
//  外部 Python 工具链原样调用（不重写），只替换编排层。
// ============================================================================

// runNode 等价 Invoke-Node：跑一个阶段，失败就停
func (a *App) runNode(name string, fn func() error) error {
	// 每个阶段开始前先看中止标记：点过「中止」就不该再往下动手机
	if a.Aborted() {
		a.log.Warn("「" + name + "」开始前检测到已中止，流程停止。")
		return errAborted
	}
	// 断点续跑：上次已经跑完的节点直接跳过
	if a.deployShouldSkip(name) {
		a.progressTick(name, "上次已完成")
		a.log.Note("「" + name + "」上次已完成，跳过")
		return nil
	}
	a.progressTick(name, "")
	a.log.Step(name)
	if err := fn(); err != nil {
		if err == errAborted {
			a.log.Warn("「" + name + "」被中止。")
			a.deployMarkFailed(name, "用户中止")
			return errAborted
		}
		a.log.Err(fmt.Sprintf("「%s」失败：%s", name, fmtErr(err)))
		a.deployMarkFailed(name, fmtErr(err))
		a.printRecoveryHint(name)
		return fmt.Errorf("%s: %w", name, err)
	}
	if a.Aborted() {
		a.log.Warn("「" + name + "」结束时检测到已中止，流程停止。")
		return errAborted
	}
	// 只有真正跑完才记进度；失败或中止都不记，下次还要重试这一步
	a.deployMarkDone(name)
	return nil
}

// stepDownload 等价 Step-Download
func (a *App) stepDownload(ctx context.Context) (string, error) {
	// PS1 的 Step-Download 找不到文件时先试硬链接/复制，再走镜像回退下载
	tar := filepath.Join(a.cfg.WorkDir, a.cfg.Release.Name)
	if a.Aborted() { return "", errAborted }
	if _, err := os.Stat(tar); err == nil && !a.cfg.SkipDownload {
		a.log.Note("已存在，跳过下载（校验在下一步）")
		return tar, nil
	}
	if a.cfg.SkipDownload { a.log.Note("按参数跳过下载"); return tar, nil }
	existing := a.findExistingRelease(a.cfg.Release.Name, a.cfg.Release.Sha)
	if existing != "" && existing != tar {
		a.log.Ok("发现已有 release：" + existing)
		if err := os.Link(existing, tar); err == nil {
			a.log.Ok("已硬链接到工作目录（不复制、不占额外空间）")
		} else {
			data, err := os.ReadFile(existing)
			if err != nil { return "", err }
			if err := writeFileSafe(tar, data); err != nil { return "", err }
			a.log.Ok("已复制到工作目录")
		}
		a.rememberReleasePath(existing)
		return tar, nil
	}
	path := a.cfg.Release.Repo + "/" + a.cfg.Release.Ver + "/" + a.cfg.Release.Name
	if err := a.downloadWithMirrors(ctx, path, tar, a.cfg.Release.Name); err != nil { return "", err }
	a.rememberReleasePath(tar)
	return tar, nil
}

// stepVerify 等价 Step-Verify（解包前必须先校验：下载不完整或被篡改都在这里拦住）
func (a *App) stepVerify(tar string) error {
	if _, err := os.Stat(tar); err != nil {
		return fmt.Errorf("找不到下载文件：%s", tar)
	}
	a.log.Step("解包前校验 SHA-256")
	ok, got := verifySha256(tar, a.cfg.Release.Sha)
	a.log.Note("计算值：" + got)
	a.log.Note("官方值：" + a.cfg.Release.Sha)
	if !ok {
		return fmt.Errorf("SHA-256 不匹配。文件可能下载不完整或被篡改，已拒绝解包。")
	}
	a.log.Ok("校验通过，可以解包。")
	return nil
}

// stepVerifyDmg 校验三个 dmg（对应 $DmgSha）
func (a *App) stepVerifyDmg() error {
	badMap := a.verifyDmgs(filepath.Join(a.cfg.RelDir, "ipsw"))
	if len(badMap) > 0 {
		for name, got := range badMap {
			return fmt.Errorf("%s SHA-256 不符：got=%s want=%s", name, got, DmgSha[name])
		}
	}
	for name := range DmgSha {
		a.log.Ok(name + " 校验通过")
	}
	return nil
}

// stepUnpack 等价 Step-Unpack（7z 解压 tar.gz）
func (a *App) stepUnpack(tar string) error {
	if _, err := os.Stat(a.cfg.RelDir); err == nil {
		a.log.Note("已解包，跳过")
		return nil
	}
	// PS1 用 Windows 自带 tar（10+ 都有）。这里优先 tar.gz 用 tar，退回 7z。
	if p, err := exec.LookPath("tar"); err == nil {
		r := a.runCommand(p, "-xzf", tar, "-C", a.cfg.WorkDir)
		if r.ExitCode == 0 {
			if _, err := os.Stat(filepath.Join(a.cfg.RelDir, "manifest.json")); err != nil {
				return fmt.Errorf("解包后找不到 manifest.json")
			}
			a.log.Ok("已解包到 " + a.cfg.RelDir)
			return nil
		}
		a.log.Note("tar 解包失败（exit " + strconv.Itoa(r.ExitCode) + "），改用 7-Zip")
	}
	sevenz := find7z()
	if sevenz == "" {
		return fmt.Errorf("找不到解包工具：系统没有 tar，也没有 7-Zip（需 7-Zip 23+）")
	}
	r := a.runCommand(sevenz, "x", "-y", "-o"+a.cfg.WorkDir, tar)
	if r.ExitCode != 0 && !strings.Contains(r.Combined, "Everything is Ok") {
		a.log.Warn("7z 输出：" + strings.TrimSpace(r.Combined))
	}
	if _, err := os.Stat(filepath.Join(a.cfg.RelDir, "manifest.json")); err != nil {
		return fmt.Errorf("解包后找不到 manifest.json（解包可能不完整）")
	}
	a.log.Ok("解包完成：" + a.cfg.RelDir)
	return nil
}

func find7z() string {
	for _, n := range []string{"7z", "7zz", "7za"} {
		if p, err := exec.LookPath(n); err == nil { return p }
	}
	// 不在 PATH 时去常见安装目录找（对应 PS1 的 C:\Program Files\7-Zip）
	cands := []string{
		`C:\Program Files\7-Zip\7z.exe`,
		`C:\Program Files (x86)\7-Zip\7z.exe`,
	}
	if pf := os.Getenv("ProgramFiles"); pf != "" {
		cands = append(cands, filepath.Join(pf, "7-Zip", "7z.exe"))
	}
	if pf86 := os.Getenv("ProgramFiles(x86)"); pf86 != "" {
		cands = append(cands, filepath.Join(pf86, "7-Zip", "7z.exe"))
	}
	for _, p := range cands {
		if fileNonEmpty(p) { return p }
	}
	// winget 装的包在 WinGet\Packages 下带哈希后缀，只能通配
	if local := os.Getenv("LOCALAPPDATA"); local != "" {
		if matches, err := filepath.Glob(filepath.Join(local, "Microsoft", "WinGet", "Packages", `*7zip*\7z.exe`)); err == nil {
			for _, m := range matches {
				if fileNonEmpty(m) { return m }
			}
		}
	}
	// 便携版或用户自定义安装位置：扫常见盘符下的一两级目录
	roots := []string{`C:\`, `D:\`, `E:\`, `F:\`}
	suffixes := []string{
		`7-Zip\7z.exe`,
		`*\7-Zip\7z.exe`,
		`*\*\7-Zip\7z.exe`,
		`*7-Zip*\7z.exe`,
		`*\*7-Zip*\7z.exe`,
	}
	for _, root := range roots {
		for _, suf := range suffixes {
			matches, err := filepath.Glob(root + suf)
			if err != nil { continue }
			for _, m := range matches {
				if fileNonEmpty(m) { return m }
			}
		}
	}
	return ""
}

// dmgSpec 三个 dmg 的期望名与字节数（来自 release 的 manifest.json）
type dmgSpec struct {
	name string
	size int64
}

var wantDmgs = []dmgSpec{
	{"os.dmg", 9758048256},
	{"systemos.dmg", 5261754368},
	{"appos.dmg", 14680064},
}

// reuseIpswFromSiblings 从工作目录下其它 release 目录硬链接同名同大小的 dmg，
// 避免为了换个版本重下 10.4 GiB。硬链接失败退回复制。
func (a *App) reuseIpswFromSiblings(dst string, want []dmgSpec) int {
	dirs, _ := filepath.Glob(filepath.Join(a.cfg.WorkDir, "hackios-k90-v*"))
	n := 0
	for _, d := range dirs {
		if filepath.Clean(d) == filepath.Clean(a.cfg.RelDir) {
			continue
		}
		for _, w := range want {
			src := filepath.Join(d, "ipsw", w.name)
			to := filepath.Join(dst, w.name)
			if _, err := os.Stat(to); err == nil {
				continue
			}
			st, err := os.Stat(src)
			if err != nil || st.Size() != w.size {
				continue
			}
			if err := os.Link(src, to); err == nil {
				n++
				continue
			}
			if data, err := os.ReadFile(src); err == nil {
				if writeFileSafe(to, data) == nil {
					n++
				}
			}
		}
	}
	return n
}

// stepIpsw 等价 Step-Ipsw：准备三个 dmg（复用已有的、只补缺的、下完验内容）
// verifyDmgs 并行校验三个 dmg，返回不匹配的（文件名 -> 实际哈希）。
// 三个文件共 15 GiB，串行要读两遍；并行后受磁盘带宽限制，实际耗时约为原来的一半。
func (a *App) verifyDmgs(dir string) map[string]string {
	type res struct {
		name string
		got  string
		ok   bool
	}
	ch := make(chan res, len(DmgSha))
	for name, want := range DmgSha {
		go func(name, want string) {
			ok, got := verifySha256(filepath.Join(dir, name), want)
			ch <- res{name, got, ok}
		}(name, want)
	}
	bad := make(map[string]string, len(DmgSha))
	for i := 0; i < len(DmgSha); i++ {
		r := <-ch
		if !r.ok {
			bad[r.name] = r.got
		}
	}
	return bad
}

func (a *App) stepIpsw() error {
	py := a.findPython()
	if py == "" {
		return fmt.Errorf("找不到 Python")
	}
	asm := filepath.Join(a.cfg.RelDir, "tools", "release", "assemble.py")
	if _, err := os.Stat(asm); err != nil {
		return fmt.Errorf("找不到 assemble.py：%s", asm)
	}
	ipswDir := filepath.Join(a.cfg.RelDir, "ipsw")
	if err := os.MkdirAll(ipswDir, 0755); err != nil {
		return err
	}
	// 官方要求约 30 GB：10.4 GB 下载 + 15 GB 解密，再加镜像与临时文件。
	// 空间不够会在解密到一半失败，比一开始就拒绝更难受。
	if err := a.checkHostFreeSpace(30); err != nil {
		return err
	}

	// 解密 IPSW 前把 LZFSE 准备好：内置扩展解包到 _pyext 并加进 PYTHONPATH，
	// 再给 aea.py 打补丁让它优先 import——只装包不改 aea.py 是没用的，
	// 它默认走 ctypes 找系统 DLL，而 Windows 上常见的那个版本会解出错数据。
	if ok, detail := a.haveLzfseExt(); ok {
		a.log.Ok("LZFSE 已就绪（" + detail + "）")
	} else {
		a.log.Warn("LZFSE 不可用：" + detail + "，解密大概率失败")
	}
	if a.ensureLzfseImport() {
		a.log.Ok("aea.py 已改为优先使用 Python 的 lzfse 扩展")
	} else {
		a.log.Warn("aea.py 补丁没打上，可能仍在找系统 lzfse.dll")
	}

	// 现状判定：缺的、大小不对的
	needFetch := false
	var notes []string
	for _, d := range wantDmgs {
		p := filepath.Join(ipswDir, d.name)
		st, err := os.Stat(p)
		if err != nil {
			notes = append(notes, d.name+" 缺失")
			needFetch = true
			continue
		}
		if st.Size() != d.size {
			notes = append(notes, fmt.Sprintf("%s 大小 %d，应为 %d", d.name, st.Size(), d.size))
			needFetch = true
			// 0 字节或明显不完整的残file会让 aea.py 误以为「已存在」直接跳过解密，
			// 必须删掉，否则每次重跑都卡在同一个空文件上。
			if st.Size() == 0 {
				_ = os.Remove(p)
				notes = append(notes, "  ↑ 是 0 字节残留，已删除")
			}
		}
	}

	// 大小齐了还要验内容：手工放的、第三方解的都可能「大小对内容错」
	if !needFetch {
		// PS1 用 .verified 标记缓存「大小 + mtime」，命中的话这步不花时间；
		// 没标记才真读一遍（约 20 秒）。这里同样做。
		if a.dmgVerifiedFresh(ipswDir) {
			a.log.Ok("三个 dmg 已就绪（.verified 标记命中，跳过重算）")
			return nil
		}
		a.log.Note("三个 dmg 大小都匹配，正在校验内容…")
		badMap := a.verifyDmgs(ipswDir)
		for name, got := range badMap {
			short := got
			if len(short) > 16 {
				short = short[:16]
			}
			a.log.Warn(fmt.Sprintf("%s 内容不符（%s），将重新下载", name, short))
		}
		if len(badMap) == 0 {
			a.writeDmgVerified(ipswDir)
			a.log.Ok("三个 dmg 已就绪，内容校验通过")
			return nil
		}
		// 坏文件必须删，否则 assemble.py 会一直复用它
		for name := range DmgSha {
			os.Remove(filepath.Join(ipswDir, name))
		}
		os.Remove(dmgVerifiedPath(ipswDir))
		needFetch = true
		notes = append(notes, "内容不对，已清理")
	}

	for _, n := range notes {
		a.log.Note("  " + n)
	}

	// 先尝试从其它 release 目录复用，能省下大部分下载
	if n := a.reuseIpswFromSiblings(ipswDir, wantDmgs); n > 0 {
		a.log.Ok(fmt.Sprintf("从其它 release 目录复用了 %d 个 dmg（没有重复下载）", n))
	}

	// 复用后可能已经齐了，再判一次
	still := 0
	for _, d := range wantDmgs {
		st, err := os.Stat(filepath.Join(ipswDir, d.name))
		if err != nil || st.Size() != d.size {
			still++
		}
	}
	if still == 0 {
		a.log.Ok("三个 dmg 已齐（复用完成）")
		return nil
	}

	// 并行下载补丁（等价 Enable-ParallelDownload）
	if a.enableParallelDownload() {
		a.log.Note("下载已启用多线程分片（错位由内容校验兜底）")
	}

	a.log.Note(fmt.Sprintf("调用 assemble.py ipsw 下载并解密（还缺 %d 个，支持断点续传）", still))
	cmd := hideWindow(exec.Command(py, asm, "ipsw", ipswDir))
	cmd.Dir = a.cfg.RelDir
	cmd.Env = append(os.Environ(), "HACKIOS_ALLOW_PATCHED=1")
	// 走统一执行器：下载解密可能跑几十分钟，必须能在中止时被杀掉
	res := a.runCmdObj(cmd)
	out, err := res.Combined, res.Err
	for _, l := range strings.Split(out, "\n") {
		if strings.TrimSpace(l) != "" {
			a.log.Note(l)
		}
	}
	if err != nil {
		return fmt.Errorf("IPSW 下载/解密失败：%s", fmtErr(err))
	}

	// 产物校验：不能只信退出码
	var problems []string
	for _, d := range wantDmgs {
		p := filepath.Join(ipswDir, d.name)
		st, e := os.Stat(p)
		if e != nil {
			problems = append(problems, d.name+" 不存在")
			continue
		}
		if st.Size() != d.size {
			problems = append(problems, fmt.Sprintf("%s 大小 %d，应为 %d", d.name, st.Size(), d.size))
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("IPSW 没有真正就绪：%s", strings.Join(problems, "；"))
	}

	// 下载完立刻验内容
	if badMap := a.verifyDmgs(ipswDir); len(badMap) > 0 {
		for name, got := range badMap {
			return fmt.Errorf("%s 内容校验没通过（%s），网络或 CDN 可能出错，重跑会重下", name, got)
		}
	}
	a.writeDmgVerified(ipswDir)
	a.log.Ok("IPSW 就绪，三个 dmg 内容校验通过")
	return nil
}

// fileNonEmpty 文件存在且大小大于 0
func fileNonEmpty(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Size() > 0
}

// dmgVerifiedPath 内容校验标记文件（对应 PS1 的 .verified）
func dmgVerifiedPath(dir string) string { return filepath.Join(dir, ".verified") }

// dmgVerifiedFresh 标记里记着每个文件的大小与 mtime，全部一致才信它
func (a *App) dmgVerifiedFresh(dir string) bool {
	data, err := os.ReadFile(dmgVerifiedPath(dir))
	if err != nil {
		return false
	}
	stamp := string(data)
	for _, name := range []string{"os.dmg", "systemos.dmg", "appos.dmg"} {
		st, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			return false
		}
		want := fmt.Sprintf("%s|%d|%d", name, st.Size(), st.ModTime().UnixNano())
		if !strings.Contains(stamp, want) {
			return false
		}
	}
	return true
}

// writeDmgVerified 校验通过后写标记（无 BOM 的纯文本，一行一项）
func (a *App) writeDmgVerified(dir string) {
	lines := []string{}
	for _, name := range []string{"os.dmg", "systemos.dmg", "appos.dmg"} {
		st, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			return
		}
		lines = append(lines, fmt.Sprintf("%s|%d|%d", name, st.Size(), st.ModTime().UnixNano()))
	}
	_ = os.WriteFile(dmgVerifiedPath(dir), []byte(strings.Join(lines, "\r\n")), 0644)
}

// validFactoryMac 校验出厂 Wi-Fi MAC：aa:bb:cc:dd:ee:ff，小写，非组播，非全零/占位
func validFactoryMac(mac string) bool {
	if len(mac) != 17 {
		return false
	}
	for i := 0; i < len(mac); i++ {
		c := mac[i]
		if i%3 == 2 {
			if c != ':' {
				return false
			}
			continue
		}
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	if mac == "00:00:00:00:00:00" || mac == "02:00:00:00:00:00" {
		return false
	}
	v, err := strconv.ParseUint(mac[:2], 16, 8)
	if err != nil {
		return false
	}
	if v&1 == 1 { // 组播位
		return false
	}
	// 本地管理位（U/L=1）说明这是随机化地址，不是出厂值。
	// 实测：开了 MAC 随机化时 /sys/class/net/wlan0/address 会返回 3e:xx:xx:...，
	// 而 ethtool -P 返回真正的 1c:8b:ef:...。把随机地址写进 boot 会导致
	// iOS 用假 MAC 连网，和路由器上的绑定对不上。
	if v&2 == 2 {
		return false
	}
	return true
}

// readFactoryWifiMac 读这台手机出厂的 Wi-Fi MAC。
//
// 必须拿到出厂值而不是当前值：开了 MAC 随机化时 /sys/class/net/wlan0/address
// 会是随机地址，写进 boot 后 iOS 用这个地址连 Wi-Fi，会和路由器上的记录对不上。
//
// 依次尝试（前一个失败才走下一个）：
//  1. ethtool -P wlan0 —— 权威来源，但需要 root，非 root 会 Permission denied
//  2. /sys/class/net/wlan0/address —— 不需要 root，可能被随机化
//  3. /persist/wifi/.macaddr、/factory/wlan_mac.bin 等厂商持久化位置
//
// 全都拿不到就把原因说清楚，让用户用 --wifi-mac 手动给。
func (a *App) readFactoryWifiMac() (string, error) {
	var tried []string

	// 1) ethtool -P（要 root）
	out := a.invokeAdb("ethtool -P wlan0", true, true)
	const prefix = "Permanent address: "
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, prefix) {
			continue
		}
		mac := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(line, prefix)))
		if validFactoryMac(mac) {
			return mac, nil
		}
		tried = append(tried, fmt.Sprintf("ethtool 返回了不合法的地址 %q", mac))
	}
	if s := strings.TrimSpace(out); s != "" {
		tried = append(tried, "ethtool："+s)
	} else {
		tried = append(tried, "ethtool 无输出（可能没装 ethtool）")
	}

	// 2) sysfs（不需要 root）
	if v := a.invokeAdb("cat /sys/class/net/wlan0/address", false, true); v != "" {
		mac := strings.ToLower(strings.TrimSpace(v))
		if validFactoryMac(mac) {
			a.log.Note("ethtool 不可用，改用 /sys/class/net/wlan0/address：" + mac)
			return mac, nil
		}
		// 走到这里多半是 MAC 随机化给出的本地管理地址
		tried = append(tried, fmt.Sprintf("sysfs 返回 %s（像是随机化地址，已拒绝）", mac))
	} else {
		tried = append(tried, "sysfs 读不到")
	}

	// 3) 厂商持久化位置
	for _, p := range []string{
		"/persist/wifi/.macaddr",
		"/persist/wifi/wlan_mac.bin",
		"/persist/wifimac.txt",
		"/factory/wlan_mac.txt",
	} {
		v := strings.TrimSpace(a.invokeAdb("cat "+p+" 2>/dev/null", true, true))
		if v == "" {
			continue
		}
		// 文本文件里取第一行的 MAC 形态
		for _, tok := range strings.Fields(v) {
			mac := strings.ToLower(tok)
			if validFactoryMac(mac) {
				a.log.Note("从 " + p + " 读到出厂 MAC")
				return mac, nil
			}
		}
		tried = append(tried, p+" 内容无法解析")
	}

	return "", fmt.Errorf("读不到出厂 Wi-Fi MAC。试过：%s", strings.Join(tried, "；"))
}

// cameraFilesFromPlist 从 release 的 local-files.plist 读出本版需要的相机文件，
// 上游加什么就跟着要什么，不写死
func (a *App) cameraFilesFromPlist() ([]string, error) {
	plist := filepath.Join(a.cfg.RelDir, "local-files.plist")
	if _, err := os.Stat(plist); err != nil {
		return nil, nil
	}
	py := a.findPython()
	if py == "" {
		return nil, fmt.Errorf("找不到 Python")
	}
	probe := filepath.Join(os.TempDir(), "k90-fwprobe.py")
	src := "import plistlib,sys,json\n" +
		"d=plistlib.loads(open(sys.argv[1],\"rb\").read())\n" +
		"fw=[r for r in (d.get(\"files\") or []) if isinstance(r,dict) and r.get(\"kind\")==\"firmware\"]\n" +
		"out=[]\n" +
		"for r in fw:\n" +
		"    if r.get(\"source\")==\"camera\" and r.get(\"module\"): out.append(r[\"module\"])\n" +
		"    if r.get(\"source\")==\"camera-tuning\" and r.get(\"tuned\"): out.append(r[\"tuned\"])\n" +
		"print(json.dumps(sorted(set(out))))\n"
	if err := os.WriteFile(probe, []byte(src), 0644); err != nil {
		return nil, err
	}
	defer os.Remove(probe)
	probeCmd := hideWindow(exec.Command(py, probe, plist))
	out, err := probeCmd.Output()
	if err != nil {
		return nil, err
	}
	var names []string
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(out))), &names); err != nil {
		return nil, err
	}
	return names, nil
}

// stepFirmware 等价 Step-Firmware：采集合成所需的全部本机固件
func (a *App) stepFirmware() error {
	a.log.Section("读取手机固件")
	if !a.testAdbDevice() {
		return fmt.Errorf("没检测到 Android 设备")
	}
	s := a.getDeviceState()
	if !s.Root {
		return fmt.Errorf("需要 root 才能读取固件分区")
	}
	fwDir := filepath.Join(a.cfg.RelDir, "fw")
	if err := os.MkdirAll(fwDir, 0755); err != nil {
		return err
	}

	// 1) ZAP：不同 ROM 放的位置不一样，逐条试
	zap := filepath.Join(fwDir, "gen80000_zap.mbn")
	if !fileNonEmpty(zap) {
		zapCand := []string{
			"/odm/firmware/gen80000_zap.mbn",
			"/vendor/firmware/gen80000_zap.mbn",
			"/firmware/gen80000_zap.mbn",
			"/odm/etc/firmware/gen80000_zap.mbn",
		}
		got := false
		for _, src := range zapCand {
			if err := a.invokeAdbBin(fmt.Sprintf("dd if=%s bs=1M 2>/dev/null", src), zap); err == nil && fileNonEmpty(zap) {
				a.log.Ok("zap 取自 " + src)
				got = true
				break
			}
		}
		if !got {
			return fmt.Errorf("拿不到 gen80000_zap.mbn（ZAP 固件），合成会失败。也可以手动放进 fw/gen80000_zap.mbn")
		}
	} else {
		a.log.Note("gen80000_zap.mbn 已存在，跳过")
	}

	// 2) modem_a / bluetooth_a 分区
	for _, part := range []string{"modem_a", "bluetooth_a"} {
		dest := filepath.Join(fwDir, part+".img")
		if fileNonEmpty(dest) {
			a.log.Note(part + " 已存在，跳过")
			continue
		}
		if err := a.invokeAdbBin(fmt.Sprintf("dd if=/dev/block/by-name/%s bs=1M 2>/dev/null", part), dest); err != nil || !fileNonEmpty(dest) {
			return fmt.Errorf("读不出 %s 分区（需要 root）", part)
		}
		st, _ := os.Stat(dest)
		a.log.Ok(fmt.Sprintf("%s.img  %.1f MB", part, float64(st.Size())/(1<<20)))
	}

	// 3) Iris 视频固件
	iris := filepath.Join(fwDir, "vpu35_4v.mbn")
	if !fileNonEmpty(iris) {
		irisCand := []string{
			"/odm/firmware/vpu35_4v.mbn",
			"/vendor/firmware/vpu35_4v.mbn",
			"/vendor/firmware_mnt/image/vpu35_4v.mbn",
			"/odm/etc/firmware/vpu35_4v.mbn",
			"/system/etc/firmware/vpu35_4v.mbn",
		}
		for _, src := range irisCand {
			if err := a.invokeAdbBin(fmt.Sprintf("dd if=%s bs=1M 2>/dev/null", src), iris); err == nil && fileNonEmpty(iris) {
				a.log.Ok("vpu35_4v.mbn 取自 " + src)
				break
			}
		}
		if !fileNonEmpty(iris) {
			a.log.Warn("没找到 vpu35_4v.mbn（Iris 视频固件）")
			a.log.Note("以下位置都没有：" + strings.Join(irisCand, "、"))
			a.log.Note("手动放进 fw/vpu35_4v.mbn 也可以")
		}
	} else {
		a.log.Note("vpu35_4v.mbn 已存在，跳过")
	}

	// 4) 相机：配方来自 release 自己的 plist
	camDir := filepath.Join(fwDir, "camera")
	_ = os.MkdirAll(camDir, 0755)
	camFiles, camErr := a.cameraFilesFromPlist()
	if camErr != nil {
		a.log.Warn("读相机配方失败：" + camErr.Error())
	}
	if len(camFiles) == 0 {
		a.log.Note("这个 release 不需要相机文件")
	} else {
		a.log.Note(fmt.Sprintf("需要 %d 个相机文件（配方来自 local-files.plist）", len(camFiles)))
		// 4 个文件共约 50 MB，串行要起 4 次 adb；并发 2 能重叠传输又不会把 USB 带宽抢光
		type camJob struct {
			name string
			err  error
		}
		var jobs []*camJob
		for _, cf := range camFiles {
			if fileNonEmpty(filepath.Join(camDir, cf)) {
				continue
			}
			jobs = append(jobs, &camJob{name: cf})
		}
		if len(jobs) > 0 {
			sem := make(chan struct{}, 2)
			var wg sync.WaitGroup
			for _, j := range jobs {
				wg.Add(1)
				go func(j *camJob) {
					defer wg.Done()
					sem <- struct{}{}
					defer func() { <-sem }()
					dst := filepath.Join(camDir, j.name)
					src := "/odm/lib64/camera/" + j.name
					if err := a.invokeAdbBin(fmt.Sprintf("dd if=%s bs=1M 2>/dev/null", src), dst); err != nil || !fileNonEmpty(dst) {
						j.err = fmt.Errorf("读取失败")
					}
				}(j)
			}
			wg.Wait()
		}
		var missing []string
		for _, j := range jobs {
			if j.err != nil {
				missing = append(missing, j.name)
			}
		}
		if len(missing) > 0 {
			a.log.Warn(fmt.Sprintf("缺 %d 个相机文件，合成会报 requires --camera", len(missing)))
			for _, m := range missing {
				a.log.Note("  " + m)
			}
		} else {
			a.log.Ok("相机文件已齐")
		}
	}

	// 5) 出厂 Wi-Fi MAC（v0.2.3 起合成必需，缺了 assemble.py 会直接拒绝）
	macFile := filepath.Join(fwDir, "wifi-mac.txt")
	if !fileNonEmpty(macFile) {
		mac, err := a.readFactoryWifiMac()
		if err == nil {
			if e := os.WriteFile(macFile, []byte(mac+"\n"), 0644); e != nil {
				return e
			}
			a.log.Ok("出厂 Wi-Fi MAC 已保存：" + mac)
		} else {
			// 自动读不到就让用户手动给。
			// 这一步不能"警告后继续"——合成必定失败，而失败点在写完固件之后，
			// 用户会白等一轮。
			a.log.Warn("自动读取出厂 Wi-Fi MAC 失败：" + err.Error())
			a.log.Note("可以从 Android 的 设置 → 我的设备 → 全部参数与信息 → 状态信息 查看「WLAN MAC 地址」")
			input, ok := a.askText("请手动输入这台手机的出厂 Wi-Fi MAC（格式 aa:bb:cc:dd:ee:ff；实在找不到可输入 skip 放弃）")
			if !ok {
				return fmt.Errorf("没有收到 MAC 输入，已中止")
			}
			input = strings.ToLower(strings.TrimSpace(input))
			if input == "skip" || input == "" {
				return fmt.Errorf("缺少出厂 Wi-Fi MAC，合成无法继续（v0.2.3 起为必需）")
			}
			if !validFactoryMac(input) {
				return fmt.Errorf("MAC 格式不对：%q。应为 6 组两位十六进制，用冒号分隔", input)
			}
			if e := os.WriteFile(macFile, []byte(input+"\n"), 0644); e != nil {
				return e
			}
			a.log.Ok("出厂 Wi-Fi MAC 已保存：" + input)
		}
	} else {
		a.log.Note("wifi-mac.txt 已存在，跳过")
	}

	// 6) 现场验证提取工具认得这些固件（对应 PS1 的 mk-fw-wifi.py / mk-fw-bt.py 自检）
	//    这一步不写手机，只在本机把 modem_a / bluetooth_a 解开一次，
	//    能提前发现「版本不兼容」这类问题，比等到合成时报错好得多。
	if py := a.findPython(); py != "" {
		type selfCheck struct {
			label string
			script string
			input string
			output string
			errMsg string
		}
		checks := []selfCheck{
			{"Wi-Fi 固件", filepath.Join("hackios-xnu-kernel", "tools", "mk-fw-wifi.py"),
				filepath.Join(fwDir, "modem_a.img"), filepath.Join(fwDir, "_chk_wifi"),
				"modem_a 里提取不到 Wi-Fi 固件，版本可能不兼容"},
			{"蓝牙固件", filepath.Join("hackios-xnu-kernel", "tools", "mk-fw-bt.py"),
				filepath.Join(fwDir, "bluetooth_a.img"), filepath.Join(fwDir, "_chk_bt"),
				"bluetooth_a 里提取不到蓝牙固件"},
		}
		okAll := true
		for _, c := range checks {
			script := filepath.Join(a.cfg.RelDir, c.script)
			if _, err := os.Stat(script); err != nil {
				continue // 这个 release 没有该工具，跳过自检
			}
			if !fileNonEmpty(c.input) {
				continue
			}
			_ = os.MkdirAll(c.output, 0755)
			cmd := hideWindow(exec.Command(py, script, "extract", c.input, c.output))
			cmd.Dir = a.cfg.RelDir
			res := a.runCmdObj(cmd)
			out, err := res.Combined, res.Err
			if err != nil {
				okAll = false
				a.log.Warn(c.label + " 自检失败：" + c.errMsg)
				for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
					if strings.TrimSpace(l) != "" {
						a.log.Note(l)
					}
				}
			}
		}
		if okAll {
			a.log.Ok("固件可用（Wi-Fi / 蓝牙提取自检通过）")
		}
	}
	return nil
}

// stepAssemble 等价 Step-Assemble：构造完整参数调用 assemble.py build
func (a *App) stepAssemble() error {
	py := a.findPython()
	if py == "" {
		return fmt.Errorf("找不到 Python")
	}
	asm := filepath.Join(a.cfg.RelDir, "tools", "release", "assemble.py")
	if _, err := os.Stat(asm); err != nil {
		return fmt.Errorf("找不到 assemble.py")
	}

	// Windows 支持补丁（chmod 无效 + 7z 反斜杠的根因）
	if a.enableWindowsSupport() {
		a.log.Ok("Windows 支持补丁已就绪")
	} else {
		a.log.Warn("Windows 支持补丁没打上，合成大概率在 var.skel 处报哈希不符")
	}
	// Windows 没有 os.fchmod，mkpayload.py 写 payload 时会抛 AttributeError
	if a.ensureMkpayloadFchmod() {
		a.log.Ok("mkpayload.py 的 fchmod 已改为 Windows 兼容写法")
	} else {
		a.log.Warn("mkpayload.py 补丁没打上，Windows 下合成会崩在写 payload")
	}
	// mkapfs.py 用 ProcessPoolExecutor，Windows 的 spawn 会让子进程在导入阶段崩
	if a.ensureMkapfsThreadPool() {
		a.log.Ok("mkapfs.py 已改用线程池（Windows 进程池会崩）")
	} else {
		a.log.Warn("mkapfs.py 补丁没打上，Windows 下建 root.apfs 会崩")
	}
	// 上游默认 cmdline 缺 wifi=1（v0.2.6 / v0.3.x 都缺），不加则 iOS 里搜不到任何 Wi-Fi。
	// v0.2.8 曾内置过，但 v0.3.x 又去掉了，所以这里统一检测/注入。
	if a.ensureWifiArg() {
		a.log.Ok("wifi=1 已在默认启动参数里（上游默认缺这个参数时由本工具注入）")
	} else {
		a.log.Warn("启动参数里没有 wifi=1，iOS 里 Wi-Fi 将不可用")
	}

	fwDir := filepath.Join(a.cfg.RelDir, "fw")
	ipswDir := filepath.Join(a.cfg.RelDir, "ipsw")
	outDir := filepath.Join(a.cfg.RelDir, "out")
	if err := os.MkdirAll(outDir, 0755); err != nil {
		return err
	}

	// 必需的三件先确认，缺了直接说清楚谁缺
	for _, req := range []struct {
		name string
		path string
	}{
		{"modem_a.img", filepath.Join(fwDir, "modem_a.img")},
		{"bluetooth_a.img", filepath.Join(fwDir, "bluetooth_a.img")},
		{"gen80000_zap.mbn", filepath.Join(fwDir, "gen80000_zap.mbn")},
		{"os.dmg", filepath.Join(ipswDir, "os.dmg")},
		{"systemos.dmg", filepath.Join(ipswDir, "systemos.dmg")},
		{"appos.dmg", filepath.Join(ipswDir, "appos.dmg")},
	} {
		if !fileNonEmpty(req.path) {
			return fmt.Errorf("合成前缺 %s（%s），请先跑「读取手机固件」和「准备 iOS 镜像」", req.name, req.path)
		}
	}

	args := []string{
		"build",
		"--ipsw", ipswDir,
		"--modem", filepath.Join(fwDir, "modem_a.img"),
		"--bluetooth", filepath.Join(fwDir, "bluetooth_a.img"),
		"--zap", filepath.Join(fwDir, "gen80000_zap.mbn"),
	}
	if fileNonEmpty(filepath.Join(fwDir, "vpu35_4v.mbn")) {
		args = append(args, "--iris", filepath.Join(fwDir, "vpu35_4v.mbn"))
	}
	if st, err := os.Stat(filepath.Join(fwDir, "camera")); err == nil && st.IsDir() {
		args = append(args, "--camera", filepath.Join(fwDir, "camera"))
	}
	if fileNonEmpty(filepath.Join(fwDir, "wifi-mac.txt")) {
		args = append(args, "--wifi-mac-file", filepath.Join(fwDir, "wifi-mac.txt"))
	}
	args = append(args, "-o", outDir)

	a.log.Note("assemble.py 参数：" + strings.Join(args, " "))
	// 注意：Go 不允许「普通实参 + 切片展开」混用，所以先拼好完整切片再整体展开
	cmd := hideWindow(exec.Command(py, append([]string{asm}, args...)...))
	cmd.Dir = a.cfg.RelDir
	cmd.Env = append(os.Environ(), "HACKIOS_ALLOW_PATCHED=1")

	img := filepath.Join(outDir, "boot-ios.img")
	// 先删掉上一次的产物，再跑合成。
	//
	// 原来的判定是「退出码非 0，但 boot-ios.img 存在 → 算成功」。
	// 而 boot-ios.img 是上一次成功合成留下的，于是：
	// 改了固件重跑 → assemble.py 崩了 → 旧文件还在 → 判定成功 →
	// 刷进 boot 分区的是上一版内核。更糟的是写后回读校验也会通过，
	// 因为它校验的就是这个旧文件，错得毫无痕迹。
	if err := os.Remove(img); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("清不掉旧的 boot-ios.img：%s", fmtErr(err))
	}

	// 走统一执行器：这一步在写 root.apfs 和 boot-ios.img，
	// 中止必须真的停下来，否则用户以为停了、实际还在写镜像
	res := a.runCmdObj(cmd)
	combined, err := res.Combined, res.Err
	for _, l := range strings.Split(combined, "\n") {
		if strings.TrimSpace(l) != "" {
			a.log.Note(l)
		}
	}
	// 退出码非 0 一律失败。旧文件已经被删掉，不存在「看起来还在」的假象。
	if err != nil {
		return fmt.Errorf("合成 boot-ios.img 失败：%s", fmtErr(err))
	}
	st, err := os.Stat(img)
	if err != nil {
		return fmt.Errorf("合成后找不到 boot-ios.img")
	}
	h, err := sha256Lower(img)
	if err != nil {
		return fmt.Errorf("合成后算不出 boot-ios.img 的 SHA-256：%s", fmtErr(err))
	}
	short := h
	if len(short) > 16 {
		short = short[:16]
	}
	a.log.Ok(fmt.Sprintf("boot-ios.img 已合成（%.1f MiB，SHA-256 %s）", float64(st.Size())/(1<<20), short))
	return nil
}

// stepSmokeTest 等价 Step-SmokeTest（临时启动验证屏幕，零写入）
//
// 整条部署流程里唯一的「免费试探」：只把 payload\loader-shell.img（96 MiB 的
// loader 外壳）读进内存跑一次，屏幕不兼容就在这里停，分区一个字节都还没动。
// 必须保留的三件事：
//   1. 只 boot loader-shell.img，绝不 boot 最终的 boot-ios.img
//   2. fastboot boot 之后确认 fastboot 设备名变成 xnuloader，并让用户输入 SAW MENU
//   3. 无论结果如何，先把机器送回 Android；没确认到菜单就中止（零写入状态停止）
func (a *App) stepSmokeTest(ctx context.Context) error {
	img := filepath.Join(a.cfg.RelDir, "payload", "loader-shell.img")
	if _, err := os.Stat(img); err != nil {
		return fmt.Errorf("找不到 payload\\loader-shell.img（验屏步骤只 boot 这个 96 MiB 的外壳，不碰 boot-ios.img）")
	}
	a.log.Warn("这一步不写手机任何东西：只把 96 MiB 的 loader 外壳读进内存跑一次。")
	a.log.Note("目的：确认这台机器的屏幕批次能正常显示启动菜单，再决定要不要动分区。")

	if !a.testAdbDevice() {
		return fmt.Errorf("没有检测到 Android 设备（这一步要求手机在系统里）。插好线、授权 USB 调试再试。")
	}
	r := a.runCommand("adb", a.adbArgs("reboot", "bootloader")...)
	if regexpErr.MatchString(r.Combined) || strings.Contains(r.Combined, "no devices") {
		return fmt.Errorf("adb reboot bootloader 没成功：%s", strings.TrimSpace(r.Combined))
	}
	if !a.waitForFastboot(120) {
		return fmt.Errorf("进不去 bootloader（等了 120 秒）。USB 2.0 口可能要更久，换根线或换口再试。")
	}

	o := a.runCommand("fastboot", a.fastbootArgs("boot", img)...)
	for _, l := range strings.Split(strings.TrimSpace(o.Combined), "\n") {
		if strings.TrimSpace(l) != "" {
			a.log.Note(l)
		}
	}
	if !strings.Contains(o.Combined, "OKAY") && !strings.Contains(o.Combined, "Finished") {
		// 有的 bootloader 不接受未签名的 UEFI 应用。这步零写入，跳过只损失一道保障。
		a.log.Warn("fastboot boot 被拒绝：" + strings.TrimSpace(o.Combined))
		a.log.Note("这一步不写手机，跳过不会有损坏，只是失去「屏幕兼容性」这一道预检。")
		ans, ok := a.askText("输入 SKIP 跳过验屏继续，其它任何输入中止")
		if !ok || trimToken(ans) != "SKIP" {
			// 无论如何先把机器送回 Android，别留着卡在 bootloader
			a.sendRebootToAndroid()
			return fmt.Errorf("fastboot boot 失败，已中止（手机没有被修改）")
		}
		a.log.Warn("已跳过验屏 —— 如果后面屏幕不亮，问题就在这里")
		a.sendRebootToAndroid()
		if !a.waitForAndroid(180) {
			return fmt.Errorf("跳过验屏后没能回到 Android，请手动检查屏幕。")
		}
		a.log.Ok("已回到 Android（验屏已跳过）")
		return nil
	}

	a.log.Emit("", ColorDefault)
	a.log.Emit("     约 20 秒后屏幕上应该出现：", ColorYellow)
	a.log.Emit("        HACKIOS K90 BOOT MENU   （含 5 秒倒计时）", ColorWhite)
	a.log.Note("菜单项后面暂时不显示槽位是正常的：两个 boot 分区里都还没有 loader。")
	a.log.Note("倒计时内选 [2] BOOT ANDROID 回安卓；不操作会进 FASTBOOT MODE，长按电源即可退出。")
	time.Sleep(22 * time.Second)

	fb := strings.ToLower(a.getFastbootDevices(5))
	if strings.Contains(fb, "xnuloader") {
		a.log.Ok("loader 已接管（fastboot 设备名变成 xnuloader）")
	} else {
		a.log.Warn("没看到 xnuloader —— loader 可能没起来，或屏幕不兼容")
	}

	answer, answered := a.askText("看到菜单了吗？看到请输入 SAW MENU（其它任何输入 = 中止）")

	// 无论结果如何，先把机器送回 Android
	a.sendRebootToAndroid()
	if !answered {
		return fmt.Errorf("没有收到确认输入，流程在零写入状态下停止。手机没有被修改。")
	}
	if !a.waitForAndroid(180) {
		return fmt.Errorf("重启命令发出去了，但 180 秒内没等到 Android 上线。检查屏幕，必要时拔线重开。")
	}
	a.log.Ok("已回到 Android")
	if trimToken(answer) != "SAW MENU" {
		return fmt.Errorf("未确认屏幕正常，流程在零写入状态下停止。手机没有被修改。")
	}
	a.log.Ok("屏幕兼容性已确认")
	return nil
}

// sendRebootToAndroid 管它现在在 loader 还是 bootloader，都尽量发一条 reboot
func (a *App) sendRebootToAndroid() {
	fb := strings.ToLower(a.getFastbootDevices(5))
	if strings.Contains(fb, "xnuloader") {
		r := a.runCommand("fastboot", "-s", "xnuloader", "reboot")
		if strings.Contains(r.Combined, "OKAY") || strings.Contains(r.Combined, "Finished") {
			return
		}
	}
	a.runCommand("fastboot", "reboot")
}

// stepBackup 等价 Step-Backup / Step-Backup -Full
//
// 默认备份 18 个关键分区（PS1 的 $critical 清单，一项都不能少）：modemst1 / modemst2 /
// fsg 是 IMEI 与基带的最后一道救命数据，persist 里是传感器标定和 Wi-Fi MAC，
// keystore / devinfo / secdata 是加密与设备身份，丢了找不回来。
// Full 模式改成「枚举所有 ≤2 GiB 的具名分区」（跳过 super / userdata），约 138 个。
func (a *App) stepBackup(full bool) error {
	a.log.Section("备份关键分区与 GPT")
	_ = os.MkdirAll(a.cfg.BackupDir, 0755)
	_ = os.MkdirAll(a.cfg.CarveDir, 0755)
	if !a.testAdbDevice() { return fmt.Errorf("没检测到 Android 设备") }

	// 关键分区清单（对应 PS1 的 $critical）
	critical := []string{
		"boot_a", "boot_b", "init_boot_a", "init_boot_b", "vendor_boot_a", "vendor_boot_b",
		"dtbo_a", "dtbo_b", "modem_a", "modemst1", "modemst2", "fsg", "persist",
		"keystore", "devinfo", "secdata", "vbmeta_a", "vbmeta_b",
	}
	if full {
		a.log.Note("全量备份模式：枚举所有 ≤2 GiB 的具名分区（较慢，约 5 分钟）")
		// 一次 shell 循环拿全部分区大小，避免 138 次独立 adb 调用（原来光枚举就要 14 秒）
		out := a.invokeAdb(`for f in /dev/block/by-name/*; do echo "$(basename $f) $(blockdev --getsize64 $f 2>/dev/null)"; done`, true, true)
		critical = critical[:0]
		for _, line := range strings.Split(out, "\n") {
			f := strings.Fields(strings.TrimSpace(line))
			if len(f) != 2 {
				continue
			}
			n := f[0]
			if n == "super" || n == "userdata" {
				continue
			}
			v, err := strconv.ParseInt(f[1], 10, 64)
			if err == nil && v > 0 && v <= 2<<30 {
				critical = append(critical, n)
			}
		}
		if len(critical) == 0 {
			return fmt.Errorf("全量枚举没拿到任何分区（root 授权或 ls 失败），已中止，未备份任何东西")
		}
		a.log.Note(fmt.Sprintf("计划备份 %d 个分区", len(critical)))
	}

	// GPT 原表：卸载/恢复全靠这两个文件（头尾各 8 块 = 32768 字节）
	head := filepath.Join(a.cfg.CarveDir, "gpt-head.bin")
	tail := filepath.Join(a.cfg.CarveDir, "gpt-tail.bin")
	total512 := a.invokeAdb("cat /sys/class/block/sda/size", true, true)
	if !regexpDigits.MatchString(total512) { return fmt.Errorf("读不到 sda 容量，检查 root 授权") }
	n, _ := strconv.ParseInt(total512, 10, 64)
	if n%8 != 0 {
		return fmt.Errorf("sda 容量 %s 不是 4096 的整数倍，和备份时的偏移对不上，先别动手。", total512)
	}
	tailSeek := n/8 - 8
	if _, err := os.Stat(head); err != nil {
		if err := a.invokeAdbBin("dd if=/dev/block/sda bs=4096 count=8 2>/dev/null", head); err != nil { return err }
		a.log.Ok(fmt.Sprintf("gpt-head.bin  %d 字节", fileSize(head)))
	}
	if _, err := os.Stat(tail); err != nil {
		if err := a.invokeAdbBin(fmt.Sprintf("dd if=/dev/block/sda bs=4096 skip=%d count=8 2>/dev/null", tailSeek), tail); err != nil { return err }
		a.log.Ok(fmt.Sprintf("gpt-tail.bin  %d 字节", fileSize(tail)))
	}
	for _, f := range []string{head, tail} {
		if fileSize(f) != 32768 {
			return fmt.Errorf("%s 不是 32768 字节，GPT 备份不完整", filepath.Base(f))
		}
	}
	h1, _ := sha256Lower(head)
	h2, _ := sha256Lower(tail)
	a.log.Ok("GPT 原表已备份（恢复安卓要用）：" + h1[:12] + " / " + h2[:12])

	// 关键分区备份
	failed := []string{}
	for _, p := range critical {
		if a.Aborted() { return errAborted }
		dst := filepath.Join(a.cfg.BackupDir, p+".img")
		if _, err := os.Stat(dst); err == nil {
			continue
		}
		err := a.invokeAdbBin(fmt.Sprintf("dd if=/dev/block/by-name/%s bs=1M 2>/dev/null", p), dst)
		if err == nil && fileNonEmpty(dst) {
			a.log.Ok(fmt.Sprintf("%-14s %7.1f MB", p, float64(fileSize(dst))/(1<<20)))
			continue
		}
		// 可选分区（某些版本没有）只提醒，不中断
		a.log.Warn(fmt.Sprintf("%s 备份失败：%s", p, fmtErr(err)))
		failed = append(failed, p)
	}
	if len(failed) > 0 {
		a.log.Warn(fmt.Sprintf("有 %d 个分区没备份成功：%s", len(failed), strings.Join(failed, ", ")))
		a.log.Note("其中 modemst1/modemst2/fsg/persist 属于不可恢复数据，建议查清原因后重跑这一步。")
	}
	return nil
}

func fileSize(p string) int64 {
	st, err := os.Stat(p)
	if err != nil { return 0 }
	return st.Size()
}

// applyCarveChoice 记录用户选定的数据盘容量，并同步写进断点。
//
// 为什么一定要写进断点：续接时「确认数据盘容量」节点会被跳过，
// 而分区规划在 plan.json 丢失时会重新探测一次。那时若拿不到这个值，
// 就会退回上游默认（v0.2.6 是 104 GiB），和用户当初选的完全不是一回事。
func (a *App) applyCarveChoice(varGiB int) {
	a.cfg.Carve.RootGiB = 16
	a.cfg.Carve.VarGiB = varGiB
	a.cfg.CarveChosen = true
	if a.deployState != nil && a.deployState.VarGiB != varGiB {
		a.deployState.VarGiB = varGiB
		a.saveDeployState(a.deployState)
	}
}

// askCarveSize 在分区规划前确认数据盘容量。
//
// 数据盘越大，安卓那边被切走的空间越多。上游 v0.2.6 的 carve 工具默认给 104 GiB，
// 那是按「iOS 也要装不少 App」估的；但多数人只想试试，32 GiB 够用，还能给安卓
// 多留几十 GiB。命令行 --var-gib N 可以跳过询问。
func (a *App) askCarveSize() error {
	if a.cfg.VarGiBOverride > 0 {
		a.applyCarveChoice(a.cfg.VarGiBOverride)
		a.log.Ok(fmt.Sprintf("数据盘按命令行参数指定：%d GiB（系统盘 %d GiB）", a.cfg.Carve.VarGiB, a.cfg.Carve.RootGiB))
		return nil
	}

	detected := a.getCarveLayout()
	a.log.Emit("", ColorDefault)
	a.log.Step("数据盘给多大")
	a.log.Note(fmt.Sprintf("上游 %s 默认给 %d GiB。数据盘越大，安卓那边被切走的空间就越多。", a.cfg.Release.Ver, detected.VarGiB))
	a.log.Note("推荐 32 GiB：iOS 日常够用，安卓那边还能多留几十 GiB。")
	a.log.Note("范围 16 ~ 200 GiB，直接回车用推荐的 32。")

	chosen := 0
	for attempt := 0; attempt < 3; attempt++ {
		ans, ok := a.askText("数据盘容量（GiB，回车=32）")
		if !ok {
			return errAborted
		}
		t := trimToken(ans)
		if t == "" {
			chosen = 32
			break
		}
		v, err := strconv.Atoi(t)
		if err != nil || v < 16 || v > 200 {
			a.log.Warn("请输入 16 ~ 200 之间的整数，或直接回车用 32")
			continue
		}
		chosen = v
		break
	}
	if chosen == 0 {
		a.log.Err("没有拿到有效容量，已中止，未做任何修改。")
		return errAborted
	}

	a.applyCarveChoice(chosen)
	a.log.Emit("", ColorDefault)
	a.log.Ok(fmt.Sprintf("本次规划：系统盘 %d GiB + 数据盘 %d GiB（安卓侧共被切走约 %d GiB）",
		a.cfg.Carve.RootGiB, a.cfg.Carve.VarGiB, a.cfg.Carve.RootGiB+a.cfg.Carve.VarGiB))
	return nil
}

// startInstall 等价 Start-Install（完整部署主流程）
func (a *App) startInstall(ctx context.Context) error {
	a.log.Section("完整部署 iOS")
	// PS1 的顺序是「环境 → 设备 → 限制说明 → 确认」。环境缺东西就地问一句要不要自动补齐。
	if err := a.ensureEnvForInstall(); err != nil { return err }
	if !a.testAdbDevice() { return fmt.Errorf("没有检测到 Android 设备，先插线并授权 USB 调试") }
	// PS1 的顺序：先体检打印报告，再说限制，最后才让人确认
	if err := a.showHealthReport(); err != nil { return err }
	s := a.getDeviceState()
	if s.Codename != "" && s.Codename != K90Baseline.Codename {
		return fmt.Errorf("这台设备代号是 %s，不是 K90（annibale），本工具只支持 K90，已停止。", s.Codename)
	}
	if s.Battery >= 0 && s.Battery < 20 {
		return fmt.Errorf("电量 %d%%，不足 20%%，先充电再做完整部署。", s.Battery)
	}
	// 没 root 这工具一步都走不了：dd 写块设备、读 /proc/bootconfig、su -c 全依赖它。
	// 单独拦在最前面，提示也写清楚 —— 否则用户会以为是自己 BL 状态的问题，
	// 真机上就有没 root 却反馈「假回锁识别失败」的。
	if !s.Root {
		return fmt.Errorf("拿不到 root（su 不可用），这个工具的所有写操作都需要 root，无法继续。\n"+
			"请在手机上给 adb shell 授权 root（KernelSU / Magisk 里放行），再重新运行。\n"+
			"su 输出：%s", orDash(s.RootOut))
	}
	if s.VerifiedBoot != "orange" {
		a.log.Warn("bootloader 读出来是 " + s.VerifiedBoot + "，但 su 可用——按「被伪装」处理，继续。")
	}
	// 官改包常把 ro.boot.flash.locked 改成 1，让系统内应用以为设备已回锁。
	// 这个值不影响 BL，也不影响刷写，但用户看到 1 会以为手机锁了、工具没识别。
	if ls := classifyLockState(s.VerifiedBoot, s.SpoofedLocked); ls.Kind == LockSpoofed {
		a.log.Note("检测到假回锁：ro.boot.flash.locked=" + s.SpoofedLocked + "，但 verifiedbootstate=orange，bootloader 实际已解锁。")
		a.log.Note("这是官改包为了骗过系统内应用（银行 / DRM 等）设的，不影响刷写，继续。")
	}
	a.showCapabilityWarning()
	if !a.assertToken("确认你接受上面这些限制。", "I KNOW") { return errAborted }

	// 上游版本选择：续接断点时沿用断点里记录的版本，不再问。
	st := a.loadDeployState()
	if st != nil && st.ReleaseVer != "" {
		if a.applyReleaseChoice(st.ReleaseVer) {
			a.log.Note("沿用断点里的上游版本：" + st.ReleaseVer)
		}
	} else {
		a.chooseReleaseVersion()
	}

	// 断点续跑：有未完成的部署就接着上次往下走，而不是从头再来一遍。
	// 一次完整部署 1~2 小时，中途断一次重头来太折磨。
	if st != nil {
		a.deployState = st
		if a.deployState.ReleaseVer == "" {
			a.deployState.ReleaseVer = a.cfg.Release.Ver
		}
		last := ""
		if n := len(st.Done); n > 0 {
			last = st.Done[n-1]
		}
		a.log.Warn(fmt.Sprintf("检测到未完成的部署：已完成 %d 步，最后一步「%s」，将从断点继续。", len(st.Done), last))
		if st.Failed != "" {
			a.log.Note("上次失败在「" + st.Failed + "」：" + st.Note + "，这一步会重试")
		}
		// 续接时「确认数据盘容量」节点会被跳过，容量只能从断点里恢复。
		// 少了这一步，分区规划万一需要重算就会退回上游默认值（104 GiB），
		// 和用户当初选的容量不是一回事。
		if st.VarGiB > 0 {
			a.applyCarveChoice(st.VarGiB)
			a.log.Note(fmt.Sprintf("沿用上次选定的数据盘容量：%d GiB（系统盘 %d GiB）",
				a.cfg.Carve.VarGiB, a.cfg.Carve.RootGiB))
		}
		a.log.Note("想从头开始：点「放弃断点」按钮，或删掉 " + a.deployStatePath())
	} else {
		a.deployState = &DeployState{StartedAt: time.Now().Format("2006-01-02 15:04:05"), ReleaseVer: a.cfg.Release.Ver}
		a.saveDeployState(a.deployState)
	}

	// 16 个节点：原来的 15 个 + 新增的「改写分区表（GPT）」
	a.startProgress(16)

	// tar 的路径是确定的，先算出来。
	// 原来写的是 var tar string，靠闭包赋值——一旦「下载 Release」因续接被跳过，
	// 闭包不执行，tar 就是空字符串，下一步「校验 SHA-256」会拿空路径去 Stat。
	tar := filepath.Join(a.cfg.WorkDir, a.cfg.Release.Name)
	if err := a.runNode("下载 Release", func() error { var e error; tar, e = a.stepDownload(ctx); return e }); err != nil { return err }
	if err := a.runNode("校验 SHA-256", func() error { return a.stepVerify(tar) }); err != nil { return err }
	if err := a.runNode("解包", func() error { return a.stepUnpack(tar) }); err != nil { return err }
	if err := a.runNode("准备 iOS 系统镜像", func() error { return a.stepIpsw() }); err != nil { return err }
	if err := a.runNode("校验镜像", func() error { return a.stepVerifyDmg() }); err != nil { return err }
	if err := a.runNode("读取手机固件", func() error { return a.stepFirmware() }); err != nil { return err }
	if err := a.runNode("合成 boot-ios.img", func() error { return a.stepAssemble() }); err != nil { return err }
	if err := a.runNode("备份关键分区与 GPT", func() error { return a.stepBackup(a.cfg.BackupFull) }); err != nil { return err }
	if err := a.runNode("临时启动验证屏幕（零写入）", func() error { return a.stepSmokeTest(ctx) }); err != nil { return err }

	// 数据盘容量：先确认再规划分区。已经分过区的机器走不到这里，不影响。
	if err := a.runNode("确认数据盘容量", func() error { return a.askCarveSize() }); err != nil { return err }

	var plan *Plan
	if err := a.runNode("分区规划", func() error {
		p, e := a.stepPlan(ctx)
		if e != nil {
			return e
		}
		plan = p
		// 规划必须落盘：续接时本节点会被跳过，后面改写 GPT、写系统盘
		// 全靠这里的 LBA 偏移，不能依赖内存里的变量。
		if e := a.savePlan(p); e != nil {
			return fmt.Errorf("保存分区规划失败（会导致续接不可用）：%w", e)
		}
		return nil
	}); err != nil {
		return err
	}
	// 续接时「分区规划」被跳过，plan 仍为 nil —— 从落盘的规划恢复。
	// 这里绝不重新探测：GPT 可能已改写、/data 可能已缩容，
	// 再跑一次 carve 工具会算出和现状不符的布局（见 ensurePlanForResume 的注释）。
	if plan == nil {
		p, e := a.ensurePlanForResume(ctx)
		if e != nil {
			return e
		}
		plan = p
	}

	// 改写 GPT 是风险最高的一步，必须纳入断点体系。
	// 原来它是裸调用（a.stepCarve(plan)），既不计进度也不记断点，
	// 续接时会被重跑一遍——现在它有名字了，做过了就跳过。
	if err := a.runNode(carveNodeName, func() error { return a.stepCarve(plan) }); err != nil { return err }
	if err := a.runNode("写入 iOS 系统盘", func() error { return a.stepWriteImages(plan) }); err != nil { return err }
	// 官方第 9 步后半段：重启让新 GPT 生效，再建空数据卷。
	// 少了这段，全新部署的 darwin_var 是裸分区，iOS 起来会找不到数据卷。
	if err := a.runNode("重启 Android（刷新分区表）", func() error { return a.stepRebootAndroid() }); err != nil { return err }
	if err := a.runNode("建立 APFS 数据卷", func() error { return a.stepFormatDataVolume() }); err != nil { return err }
	if err := a.runNode("刷入 loader", func() error { return a.stepFlashLoader() }); err != nil { return err }

	a.finishProgress()
	// 全部跑完，断点作废
	if a.deployState != nil {
		a.deployState.Finished = true
		a.saveDeployState(a.deployState)
	}
	a.deployState = nil
	a.clearDeployState()
	// 部署已完成，落盘的规划没有意义了；留着反而可能被下一次误用
	_ = os.Remove(a.planPath())
	a.showBootInstructions()
	return nil
}