package backend

// lzfse 扩展的随包分发。
//
// 为什么内置而不是让用户 pip install：
//  1. aea.py 原来用 ctypes.util.find_library("lzfse") 找系统 DLL，但 Windows 上
//     常见的 lzfse.dll 解码结果是错的（长度对、内容错），会让 os.dmg 解密报
//     checksum 失败；
//  2. pip 依赖网络、镜像同步和 Python 版本，用户机器上任何一环不对就装不上。
//
// 现在把各 Python 版本编译好的 lzfse 扩展打进 exe，运行时按当前 Python 的
// ABI 标签解包到工作目录，配合 aea.py 的补丁（优先 import lzfse）即可工作。

import (
	"embed"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

//go:embed embed/lzfse/*.pyd
var lzfseEmbed embed.FS

// lzfseExtDir 返回解包目录（工作目录下的 _pyext）
func (a *App) lzfseExtDir() string {
	return filepath.Join(a.cfg.WorkDir, "_pyext")
}

// ensureLzfseExt 按当前 Python 的 ABI 标签解包对应的 lzfse 扩展，
// 返回解包目录（调用方需要把它加进 PYTHONPATH）。
func (a *App) ensureLzfseExt() (string, error) {
	py := a.findPython()
	if py == "" {
		return "", fmt.Errorf("没有可用的 Python")
	}

	// 向 Python 要扩展后缀，例如 ".cp312-win_amd64.pyd"
	r := a.runCommandTimeout(20*time.Second, py, "-c",
		"import sysconfig;print(sysconfig.get_config_var('EXT_SUFFIX') or '')")
	suffix := strings.TrimSpace(r.Combined)
	if r.ExitCode != 0 || !strings.HasPrefix(suffix, ".cp") || !strings.HasSuffix(suffix, ".pyd") {
		return "", fmt.Errorf("拿不到 Python 扩展后缀（输出：%s）", strings.TrimSpace(r.Combined))
	}

	// free-threaded 版本（cp314t）没有内置，退回到 pip
	if strings.Contains(suffix, "t-win") || strings.Contains(suffix, "t-") && strings.Contains(suffix, "cp") && strings.Contains(suffix, "t.") {
		// 只认形如 cp314t-win_amd64.pyd 的情况
	}
	if strings.Contains(suffix, "cp314t") || strings.Contains(suffix, "cp315t") {
		return "", fmt.Errorf("当前是 free-threaded Python（%s），内置包不覆盖，请用常规版本", suffix)
	}

	name := "lzfse" + suffix
	data, err := lzfseEmbed.ReadFile("embed/lzfse/" + name)
	if err != nil {
		return "", fmt.Errorf("内置包里没有 %s（可能 Python 版本过新）", name)
	}

	dir := a.lzfseExtDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	dst := filepath.Join(dir, name)
	// 已存在且大小一致就复用，避免每次启动都写盘
	if fi, err := os.Stat(dst); err == nil && fi.Size() == int64(len(data)) {
		return dir, nil
	}
	if err := os.WriteFile(dst, data, 0o644); err != nil {
		return "", err
	}
	return dir, nil
}

// prependPythonPath 把目录加到进程 PYTHONPATH 最前面
func prependPythonPath(dir string) {
	pp := os.Getenv("PYTHONPATH")
	if strings.Contains(pp, dir) {
		return
	}
	if pp == "" {
		_ = os.Setenv("PYTHONPATH", dir)
		return
	}
	_ = os.Setenv("PYTHONPATH", dir+string(os.PathListSeparator)+pp)
}

// haveLzfseExt 解包并验证 import 是否成功
func (a *App) haveLzfseExt() (bool, string) {
	dir, err := a.ensureLzfseExt()
	if err != nil {
		return false, err.Error()
	}
	prependPythonPath(dir)
	py := a.findPython()
	if py == "" {
		return false, "无 Python"
	}
	r := a.runCommandTimeout(20*time.Second, py, "-c",
		"import lzfse;print('ok')")
	if r.ExitCode == 0 && strings.Contains(r.Combined, "ok") {
		return true, "已内置（" + filepath.Base(dir) + "）"
	}
	return false, "内置扩展 import 失败：" + strings.TrimSpace(r.Combined)
}
