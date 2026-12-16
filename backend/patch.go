package backend

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// patch.go —— 等价移植 Enable-WindowsSupport / Ensure-PatchExemption / Enable-ParallelDownload
// 这些补丁是踩坑踩出来的，字符串锚点一个字都不能改。
// 关键安全模式：先写 .probe 临时文件，用 Python ast.parse 验语法，通过才覆盖正式文件。

// pythonCheckSyntax 用 Python 的 ast.parse 检查语法，返回是否通过
func (a *App) pythonCheckSyntax(path string) bool {
	py := a.findPython()
	if py == "" {
		return false
	}
	cmd := hideWindow(exec.Command(py, "-c", "import ast,sys; ast.parse(open(sys.argv[1],encoding='utf-8').read())", path))
	return cmd.Run() == nil
}

// findPython 探测可用 Python 解释器（对应 Find-Python）
func (a *App) findPython() string {
	for _, name := range []string{"python3", "python", "py"} {
		if p, err := exec.LookPath(name); err == nil && !isStoreAlias(p) {
			if pythonOK(p) {
				return p
			}
		}
	}
	// Windows 常见安装位置（很多安装包不写 PATH）
	patterns := []string{
		os.Getenv("ProgramFiles") + `\Python3*\python.exe`,
		os.Getenv("ProgramFiles") + `\Python\Python3*\python.exe`,
		os.Getenv("LOCALAPPDATA") + `\Python\bin\python.exe`,
		os.Getenv("LOCALAPPDATA") + `\Python\Python3*\python.exe`,
		os.Getenv("LOCALAPPDATA") + `\Programs\Python\Python3*\python.exe`,
		`C:\Python3*\python.exe`,
		os.Getenv("USERPROFILE") + `\anaconda3\python.exe`,
		os.Getenv("USERPROFILE") + `\miniconda3\python.exe`,
		`C:\ProgramData\anaconda3\python.exe`,
		`C:\ProgramData\miniconda3\python.exe`,
	}
	for _, pat := range patterns {
		if pat == "" {
			continue
		}
		matches, err := filepath.Glob(pat)
		if err != nil {
			continue
		}
		for _, p := range matches {
			if pythonOK(p) {
				return p
			}
		}
	}
	return ""
}

// isStoreAlias 只排除 Microsoft Store 的「应用执行别名」目录：
// 里面是 0 字节转发器，运行只会打开商店。Program Files\WindowsApps 下的是真 Python，要保留。
func isStoreAlias(p string) bool {
	low := strings.ToLower(p)
	if !strings.Contains(low, `\microsoft\windowsapps\`) {
		return false
	}
	if st, err := os.Stat(p); err == nil && st.Size() == 0 {
		return true
	}
	return false
}

// pythonOK 要求 3.10+（对应 PS1 的 $v -match '^3\.(\d+)$' -and >= 10）
func pythonOK(p string) bool {
	if _, err := os.Stat(p); err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	cmd := hideWindow(exec.CommandContext(ctx, p, "-c",
		"import sys;print('%d.%d' % sys.version_info[:2])"))
	out, err := cmd.Output()
	if err != nil {
		return false
	}
	v := strings.TrimSpace(string(out))
	var major, minor int
	if _, err := fmt.Sscanf(v, "%d.%d", &major, &minor); err != nil {
		return false
	}
	return major == 3 && minor >= 10
}

// writeWithProbe 先写探针验语法，通过才覆盖正式文件（等价 Enable-WindowsSupport 结尾）
func (a *App) writeWithProbe(path, content string) bool {
	probe := path + ".probe"
	if err := os.WriteFile(probe, []byte(content), 0644); err != nil { // 无 BOM，对应 UTF8Encoding($false)
		return false
	}
	defer os.Remove(probe)
	if !a.pythonCheckSyntax(probe) {
		a.log.Warn("补丁注入后语法检查没过，原文件保持不动")
		return false
	}
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		return false
	}
	return true
}

// Enable-ParallelDownload：给 fetch.py 注入 16 路分片下载
func (a *App) enableParallelDownload() bool {
	fetch := a.cfg.RelDir + string(os.PathSeparator) + "tools" + string(os.PathSeparator) + "ipsw" + string(os.PathSeparator) + "fetch.py"
	data, err := os.ReadFile(fetch)
	if err != nil {
		return false
	}
	// 先保证豁免就位；顺序反了会把 release 弄成校验不过的半成品
	if !a.ensurePatchExemption() {
		a.log.Warn("没能给 release 加哈希豁免，保持单线程下载（不影响功能，只是慢一点）")
		return false
	}
	src := strings.ReplaceAll(string(data), "\r\n", "\n")
	if strings.Contains(src, "_fetch_stored") {
		return true // 已打过
	}

	// 1) import：threading + ThreadPoolExecutor
	a1 := "import sys\nimport time\n"
	b1 := "import sys\nimport threading\nimport time\n"
	if !strings.Contains(src, a1) {
		return false
	}
	src = strings.Replace(src, a1, b1, 1)
	a2 := "import zlib\n\nATTEMPTS = 20"
	b2 := "import zlib\nfrom concurrent.futures import ThreadPoolExecutor\n\nATTEMPTS = 20"
	if !strings.Contains(src, a2) {
		return false
	}
	src = strings.Replace(src, a2, b2, 1)

	// 2) 插入 _fetch_stored（放在 def download 前）
	helper := `PIECES_IN_FLIGHT = 16
PIECE_BYTES = 32 << 20


def _fetch_stored(data, csize, have, output):
    """Multiple connections fill OUTPUT from HAVE to CSIZE at their own offsets.

    Every piece writes at its own offset, so the result is byte for byte what the
    single stream would have produced.  If a piece fails OUTPUT is cut back to the
    length it had on entry, so the caller retries from a truthful size instead of
    mistaking a sparse file for a finished download.
    """
    if have >= csize:
        return
    with open(output, "r+b" if os.path.exists(output) else "wb") as out:
        out.truncate(csize)
    todo = list(range(have, csize, PIECE_BYTES))
    lock = threading.Lock()
    errors = []

    def one(start):
        end = min(start + PIECE_BYTES, csize) - 1
        try:
            with fetch(data + start, data + end) as stream, open(output, "r+b") as out:
                out.seek(start)
                while chunk := stream.read(1 << 20):
                    out.write(chunk)
        except (OSError, http.client.HTTPException) as error:
            with lock:
                errors.append(error)

    with ThreadPoolExecutor(max_workers=PIECES_IN_FLIGHT) as pool:
        list(pool.map(one, todo))
    if errors:
        with open(output, "r+b") as out:
            out.truncate(have)
        raise errors[0]


def download(data, method, csize, output):`
	src = strings.Replace(src, "def download(data, method, csize, output):", helper, 1)

	// 3) 换掉 method==0 的单流下载
	old := "        if have < csize:\n            with fetch(data + have, data + csize - 1) as stream, open(output, 'ab' if have else 'wb') as out:\n                while chunk := stream.read(1 << 20):\n                    out.write(chunk)"
	if strings.Contains(src, old) {
		src = strings.Replace(src, old, "        _fetch_stored(data, csize, have, output)", 1)
	} else {
		return false
	}
	if !strings.Contains(src, "_fetch_stored") {
		return false
	}
	// 无 BOM 写入
	return os.WriteFile(fetch, []byte(src), 0644) == nil
}

// patchedFiles 需要哈希豁免的 release 内文件（我们改过它们）
var patchedFiles = []string{
	"tools/release/assemble.py",
	"tools/ipsw/fetch.py",
	"tools/ipsw/aea.py",
	"hackios-xnu-kernel/xnuloader/mkstandalone.py",
}

// Ensure-PatchExemption：给 assemble.py 注入 PATCHED 哈希豁免列表
func (a *App) ensurePatchExemption() bool {
	asm := a.cfg.RelDir + string(os.PathSeparator) + "tools" + string(os.PathSeparator) + "release" + string(os.PathSeparator) + "assemble.py"
	data, err := os.ReadFile(asm)
	if err != nil {
		return false
	}
	at := strings.ReplaceAll(string(data), "\r\n", "\n")

	// 就绪判定必须只看 PATCHED 那一行。
	// 之前用 strings.Contains(at, f) 全文搜索，而 "tools/ipsw/aea.py" 这种名字
	// 在 assemble.py 里本来就有引用，会误命中，导致列表没更新却判定为已就绪。
	if a.patchListComplete(at) {
		return true
	}

	wantList := `PATCHED = ("` + strings.Join(patchedFiles, `", "`) + `")`
	if strings.Contains(at, "PATCHED =") {
		// 已有列表：整段替换成完整列表
		start := strings.Index(at, "PATCHED = (")
		if start < 0 {
			return false
		}
		end := strings.Index(at[start:], ")\n")
		if end < 0 {
			return false
		}
		end = start + end + 1
		at = at[:start] + wantList + at[end:]
	} else {
		anchor := `DMGS = ("os", "systemos", "appos")`
		if !strings.Contains(at, anchor) {
			return false
		}
		at = strings.Replace(at, anchor, wantList+"\n"+anchor, 1)
	}

	loop := `        if rel != "manifest.json" and digest(RELEASE / rel) != want:`
	loopNew := `        if digest(path) != want:`
	if !strings.Contains(at, "if rel in PATCHED") {
		guard := "        if rel in PATCHED and os.environ.get(\"HACKIOS_ALLOW_PATCHED\") == \"1\":\n            continue\n"
		switch {
		case strings.Contains(at, loop):
			// v0.2.6 的校验写法
			at = strings.Replace(at, loop, guard+loop, 1)
		case strings.Contains(at, loopNew):
			// v0.2.8 改成先 path.is_file() 再比对 digest(path)
			at = strings.Replace(at, loopNew, guard+loopNew, 1)
		default:
			return false
		}
	}

	if !a.patchListComplete(at) {
		return false
	}
	return a.writeWithProbe(asm, at)
}

// patchListComplete 只看 PATCHED = (...) 这一行，判断它是否包含了所有要豁免的文件。
//
// 不能用全文搜索：assemble.py 里本来就有 "tools/ipsw/aea.py" 之类的路径引用，
// 全文 Contains 会误判为「已经加过了」，从而跳过列表更新，最终仍报哈希不符。
func (a *App) patchListComplete(src string) bool {
	i := strings.Index(src, "PATCHED = (")
	if i < 0 {
		return false
	}
	j := strings.Index(src[i:], ")")
	if j < 0 {
		return false
	}
	line := src[i : i+j+1]
	for _, f := range patchedFiles {
		if !strings.Contains(line, f) {
			return false
		}
	}
	return true
}

// ensureWifiArg 把 wifi=1 注入上游 mkstandalone.py 的默认 cmdline。
//
// 上游 v0.2.6 的 DEFAULT_CMDLINE 有 wifi_mlo=1 / wifi_station=1，却没有 wifi=1；
// v0.3.x 换成 wifi_awdl=1，同样没有 wifi=1。而 release 里的
// root/LaunchDaemons/com.annibale.wifi.plist 写明：内核参数带 wifi=1 时 configd
// 才会配置射频接口，否则 net_test wifi 启动即退出，iOS 里搜不到任何 Wi-Fi。
// 实测补上后 Wi-Fi 能正常搜到并连上，所以这里在合成前统一注入。
func (a *App) ensureWifiArg() bool {
	p := a.cfg.RelDir + string(os.PathSeparator) + "hackios-xnu-kernel" +
		string(os.PathSeparator) + "xnuloader" + string(os.PathSeparator) + "mkstandalone.py"
	data, err := os.ReadFile(p)
	if err != nil {
		return false
	}
	src := strings.ReplaceAll(string(data), "\r\n", "\n")
	if strings.Contains(src, "wifi=1 ") {
		return true // 已注入
	}
	// 在 wifi_mlo=1 前插入；找不到依次退回 wifi_station=1 / wifi_awdl=1 前。
	// v0.3.x 的 DEFAULT_CMDLINE 去掉了 wifi_mlo/wifi_station，换成 wifi_awdl=1，
	// 但 wifi.plist 仍要求内核参数带 wifi=1，所以第三路锚点必须留着。
	anchor := `wifi_mlo=1 `
	if !strings.Contains(src, anchor) {
		anchor = `wifi_station=1 `
		if !strings.Contains(src, anchor) {
			anchor = `wifi_awdl=1 `
			if !strings.Contains(src, anchor) {
				return false
			}
		}
	}
	src = strings.Replace(src, anchor, "wifi=1 "+anchor, 1)
	if !strings.Contains(src, "wifi=1 ") {
		return false
	}
	if !a.writeWithProbe(p, src) {
		return false
	}
	// 文件改了，必须让 release 哈希校验放过它
	return a.ensurePatchExemption()
}

// Enable-WindowsSupport：给 assemble.py 注入 windows_modes（Windows chmod 无效的根因修复）
func (a *App) enableWindowsSupport() bool {
	asm := a.cfg.RelDir + string(os.PathSeparator) + "tools" + string(os.PathSeparator) + "release" + string(os.PathSeparator) + "assemble.py"
	data, err := os.ReadFile(asm)
	if err != nil {
		return false
	}
	at := strings.ReplaceAll(string(data), "\r\n", "\n")
	if strings.Contains(at, "def windows_modes") {
		return true // 已打过
	}

	// 1) import
	if !strings.Contains(at, "import hashlib\n") {
		at = strings.Replace(at, "import json", "import hashlib\nimport json", 1)
	}
	if !strings.Contains(at, "import stat\n") {
		at = strings.Replace(at, "import subprocess", "import stat\nimport subprocess", 1)
	}

	// 2) var_skeleton：二进制读写 + 反斜杠换斜杠
	oldSkel := `    with open(listing, "w") as out:`
	if !strings.Contains(at, oldSkel) {
		return false
	}
	at = strings.Replace(at, oldSkel, `    with open(listing, "wb") as out:`, 1)

	oldRet := `    return run([sys.executable, U / "ios26/full-system.py", "skeleton", listing], capture_output=True, text=True).stdout`
	if !strings.Contains(at, oldRet) {
		return false
	}
	fixLines := `    fixed = []
    for line in listing.read_bytes().split(b"\n"):
        if line.startswith(b"Path = "):
            line = b"Path = " + line[7:].replace(b"\\", b"/")
        fixed.append(line)
    listing.write_bytes(b"\n".join(fixed))
`
	at = strings.Replace(at, oldRet, fixLines+"\n"+oldRet, 1)

	// 3) windows_modes 辅助函数
	anchorFn := `def firmware(args, recipes, work):`
	if !strings.Contains(at, anchorFn) {
		return false
	}
	helper := `def windows_modes(work, staging, entries, recipes):
    """Give mkapfs the modes the release tree had, and digest the tree by those.

    chmod on Windows only flips the read-only attribute, so every file reaches
    mkapfs as 0666 and every directory as 0777: launchd, its daemons and the
    helper binaries would not be executable.  mkapfs takes the right modes via
    NAME=DIR,manifest=FILE (mode with type bits, uid, gid, path, link target).
    """
    kinds = {rel: kind for rel, kind, _mode, _target in entries}
    modes_of = {rel: mode for rel, _kind, mode, _target in entries}
    for r in recipes:
        kinds.setdefault(r["path"], "file")
        modes_of.setdefault(r["path"], 0o644)
    bits = {"dir": stat.S_IFDIR, "file": stat.S_IFREG, "link": stat.S_IFLNK}
    table = work / "modes.txt"
    lines = []
    for rel in sorted(modes_of, key=lambda p: (p.count("/"), p)):
        line = f"{bits[kinds[rel]] | modes_of[rel]:o}\t0\t0\t{rel}"
        if kinds[rel] == "link":
            line += "\t" + next(t for r, _k, _m, t in entries if r == rel)
        lines.append(line)
    table.write_text("\n".join(lines) + "\n", encoding="utf-8", newline="\n")
    hasher = hashlib.sha256()
    for rel, kind, mode, target in localfiles.tree(staging):
        hasher.update(f"{rel}\0{kind}\0{modes_of.get(rel, mode):o}\0{target}\0".encode())
        if kind == "file":
            hasher.update(hashlib.sha256((staging / rel).read_bytes()).digest())
    return hasher.hexdigest(), table


`
	at = strings.Replace(at, anchorFn, helper+anchorFn, 1)

	// 4) build：把 modes 交给 mkapfs
	oldVol := `        root_image = args.output / "root.apfs"
        run([sys.executable, U / "tools/apfs/mkapfs.py", "-z", "--plain", "fw", "-o", root_image,
             f"{manifest['volume']}={staging}"], stdout=subprocess.DEVNULL)`
	if !strings.Contains(at, oldVol) {
		return false
	}
	newVol := `        volume_spec = f"{manifest['volume']}={staging}"
        if os.name == "nt":
            tree_sha, modes = windows_modes(work, staging, entries, recipes)
            volume_spec += f",manifest={modes}"
        root_image = args.output / "root.apfs"
        run([sys.executable, U / "tools/apfs/mkapfs.py", "-z", "--plain", "fw", "-o", root_image,
             volume_spec], stdout=subprocess.DEVNULL)`
	at = strings.Replace(at, oldVol, newVol, 1)

	if !strings.Contains(at, "def windows_modes") {
		return false
	}
	if !a.writeWithProbe(asm, at) {
		return false
	}
	// 文件已改动，必须让 release 哈希校验放过它
	if !a.ensurePatchExemption() {
		a.log.Warn("豁免没注入成功，合成会因 assemble.py 哈希不符而失败")
		return false
	}
	return true
}

// ensureLzfseImport 让 aea.py 优先用 Python 的 lzfse 扩展，而不是 ctypes 找系统 DLL。
//
// Windows 上常见的 lzfse.dll 解码结果是错的（长度对、内容错），会让 os.dmg
// 解密报 cluster/segment checksum 失败。工具内置的 lzfse 扩展配合这里的
// import 分支才能真正生效——只装包不改 aea.py 是没用的。
func (a *App) ensureLzfseImport() bool {
	p := a.cfg.RelDir + string(os.PathSeparator) + "tools" +
		string(os.PathSeparator) + "ipsw" + string(os.PathSeparator) + "aea.py"
	data, err := os.ReadFile(p)
	if err != nil {
		return false
	}
	src := strings.ReplaceAll(string(data), "\r\n", "\n")
	if strings.Contains(src, "_lz.decompress") {
		return true // 已打过
	}

	anchor := `    args = [ctypes.c_char_p, ctypes.c_size_t, ctypes.c_char_p, ctypes.c_size_t, ctypes.c_void_p]`
	if !strings.Contains(src, anchor) {
		return false
	}
	patched := `    # 优先用 Python 的 lzfse 扩展（工具随包解包并加入 PYTHONPATH）。
    # 原来的 ctypes 分支会加载系统 lzfse.dll，而 Windows 上常见的那个版本
    # 解码结果是错的，会让 os.dmg 解密报 checksum 失败。
    try:
        import lzfse as _lz

        def _decode_py(data, size):
            out = _lz.decompress(data)
            check(len(out) == size, f"LZFSE segment decoded to {len(out)} bytes, expected {size}")
            return out

        return _decode_py
    except ImportError:
        pass
` + anchor
	src = strings.Replace(src, anchor, patched, 1)
	if !a.writeWithProbe(p, src) {
		return false
	}
	return a.ensurePatchExemption()
}
// ensureMkpayloadFchmod 修 mkpayload.py 在 Windows 上调用 os.fchmod 崩溃。
//
// Windows 没有 fchmod，Python 在那边根本没有这个属性，
// 合成到写 payload 时会抛 AttributeError，后面整条链路都停。
// 改成：Windows 用 os.chmod(路径)，其它平台保持 fchmod(fileno)。
func (a *App) ensureMkpayloadFchmod() bool {
	p := filepath.Join(a.cfg.RelDir, "hackios-xnu-kernel", "xnuloader", "mkpayload.py")
	data, err := os.ReadFile(p)
	if err != nil {
		return false
	}
	src := strings.ReplaceAll(string(data), "\r\n", "\n")
	if strings.Contains(src, "os.chmod(out.name") {
		return true // 已打过
	}
	old := `        os.fchmod(out.fileno(), 0o600)`
	if !strings.Contains(src, old) {
		return false
	}
	patched := `        if os.name == "nt":
            os.chmod(out.name, 0o600)
        else:
            os.fchmod(out.fileno(), 0o600)`
	src = strings.Replace(src, old, patched, 1)
	if !a.writeWithProbe(p, src) {
		return false
	}
	return a.ensurePatchExemption()
}

// ensureMkapfsThreadPool 修 mkapfs.py 在 Windows 上用 ProcessPoolExecutor 崩溃。
//
// 现象：BrokenProcessPool / "TypeError: attribute name must be string, not 'code'"
// / "get_ident returned a result with an exception set"。
// 根因是 Windows 的 spawn 启动方式会重新导入主模块，进程池里的子进程
// 在导入阶段就炸了。
//
// 改用线程池：压缩走 zlib（C 扩展，会释放 GIL），并行度基本不受影响。
func (a *App) ensureMkapfsThreadPool() bool {
	p := filepath.Join(a.cfg.RelDir, "hackios-xnu-userland", "tools", "apfs", "mkapfs.py")
	data, err := os.ReadFile(p)
	if err != nil {
		return false
	}
	src := strings.ReplaceAll(string(data), "\r\n", "\n")
	if strings.Contains(src, "ThreadPoolExecutor()") {
		return true // 已打过
	}
	old := `            pool = concurrent.futures.ProcessPoolExecutor()`
	if !strings.Contains(src, old) {
		return false
	}
	patched := `            # Windows 上 ProcessPoolExecutor 会因 spawn 重新导入主模块而崩
            # （BrokenProcessPool / get_ident 异常），这里改用线程池：
            # zlib 是 C 扩展，压缩时释放 GIL，并行度仍然够。
            import os as _os
            if _os.name == "nt":
                pool = concurrent.futures.ThreadPoolExecutor()
            else:
                pool = concurrent.futures.ProcessPoolExecutor()`
	src = strings.Replace(src, old, patched, 1)
	if !a.writeWithProbe(p, src) {
		return false
	}
	return a.ensurePatchExemption()
}