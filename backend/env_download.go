package backend

// 环境组件的按需下载。
//
// 设计取向是「保持单文件 + 只下缺的」：
//   - exe 始终是 10 MB 级别的单文件，不塞 Python / adb / 7z
//   - 缺什么才下什么，Python 约 25 MB，platform-tools 约 7.8 MB
//   - 国内优先走镜像（华为云 / 阿里云 / 腾讯云），官方源只做兜底
//
// 为什么不学那种 170 MB 的离线包：绝大多数用户机器上本来就有 Python 和 adb，
// 为了少数环境预置整套运行时，代价是所有人都要多下 150 MB。

import (
	"archive/zip"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// pythonVersion 下载用的 Python 版本
const pythonVersion = "3.12.7"

// sevenZipVersion 下载用的 7-Zip 版本（25.01，7-zip.org 官方 a/ 目录长期保留）
const sevenZipVersion = "2501"

// pythonMirrors 国内源优先，官方源兜底
func pythonMirrors() []string {
	f := "python-" + pythonVersion + "-amd64.exe"
	return []string{
		"https://mirrors.huaweicloud.com/python/" + pythonVersion + "/" + f,
		"https://mirrors.aliyun.com/python-release/windows/" + f,
		"https://www.python.org/ftp/python/" + pythonVersion + "/" + f,
	}
}

// platformToolsMirrors 同上
func platformToolsMirrors() []string {
	f := "platform-tools-latest-windows.zip"
	return []string{
		"https://mirrors.cloud.tencent.com/AndroidSDK/" + f,
		"https://dl.google.com/android/repository/" + f,
	}
}

// sevenZipMirrors 7-Zip 安装包下载源。
// 官方直连优先（7-zip.org 国内一般能通），GitHub 镜像兜底。
func sevenZipMirrors() []string {
	f := "7z" + sevenZipVersion + "-x64.exe"
	return []string{
		"https://www.7-zip.org/a/" + f,
		"https://ghfast.top/https://github.com/ip7z/7zip/releases/download/25.01/" + f,
		"https://ghproxy.net/https://github.com/ip7z/7zip/releases/download/25.01/" + f,
		"https://github.com/ip7z/7zip/releases/download/25.01/" + f,
	}
}

// shortURL 取 URL 的主机名，只用于日志
func shortURL(u string) string {
	if i := strings.Index(u, "://"); i >= 0 {
		u = u[i+3:]
	}
	if i := strings.IndexByte(u, '/'); i >= 0 {
		u = u[:i]
	}
	return u
}

// ensurePythonDownload 从国内镜像下载 Python 并静默安装。
//
// 安装参数：
//
//	/quiet            全静默
//	InstallAllUsers=0 装到当前用户（不需要管理员权限）
//	PrependPath=1     自动加进 PATH
//	Include_pip=1     带上 pip（后面装 cryptography 要用）
//	Include_test=0    不装测试套件，省几十 MB
func (a *App) ensurePythonDownload(ctx context.Context) bool {
	dest := filepath.Join(a.cfg.WorkDir, "python-"+pythonVersion+"-amd64.exe")

	for _, u := range pythonMirrors() {
		a.log.Step("下载 Python " + pythonVersion + "（" + shortURL(u) + "）")
		if _, err := a.saveWithProgress(ctx, u, dest, "Python "+pythonVersion); err != nil {
			a.log.Warn("下载失败：" + fmtErr(err))
			continue
		}
		st, err := os.Stat(dest)
		if err != nil || st.Size() < 10<<20 {
			a.log.Warn("下载到的文件不完整，换下一个源")
			_ = os.Remove(dest)
			continue
		}
		a.log.Ok(fmt.Sprintf("下载完成（%.1f MB），开始静默安装，约 1~3 分钟", float64(st.Size())/(1<<20)))
		r := a.runCommandTimeout(900*time.Second, dest,
			"/quiet", "InstallAllUsers=0", "PrependPath=1",
			"Include_pip=1", "Include_test=0")
		if r.ExitCode == 0 {
			a.refreshEnvPath()
			if py := a.findPython(); py != "" {
				a.log.Ok("Python 安装完成：" + py)
				a.log.Note("注意：新装的 Python 可能需要重开一次本工具才能被完全识别")
				return true
			}
			a.log.Warn("安装返回成功，但找不到 python.exe（可能要重开工具）")
			return true
		}
		a.log.Warn(fmt.Sprintf("静默安装失败（exit %d）", r.ExitCode))
		for _, l := range strings.Split(strings.TrimSpace(r.Combined), "\n") {
			if s := strings.TrimSpace(l); s != "" {
				a.log.Note("  " + s)
			}
		}
		return false
	}
	return false
}

// ensurePlatformToolsDownload 下载 platform-tools 并解压到工作目录。
func (a *App) ensurePlatformToolsDownload(ctx context.Context) bool {
	zipPath := filepath.Join(a.cfg.WorkDir, "platform-tools.zip")

	for _, u := range platformToolsMirrors() {
		a.log.Step("下载 platform-tools（" + shortURL(u) + "）")
		if _, err := a.saveWithProgress(ctx, u, zipPath, "platform-tools"); err != nil {
			a.log.Warn("下载失败：" + fmtErr(err))
			continue
		}
		st, err := os.Stat(zipPath)
		if err != nil || st.Size() < 3<<20 {
			a.log.Warn("下载到的压缩包不完整，换下一个源")
			_ = os.Remove(zipPath)
			continue
		}
		a.log.Ok(fmt.Sprintf("下载完成（%.1f MB），解压中", float64(st.Size())/(1<<20)))
		if err := unzipTo(zipPath, a.cfg.WorkDir); err != nil {
			a.log.Warn("解压失败：" + fmtErr(err))
			_ = os.Remove(zipPath)
			continue
		}
		_ = os.Remove(zipPath)

		dir := filepath.Join(a.cfg.WorkDir, "platform-tools")
		adb := filepath.Join(dir, "adb.exe")
		if !fileNonEmpty(adb) {
			a.log.Warn("解压后没找到 adb.exe，目录结构可能变了")
			return false
		}
		// 加进进程 PATH，本次运行立即可用
		if p := os.Getenv("PATH"); !strings.Contains(strings.ToLower(p), strings.ToLower(dir)) {
			_ = os.Setenv("PATH", dir+string(os.PathListSeparator)+p)
		}
		a.log.Ok("platform-tools 就绪：" + dir)
		a.log.Note("只对本次运行有效；想长期使用请把这个目录加进系统 PATH")
		return true
	}
	return false
}

// ensure7ZipDownload 下载 7-Zip 官方安装包并静默安装。
//
// winget 的源（cdn.winget.microsoft.com）国内经常连不上（0x80072efd），
// 直接下官方 exe 更稳。7-Zip 安装包是 NSIS 风格：/S 静默装到
// C:\Program Files\7-Zip，可能会弹一次 UAC。
func (a *App) ensure7ZipDownload(ctx context.Context) bool {
	dest := filepath.Join(a.cfg.WorkDir, "7z"+sevenZipVersion+"-x64.exe")
	for _, u := range sevenZipMirrors() {
		a.log.Step("下载 7-Zip（" + shortURL(u) + "）")
		if _, err := a.saveWithProgress(ctx, u, dest, "7-Zip"); err != nil {
			a.log.Warn("下载失败：" + fmtErr(err))
			continue
		}
		st, err := os.Stat(dest)
		if err != nil || st.Size() < 1<<20 {
			a.log.Warn("下载到的文件不完整，换下一个源")
			_ = os.Remove(dest)
			continue
		}
		a.log.Ok(fmt.Sprintf("下载完成（%.1f MB），开始静默安装", float64(st.Size())/(1<<20)))
		r := a.runCommandTimeout(300*time.Second, dest, "/S")
		if r.ExitCode == 0 {
			a.refreshEnvPath()
			if p := find7z(); p != "" {
				a.log.Ok("7-Zip 安装完成：" + p)
				return true
			}
			a.log.Warn("安装返回成功，但没找到 7z.exe（可能要重开本工具）")
			return true
		}
		a.log.Warn(fmt.Sprintf("静默安装失败（exit %d）", r.ExitCode))
		for _, l := range strings.Split(strings.TrimSpace(r.Combined), "\n") {
			if s := strings.TrimSpace(l); s != "" {
				a.log.Note("  " + s)
			}
		}
		return false
	}
	return false
}

// unzipTo 把 zip 解到目标目录（保留相对路径）。
func unzipTo(zipPath, dest string) error {
	r, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	defer r.Close()
	for _, f := range r.File {
		// 防路径穿越
		clean := filepath.Clean(f.Name)
		if strings.HasPrefix(clean, "..") || filepath.IsAbs(clean) {
			continue
		}
		out := filepath.Join(dest, clean)
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(out, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		w, err := os.Create(out)
		if err != nil {
			rc.Close()
			return err
		}
		_, err = io.Copy(w, rc)
		rc.Close()
		w.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

// downloadEnvComponent 按组件名走对应的下载流程。
//
// 返回值：true 表示「已经处理过」（成功或明确失败并给出说明），
// 调用方据此决定是否还要退回 winget。
func (a *App) downloadEnvComponent(ctx context.Context, name string) bool {
	switch name {
	case "Python":
		return a.ensurePythonDownload(ctx)
	case "adb", "fastboot":
		return a.ensurePlatformToolsDownload(ctx)
	case "7-Zip":
		return a.ensure7ZipDownload(ctx)
	}
	return false
}

// 编译期确认 exec 被用到（yeoman 里 findPython 走 exec.LookPath）
var _ = exec.LookPath
