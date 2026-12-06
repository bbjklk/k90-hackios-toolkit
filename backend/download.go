package backend

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// sha256Lower 计算文件 SHA-256 小写十六进制（等价 Get-FileHash ... .ToLower()）
func sha256Lower(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// saveWithProgress 带进度的下载（对应 Save-WithProgress）
func (a *App) saveWithProgress(ctx context.Context, url, outFile, label string) (int64, error) {
	client := &http.Client{Timeout: 2 * time.Hour}
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return 0, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return 0, fmt.Errorf("HTTP %d %s", resp.StatusCode, resp.Status)
	}
	out, err := os.Create(outFile)
	if err != nil {
		return 0, err
	}
	defer out.Close()

	buf := make([]byte, 1<<20)
	var done int64
	total := resp.ContentLength
	start := time.Now()
	lastTick := int64(0)
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := out.Write(buf[:n]); werr != nil {
				return done, werr
			}
			done += int64(n)
		}
		elapsedMs := time.Since(start).Milliseconds()
		if elapsedMs-lastTick >= 400 {
			lastTick = elapsedMs
			spd := float64(done) / time.Since(start).Seconds()
			if total > 0 {
				pct := int(100 * done / total)
				detail := fmt.Sprintf("%.1f/%.1f MB  %.1f MB/s", float64(done)/(1<<20), float64(total)/(1<<20), spd/(1<<20))
				a.log.Progress(label, pct, detail)
			} else {
				a.log.Progress(label, -1, fmt.Sprintf("%.1f MB  %.1f MB/s", float64(done)/(1<<20), spd/(1<<20)))
			}
		}
		if readErr != nil {
			if readErr == io.EOF {
				break
			}
			return done, readErr
		}
	}
	return done, nil
}

// downloadWithMirrors 镜像回退下载（对应 Invoke-DownloadWithMirrors）
func (a *App) downloadWithMirrors(ctx context.Context, path, outFile, label string) error {
	var lastErr error
	for _, m := range Mirrors {
		url := m + path
		host := "GitHub 直连"
		if m != "" {
			host = strings.TrimRight(m, "/")
		}
		if a.cfg.DryRun {
			a.log.Note("[DryRun] 会尝试 " + host)
			continue
		}
		a.log.Note("尝试 " + host)
		bytes, err := a.saveWithProgress(ctx, url, outFile, label)
		if err == nil && bytes >= 1024 {
			a.log.Ok(fmt.Sprintf("完成：%.1f MB（来源 %s）", float64(bytes)/(1<<20), host))
			return nil
		}
		if err == nil {
			err = fmt.Errorf("下载内容过小（%d 字节）", bytes)
		}
		lastErr = err
		a.log.Warn(host + " 失败：" + fmtErr(err))
		_ = os.Remove(outFile)
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("所有下载源都失败")
	}
	return fmt.Errorf("所有下载源都失败。最后一个错误：%s", fmtErr(lastErr))
}

// findExistingRelease 在本机找已有 release（对应 Find-ExistingRelease）
func (a *App) findExistingRelease(name, sha string) string {
	var cands []string
	memFile := filepath.Join(os.Getenv("LOCALAPPDATA"), "hackios", "release-path.txt")
	if data, err := os.ReadFile(memFile); err == nil {
		cands = append(cands, strings.TrimSpace(string(data)))
	}
	cands = append(cands, filepath.Join(a.cfg.WorkDir, name))
	// 工作目录子目录
	if entries, err := os.ReadDir(a.cfg.WorkDir); err == nil {
		for _, e := range entries {
			if e.IsDir() {
				cands = append(cands, filepath.Join(a.cfg.WorkDir, e.Name(), name))
			}
		}
	}
	// 父目录及匹配的子目录
	parent := filepath.Dir(a.cfg.WorkDir)
	cands = append(cands, filepath.Join(parent, name))
	if entries, err := os.ReadDir(parent); err == nil {
		for _, e := range entries {
			if e.IsDir() && (strings.Contains(strings.ToLower(e.Name()), "hackios") ||
				strings.Contains(strings.ToLower(e.Name()), "k90") ||
				strings.Contains(strings.ToLower(e.Name()), "ipsw")) {
				cands = append(cands, filepath.Join(parent, e.Name(), name))
			}
		}
	}
	seen := map[string]bool{}
	for _, p := range cands {
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		if _, err := os.Stat(p); err != nil {
			continue
		}
		if h, err := sha256Lower(p); err == nil && strings.EqualFold(h, sha) {
			return p
		}
	}
	return ""
}

// rememberReleasePath 记住 release 路径（对应 $mem 写入）
func (a *App) rememberReleasePath(path string) {
	memFile := filepath.Join(os.Getenv("LOCALAPPDATA"), "hackios", "release-path.txt")
	if memFile == "" {
		return
	}
	_ = os.MkdirAll(filepath.Dir(memFile), 0755)
	_ = os.WriteFile(memFile, []byte(path), 0644)
}

// verifySha256 校验文件哈希是否等于期望（对应 Step-Verify 的核心）
func verifySha256(path, expect string) (bool, string) {
	h, err := sha256Lower(path)
	if err != nil {
		return false, ""
	}
	return strings.EqualFold(h, expect), h
}
