package backend

import "testing"

// TestParseSegmentValid 解析 /proc/fs/f2fs/<dev>/segment_info。
//
// 每行 "<起始段号> <x|有效块数> ..."，一行可能覆盖多个连续段。
func TestParseSegmentValid(t *testing.T) {
	sample := "0 512|0 512|0 512|0 512|0\n" +
		"4 512|0 512|0 512|512 512|0\n"
	got := parseSegmentValid(sample)
	if len(got) != 8 {
		t.Fatalf("应解析出 8 个 segment，实际 %d", len(got))
	}
	if got[6] != 512 {
		t.Errorf("segment 6 应为 512，实际 %d", got[6])
	}
	if got[0] != 0 || got[4] != 0 {
		t.Errorf("segment 0/4 应为 0，实际 %d/%d", got[0], got[4])
	}
}

// TestTailHasData 判断 [newSegs, totalSegs) 是否还有有效块。
func TestTailHasData(t *testing.T) {
	valid := map[int]int{0: 0, 1: 0, 2: 0, 3: 512, 4: 0}
	if !tailHasData(valid, 3, 5) {
		t.Error("尾部 [3,5) 有 seg3=512，应返回 true")
	}
	if tailHasData(valid, 4, 5) {
		t.Error("尾部 [4,5) 只有 seg4=0，应返回 false")
	}
	if tailHasData(valid, 5, 5) {
		t.Error("空区间应返回 false")
	}
}

// TestParseF2fsSegs 从 carve 输出里解析 newSegs/totalSegs。
func TestParseF2fsSegs(t *testing.T) {
	text := "f2fs superblock: total 12288 blocks, 12 main segments\n" +
		"f2fs resize target: 6000 blocks (6 main segments)\n" +
		"userdata-dual-carve: 2 segments past new boundary contain valid blocks\n"
	newSegs, totalSegs, ok := parseF2fsSegs(text)
	if !ok {
		t.Fatal("应解析成功")
	}
	if newSegs != 6 || totalSegs != 12 {
		t.Fatalf("newSegs=%d totalSegs=%d，期望 6/12", newSegs, totalSegs)
	}
	if _, _, ok := parseF2fsSegs("无相关内容"); ok {
		t.Error("无相关内容时应返回 false")
	}
}
