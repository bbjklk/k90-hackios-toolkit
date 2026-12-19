package backend

import "testing"

func TestDataNeedsExpand(t *testing.T) {
	const gib = int64(1) << 30
	// 分区和文件系统一样大：不用扩
	if _, need := dataNeedsExpand(200*gib, 200*gib); need {
		t.Error("大小一致时不应判为需要扩容")
	}
	// 文件系统只小一点点（元数据误差）：不用扩
	if _, need := dataNeedsExpand(200*gib, 200*gib-100<<20); need {
		t.Error("差距小于 1 GiB 时不应扩容")
	}
	// 缩容后的典型情况：分区 200 GiB，文件系统 80 GiB
	blocks, need := dataNeedsExpand(200*gib, 80*gib)
	if !need {
		t.Fatal("差距 120 GiB 应判为需要扩容")
	}
	if want := 200 * gib / 4096; blocks != want {
		t.Errorf("blocks = %d，期望 %d", blocks, want)
	}
	// 读不到大小：不扩
	if _, need := dataNeedsExpand(0, 80*gib); need {
		t.Error("分区大小未知时不应扩容")
	}
	if _, need := dataNeedsExpand(200*gib, 0); need {
		t.Error("文件系统大小未知时不应扩容")
	}
}

func TestParseDfTotalBytes(t *testing.T) {
	out := "Filesystem       1K-blocks     Used Available Use% Mounted on\n" +
		"/dev/block/dm-55  115343360 12345678  90000000  12% /data\n"
	if got, want := parseDfTotalBytes(out), int64(115343360)*1024; got != want {
		t.Errorf("got %d, want %d", got, want)
	}
	if got := parseDfTotalBytes("Filesystem 1K-blocks Used Available Use% Mounted on\n"); got != 0 {
		t.Errorf("没有 /data 行时应返回 0，got %d", got)
	}
	// 多行里只认挂载点为 /data 的那行
	multi := "Filesystem 1K-blocks Used Available Use% Mounted on\n" +
		"/dev/block/dm-55 1024 100 900 10% /data\n" +
		"/dev/block/dm-56 2048 100 1900 5% /\n"
	if got, want := parseDfTotalBytes(multi), int64(1024)*1024; got != want {
		t.Errorf("got %d, want %d", got, want)
	}
}
