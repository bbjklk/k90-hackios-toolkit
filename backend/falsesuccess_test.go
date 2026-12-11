package backend

import (
	"strings"
	"testing"
)

// ============================================================================
//  「假成功」回归测试
//
//  这一类 bug 的共同点：函数明明没做成事，却返回 nil。
//  runTask 看到 nil 就报告「跑完了」、进度 100%、界面绿字，
//  用户以为刷进去了，实际一个字节都没写。
//
//  刷机工具最不能容忍这个 —— 假成功会让用户去排查完全错误的方向。
// ============================================================================

// TestDdSucceededRealSuccess 真实的 dd 成功输出必须判定为成功。
func TestDdSucceededRealSuccess(t *testing.T) {
	out := "2+0 records in\n2+0 records out\n8192 bytes (8.2 kB) copied, 0.001 s, 8.2 MB/s"
	if !ddSucceeded(out) {
		t.Fatal("正常的 dd 输出被判定为失败 —— 会导致误报")
	}
}

// TestDdSucceededPermissionDenied 权限不足必须判定为失败。
//
// 这是这次修的核心：原来的正则只有 error|cannot|No space，
// 而 GPT 写入最典型的失败恰恰是 Permission denied（root 授权被撤、dm 只读），
// 漏判之后日志打「GPT 已写入」，接着往旧布局里写 15 GB。
func TestDdSucceededPermissionDenied(t *testing.T) {
	cases := []string{
		"dd: /dev/block/sda: Permission denied",
		"dd: /dev/block/sda: Operation not permitted",
		"dd: error writing '/dev/block/sda': No space left on device",
		"dd: failed to open '/dev/block/sda': No such file or directory",
		"dd: /dev/block/sda: cannot open for write",
	}
	for _, out := range cases {
		if ddSucceeded(out) {
			t.Fatalf("这种失败输出被判定成成功：%q", out)
		}
	}
}

// TestDdSucceededEmptyOutput 空输出不算成功。
//
// adb 掉线、su 没授权时会返回空字符串。原来只要不含 error 关键字就算成功，
// 空字符串天然通过 —— 等于「什么都没读到」被当成「写好了」。
func TestDdSucceededEmptyOutput(t *testing.T) {
	for _, out := range []string{"", "   ", "\n\n"} {
		if ddSucceeded(out) {
			t.Fatalf("空输出 %q 被判定成成功", out)
		}
	}
}

// TestDdSucceededRequiresRecordsOut 没有 records out 统计行就不算成功。
//
// 反过来判定（必须看到统计行）比黑名单更可靠：
// 黑名单永远漏项，白名单只认一种确定的好结果。
func TestDdSucceededRequiresRecordsOut(t *testing.T) {
	// 只有前半段，没有统计行 —— 常见于写到一半被中断
	out := "2+0 records in"
	if ddSucceeded(out) {
		t.Fatal("没有 records out 的输出被判定成成功")
	}
}

// TestDdSucceededErrorBeatsRecordsOut 同时出现统计行和错误时，必须判失败。
//
// dd 可能写了一部分、打印统计行，然后才报错。这种情况绝不能算成功。
func TestDdSucceededErrorBeatsRecordsOut(t *testing.T) {
	out := "2+0 records in\n2+0 records out\ndd: /dev/block/sda: Permission denied"
	if ddSucceeded(out) {
		t.Fatal("统计行和错误并存时被判定成成功")
	}
}

// TestRefuseReturnsError 「拒绝执行」必须返回非 nil 错误。
//
// 这是本轮确立的约定：任何「没做成」的出口都返回 error，不许 return nil。
// 有了这个测试，以后有人写 return nil 时至少有对照物可查。
func TestRefuseReturnsError(t *testing.T) {
	a := newTestApp(t)

	err := a.refuse("没检测到 Android 设备")

	if err == nil {
		t.Fatal("refuse 必须返回非 nil 错误，否则界面会显示「跑完了」")
	}
	if !strings.Contains(err.Error(), "没检测到 Android 设备") {
		t.Fatalf("错误信息里应保留原因，实际：%s", err.Error())
	}
}

// TestRefuseFormatsArgs 带参数时要正确格式化，别把 %s 原样吐给用户。
func TestRefuseFormatsArgs(t *testing.T) {
	a := newTestApp(t)

	err := a.refuse("这台设备是 %s，不是 K90", "canoe")

	if err == nil {
		t.Fatal("refuse 必须返回错误")
	}
	if !strings.Contains(err.Error(), "canoe") {
		t.Fatalf("参数没有被格式化进去，实际：%s", err.Error())
	}
	if strings.Contains(err.Error(), "%s") {
		t.Fatalf("错误信息里残留了未替换的占位符：%s", err.Error())
	}
}
