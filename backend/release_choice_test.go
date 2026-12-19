package backend

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestKnownReleasesHasTestPackage v0.3.4-rpmb.1 在白名单里且 SHA 完整；默认版本仍是 v0.3.3。
func TestKnownReleasesHasTestPackage(t *testing.T) {
	rel, ok := KnownReleases[testReleaseVer]
	if !ok {
		t.Fatalf("KnownReleases 缺少 %s", testReleaseVer)
	}
	if rel.Name != "hackios-k90-v0.3.4-rpmb.1.tar.gz" {
		t.Errorf("包名不对：%s", rel.Name)
	}
	if len(rel.Sha) != 64 {
		t.Errorf("SHA 长度不对：%d", len(rel.Sha))
	}
	if LatestReleaseVer != "v0.3.3" {
		t.Errorf("默认版本应保持 v0.3.3，当前 %s", LatestReleaseVer)
	}
}

// TestPickReleaseChoice 输入解析：1/空/0.3.3 → 正式版；2/0.3.4/rpmb → 测试包；超时 → 正式版。
func TestPickReleaseChoice(t *testing.T) {
	official, testVer := "v0.3.3", testReleaseVer
	cases := []struct {
		in   string
		ok   bool
		want string
	}{
		{"1", true, official},
		{"", true, official},
		{"0.3.3", true, official},
		{"2", true, testVer},
		{" 2 ", true, testVer},
		{"0.3.4", true, testVer},
		{"v0.3.4-rpmb.1", true, testVer},
		{"rpmb", true, testVer},
		{"whatever", true, official},
		{"2", false, official}, // 超时按正式版
	}
	for _, c := range cases {
		if got := pickReleaseChoice(c.in, c.ok, official, testVer); got != c.want {
			t.Errorf("pickReleaseChoice(%q, %v) = %q，期望 %q", c.in, c.ok, got, c.want)
		}
	}
}

// TestApplyReleaseChoice 切换版本会同步 Release 与 RelDir；未知版本不改任何东西。
func TestApplyReleaseChoice(t *testing.T) {
	dir := t.TempDir()
	a := &App{cfg: &Config{WorkDir: dir, Release: KnownReleases[LatestReleaseVer], RelDir: filepath.Join(dir, "hackios-k90-v0.3.3")}}
	if !a.applyReleaseChoice(testReleaseVer) {
		t.Fatal("applyReleaseChoice 应接受测试包版本")
	}
	if a.cfg.Release.Ver != testReleaseVer {
		t.Errorf("Release.Ver = %q", a.cfg.Release.Ver)
	}
	if !strings.HasSuffix(a.cfg.RelDir, "hackios-k90-"+testReleaseVer) {
		t.Errorf("RelDir = %q", a.cfg.RelDir)
	}
	before := a.cfg.Release
	if a.applyReleaseChoice("v9.9.9") {
		t.Error("未知版本不应被接受")
	}
	if a.cfg.Release != before {
		t.Error("未知版本不应改动 cfg.Release")
	}
}

// TestReleaseChoicePersist 选择落盘与读取；非法值忽略。
func TestReleaseChoicePersist(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	if got := loadReleaseChoice(); got != "" {
		t.Fatalf("没有记录时应返回空，got %q", got)
	}
	saveReleaseChoice(testReleaseVer)
	if got := loadReleaseChoice(); got != testReleaseVer {
		t.Errorf("loadReleaseChoice() = %q，期望 %q", got, testReleaseVer)
	}
	saveReleaseChoice("v9.9.9") // 不在白名单，应被忽略
	if got := loadReleaseChoice(); got != testReleaseVer {
		t.Errorf("非法值不应覆盖已有选择，got %q", got)
	}
	// 文件内容被改成非法值：读取时忽略
	if err := os.WriteFile(releaseChoicePath(), []byte("garbage"), 0644); err != nil {
		t.Fatal(err)
	}
	if got := loadReleaseChoice(); got != "" {
		t.Errorf("非法文件内容应返回空，got %q", got)
	}
}
