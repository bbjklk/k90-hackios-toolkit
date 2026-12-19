package backend

// 上游版本选择。
//
// 默认用 v0.3.3（上游 Latest 正式版）；部署时可以选 v0.3.4-rpmb.1（上游的
// pre-release 测试包，修基带掉线 #20，作者注明未上机验证）。
// 选择保存在 %LOCALAPPDATA%\hackios\release-choice.txt，下次启动沿用，
// 这样「重刷 boot」之类后续操作也能找到对应版本的解包目录。

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// testReleaseVer 可选的上游测试包版本
const testReleaseVer = "v0.3.4-rpmb.1"

// releaseChoicePath 记住上次选择的上游版本
func releaseChoicePath() string {
	local := os.Getenv("LOCALAPPDATA")
	if local == "" {
		return ""
	}
	return filepath.Join(local, "hackios", "release-choice.txt")
}

// loadReleaseChoice 读取上次选的上游版本；不在白名单里的值一律忽略
func loadReleaseChoice() string {
	p := releaseChoicePath()
	if p == "" {
		return ""
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	v := strings.TrimSpace(string(data))
	if _, ok := KnownReleases[v]; !ok {
		return ""
	}
	return v
}

// saveReleaseChoice 记住这次选的上游版本
func saveReleaseChoice(ver string) {
	p := releaseChoicePath()
	if p == "" {
		return
	}
	if _, ok := KnownReleases[ver]; !ok {
		return
	}
	_ = os.MkdirAll(filepath.Dir(p), 0755)
	_ = os.WriteFile(p, []byte(ver), 0644)
}

// applyReleaseChoice 切换当前使用的上游版本，并同步解包目录 RelDir
func (a *App) applyReleaseChoice(ver string) bool {
	rel, ok := KnownReleases[ver]
	if !ok {
		return false
	}
	a.cfg.Release = rel
	a.cfg.RelDir = filepath.Join(a.cfg.WorkDir, "hackios-k90-"+rel.Ver)
	return true
}

// pickReleaseChoice 把用户输入解析成版本号。
// 1 / 空 / 0.3.3 → 正式版；2 / 0.3.4 / rpmb → 测试包；其它或超时 → 正式版。
func pickReleaseChoice(input string, ok bool, official, testVer string) string {
	if !ok {
		return official
	}
	s := strings.ToLower(strings.TrimSpace(input))
	switch {
	case s == "2":
		if testVer != "" {
			return testVer
		}
	case strings.Contains(s, "0.3.4"), strings.Contains(s, "rpmb"):
		if testVer != "" {
			return testVer
		}
	}
	return official
}

// chooseReleaseVersion 部署前让用户选上游版本。
func (a *App) chooseReleaseVersion() {
	official := KnownReleases[LatestReleaseVer]
	_, hasTest := KnownReleases[testReleaseVer]
	a.log.Section("选择上游版本")
	a.log.Note(fmt.Sprintf("  1 = %s（正式版，推荐）", official.Ver))
	if hasTest {
		a.log.Note(fmt.Sprintf("  2 = %s（测试包：修基带掉线 #20，作者注明未上机验证）", testReleaseVer))
	}
	ans, ok := a.askText("请输入 1 或 2（直接回车 = 1）")
	testVer := ""
	if hasTest {
		testVer = testReleaseVer
	}
	if !ok {
		a.log.Warn("没有收到输入，默认使用正式版 " + official.Ver)
	}
	ver := pickReleaseChoice(ans, ok, official.Ver, testVer)
	if !a.applyReleaseChoice(ver) {
		return
	}
	saveReleaseChoice(ver)
	if ver == testReleaseVer && hasTest {
		a.log.Warn("已选择测试包 " + ver + "：作者注明尚未上机验证，出问题请保留旧引导镜像。")
	} else {
		a.log.Ok("已选择上游版本：" + ver)
	}
}
