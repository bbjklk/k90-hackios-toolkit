package backend

// 上游版本探测。
//
// 策略是「白名单 + 提示」：
//   - 只有内置 KnownReleases 里登记过、SHA 已验证的版本才会被自动使用
//   - 上游发了新版也不会自动跟，只记录下来在启动横幅提示
//
// 原因：跟随版本不等于跟随接口。上游若改了 assemble.py 的参数或目录结构，
// 自动切过去会在合成阶段失败，而失败点离刷写区很近，代价太大。
// 要支持新版，得先在本地跑通再把它加进 KnownReleases。

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"
)

const upstreamRepo = "https://github.com/iola1999/hackios-redmi-k90-annibale/releases/download"
const upstreamAPI = "https://api.github.com/repos/iola1999/hackios-redmi-k90-annibale/releases/latest"

type ghRelease struct {
	TagName string `json:"tag_name"`
	Assets  []struct {
		Name   string `json:"name"`
		Digest string `json:"digest"`
	} `json:"assets"`
}

// UpgradeNotice 上游版本探测结果
type UpgradeNotice struct {
	Latest string // 上游最新版本号（可能本工具还没适配）
	Adopted bool  // 该版本是否已在白名单里
}

// probeUpstream 查询上游最新版本。查不到返回 ok=false，调用方静默忽略。
func probeUpstream() (UpgradeNotice, bool) {
	client := &http.Client{Timeout: 6 * time.Second}
	resp, err := client.Get(upstreamAPI)
	if err != nil {
		return UpgradeNotice{}, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return UpgradeNotice{}, false
	}
	var data ghRelease
	if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
		return UpgradeNotice{}, false
	}
	ver := strings.TrimSpace(data.TagName)
	if ver == "" {
		return UpgradeNotice{}, false
	}
	_, adopted := KnownReleases[ver]
	return UpgradeNotice{Latest: ver, Adopted: adopted}, true
}

// resolveRelease 决定这次用哪个 release：
// 白名单里有就用白名单的（SHA 已验证），否则固定用 LatestReleaseVer。
func resolveRelease() (Release, *UpgradeNotice) {
	rel := KnownReleases[LatestReleaseVer]
	notice, ok := probeUpstream()
	if !ok {
		return rel, nil
	}
	if notice.Adopted {
		// 上游最新版就是我们适配的版本，没有新东西
		return KnownReleases[notice.Latest], nil
	}
	// 上游有新版本但没适配：仍用内置版本，把新版本号带出去提示
	return rel, &notice
}
