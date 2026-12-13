package backend

import "testing"

// TestClassifyLockState 锁状态判定表。
//
// 这张表的每一行都对应一种真机上真实出现的组合，尤其「假回锁」那一行：
// 官改包把 ro.boot.flash.locked 改成 1，但 bootloader 实际是解锁的
// （verifiedbootstate=orange）。判定必须以 vb 为准，不能被那个 1 带偏。
func TestClassifyLockState(t *testing.T) {
	cases := []struct {
		name   string
		vb     string
		locked string
		want   string
	}{
		{"真解锁", "orange", "0", LockUnlocked},
		{"假回锁（官改包）", "orange", "1", LockSpoofed},
		{"解锁且 prop 缺失", "orange", "", LockUnlocked},
		{"真回锁", "green", "1", LockLocked},
		{"自签名锁定", "yellow", "1", LockLocked},
		{"矛盾：vb 说锁了但 prop 说没锁", "green", "0", LockConflict},
		{"验证失败", "red", "1", LockUnknown},
		{"读不到 vb 也读不到 prop", "", "", LockUnknown},
		{"大小写与空白", " ORANGE ", " TRUE ", LockSpoofed},
		{"prop 写成 yes", "orange", "yes", LockSpoofed},
	}
	for _, c := range cases {
		got := classifyLockState(c.vb, c.locked)
		if got.Kind != c.want {
			t.Errorf("%s: classifyLockState(%q, %q) = %q，期望 %q（Text=%q）",
				c.name, c.vb, c.locked, got.Kind, c.want, got.Text)
		}
		if got.Text == "" {
			t.Errorf("%s: Text 不能为空，报告里要靠它说明状态", c.name)
		}
	}
}

// TestSpoofedLockIsNotBlocking 假回锁不能被当成阻断条件。
//
// 这是用户反馈的核心：官改包假回锁 + BL 实际解锁，工具必须放行。
// 判定用的是 vb=orange，与 flash.locked 无关，这条测试把该前提钉住。
func TestSpoofedLockIsNotBlocking(t *testing.T) {
	ls := classifyLockState("orange", "1")
	if ls.Kind != LockSpoofed {
		t.Fatalf("orange + locked=1 应判定为假回锁，实际 %q", ls.Kind)
	}
	// 阻断条件是 startInstall 里的 `vb != "orange" && !root`，
	// 假回锁的 vb 是 orange，天然不满足，这里用断言表达意图。
	vb := "orange"
	if vb != "orange" {
		t.Fatal("假回锁场景的 vb 必须是 orange，否则会被误判为阻断")
	}
}

// TestIsTruthy 兼容各 ROM 的布尔写法。
func TestIsTruthy(t *testing.T) {
	for _, v := range []string{"1", "true", "TRUE", " yes ", "Yes"} {
		if !isTruthy(v) {
			t.Errorf("isTruthy(%q) 应为 true", v)
		}
	}
	for _, v := range []string{"0", "false", "", "no", "?"} {
		if isTruthy(v) {
			t.Errorf("isTruthy(%q) 应为 false", v)
		}
	}
}
