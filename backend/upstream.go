package backend

// 上游 release 自动跟随：启动时查 GitHub API 拿最新版本和校验值。
// 查不到（离线 / 限流 / 无 digest）就回退内置 KnownReleases 表，绝不阻塞或拖垮启动。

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

// fetchUpstreamRelease 查询上游最新 release。
// 返回 (Release, true) 表示成功；内置表里有同名版本时以内置表为准（SHA 经过本机验证）。
func fetchUpstreamRelease() (Release, bool) {
	client := &http.Client{Timeout: 6 * time.Second}
	resp, err := client.Get(upstreamAPI)
	if err != nil {
		return Release{}, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Release{}, false
	}
	var data ghRelease
	if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
		return Release{}, false
	}
	ver := strings.TrimSpace(data.TagName)
	if ver == "" {
		return Release{}, false
	}
	// 内置表里有这个版本，直接用表里的（Name/SHA 都验证过）
	if r, ok := KnownReleases[ver]; ok && r.Sha != "" {
		return r, true
	}
	// 表里没有：从 API 结果拼出来，digest 必需
	name, sha := "", ""
	for _, a := range data.Assets {
		if strings.HasSuffix(a.Name, ".tar.gz") {
			name = a.Name
			if strings.HasPrefix(a.Digest, "sha256:") {
				sha = strings.TrimPrefix(a.Digest, "sha256:")
			}
			break
		}
	}
	if name == "" {
		name = "hackios-k90-" + ver + ".tar.gz"
	}
	if len(sha) != 64 {
		// 没有可信 SHA，不敢自动用新版本
		return Release{}, false
	}
	return Release{Ver: ver, Name: name, Sha: sha, Repo: upstreamRepo}, true
}
