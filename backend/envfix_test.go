package backend

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSevenZipMirrors 7-Zip 下载源：官方直连排第一，GitHub 镜像兜底。
func TestSevenZipMirrors(t *testing.T) {
	mirrors := sevenZipMirrors()
	if len(mirrors) < 2 {
		t.Fatalf("下载源太少：%d", len(mirrors))
	}
	wantFile := "7z" + sevenZipVersion + "-x64.exe"
	if !strings.Contains(mirrors[0], "www.7-zip.org/a/"+wantFile) {
		t.Errorf("首个源应为 7-zip.org 官方：%s", mirrors[0])
	}
	hasMirror := false
	for _, u := range mirrors[1:] {
		if !strings.HasSuffix(u, wantFile) {
			t.Errorf("文件名不对：%s", u)
		}
		if strings.Contains(u, "ghfast.top") || strings.Contains(u, "ghproxy.net") {
			hasMirror = true
		}
	}
	if !hasMirror {
		t.Error("缺少 GitHub 镜像兜底源")
	}
}

// TestFind7zFromPath PATH 里有 7z 时直接命中，不再扫盘。
func TestFind7zFromPath(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "7z.exe")
	if err := os.WriteFile(fake, []byte("fake"), 0644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	got := find7z()
	if !strings.EqualFold(got, fake) {
		t.Errorf("find7z() = %q，期望 %q", got, fake)
	}
}

// TestDmgsReady 三个 dmg 都非空才算就绪；缺一个都不算。
func TestDmgsReady(t *testing.T) {
	dir := t.TempDir()
	a := &App{cfg: &Config{RelDir: dir}}
	if a.dmgsReady() {
		t.Fatal("空目录不应判为 dmg 就绪")
	}
	ipsw := filepath.Join(dir, "ipsw")
	if err := os.MkdirAll(ipsw, 0755); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"os.dmg", "systemos.dmg"} {
		if err := os.WriteFile(filepath.Join(ipsw, n), []byte("x"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if a.dmgsReady() {
		t.Fatal("缺 appos.dmg 时不应判为就绪")
	}
	if err := os.WriteFile(filepath.Join(ipsw, "appos.dmg"), []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	if !a.dmgsReady() {
		t.Fatal("三个 dmg 都非空时应判为就绪")
	}
}
