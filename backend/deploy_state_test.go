package backend

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// newTestApp 造一个只依赖临时目录的 App，不碰设备、不碰网络
func newTestApp(t *testing.T) *App {
	t.Helper()
	dir := t.TempDir()
	cfg := &Config{
		WorkDir:   dir,
		BackupDir: filepath.Join(dir, "backup"),
		CarveDir:  filepath.Join(dir, "carve"),
		LogDir:    filepath.Join(dir, "logs"),
		BundleDir: filepath.Join(dir, "error_logs"),
		Carve:     DefaultCarve,
		Release:   KnownReleases[LatestReleaseVer],
		ToolBuild: "test",
	}
	if err := os.MkdirAll(cfg.CarveDir, 0o755); err != nil {
		t.Fatalf("建临时目录失败：%v", err)
	}
	return &App{cfg: cfg, log: NewLogSink(), gate: NewGateManager()}
}

// samplePlan 一份字段齐全的规划
func samplePlan() *Plan {
	return &Plan{
		UserdataFirst: 2048,
		UserdataLast:  126541823,
		DarwinFirst:   121112576,
		DarwinLast:    125306879,
		VarFirst:      125306880,
		VarLast:       133695487,
		F2fsBlocks:    29099008,
		TailSkip:      8,
		TailSeek:      128619512,
		TailCount:     8,
	}
}

// TestPlanRoundTrip 规划落盘后必须能一字不差地读回来。
//
// 这是续接的根基：写系统盘的 seek 偏移全靠这些 LBA，
// 少一个字段或类型对不上，就会往错的位置写 15 GB。
func TestPlanRoundTrip(t *testing.T) {
	a := newTestApp(t)
	want := samplePlan()

	if err := a.savePlan(want); err != nil {
		t.Fatalf("savePlan 失败：%v", err)
	}
	if _, err := os.Stat(a.planPath()); err != nil {
		t.Fatalf("落盘后找不到 %s：%v", a.planPath(), err)
	}

	got, err := a.loadPlan()
	if err != nil {
		t.Fatalf("loadPlan 失败：%v", err)
	}
	if *got != *want {
		t.Fatalf("读回的分区规划与写入不一致\n got = %+v\nwant = %+v", *got, *want)
	}
}

// TestSavePlanRejectsNil 空规划不许落盘
func TestSavePlanRejectsNil(t *testing.T) {
	a := newTestApp(t)
	if err := a.savePlan(nil); err == nil {
		t.Fatal("savePlan(nil) 应该报错，实际返回 nil")
	}
}

// TestLoadPlanRejectsIncomplete 字段残缺的 plan.json 必须被拒。
//
// 半截数据比没有数据更危险：拿它算偏移会算出一个看起来合法、
// 实际错位的 seek，dd 会老老实实写到错的地方。
func TestLoadPlanRejectsIncomplete(t *testing.T) {
	a := newTestApp(t)
	// DarwinFirst 为 0，其余字段齐全
	broken := `{"darwinFirst":0,"darwinLast":1,"varFirst":2,"varLast":3,"f2fsBlocks":10,"tailSkip":8,"tailSeek":9,"tailCount":8}`
	if err := os.WriteFile(a.planPath(), []byte(broken), 0o644); err != nil {
		t.Fatalf("写测试文件失败：%v", err)
	}
	if _, err := a.loadPlan(); err == nil {
		t.Fatal("残缺的 plan.json 应该被拒绝，实际通过了")
	}
}

// TestEnsurePlanForResumePrefersSavedFile 有落盘规划时直接用，不重新探测。
func TestEnsurePlanForResumePrefersSavedFile(t *testing.T) {
	a := newTestApp(t)
	want := samplePlan()
	if err := a.savePlan(want); err != nil {
		t.Fatalf("savePlan 失败：%v", err)
	}

	got, err := a.ensurePlanForResume(context.Background())
	if err != nil {
		t.Fatalf("ensurePlanForResume 失败：%v", err)
	}
	if *got != *want {
		t.Fatalf("没有复用落盘规划\n got = %+v\nwant = %+v", *got, *want)
	}
}

// TestEnsurePlanForResumeNeverReturnsNil 续接的核心不变量。
//
// 复现的就是这次的崩溃场景：断点里「分区规划」已完成（于是 runNode 跳过、
// 闭包不执行、plan 为 nil），而「改写分区表」也已完成（GPT 已改、/data 已缩容）。
// 此时 plan.json 又丢了。
//
// 旧代码在这里直接 p.DarwinFirst 空指针 panic；
// 新代码必须返回一个明确的错误，且绝不能返回 (nil, nil)。
func TestEnsurePlanForResumeNeverReturnsNil(t *testing.T) {
	a := newTestApp(t)

	// 构造断点：分区规划和改写分区表都已完成
	a.deployState = &DeployState{
		StartedAt: "2026-12-11 20:00:00",
		Done:      []string{"下载 Release", "校验 SHA-256", "解包", "分区规划", carveNodeName},
	}

	// 故意不写 plan.json，模拟文件丢失
	p, err := a.ensurePlanForResume(context.Background())

	if err == nil {
		t.Fatal("GPT 已改写但规划丢失时应该明确报错，实际没有报错")
	}
	if p != nil {
		t.Fatalf("报错时不应该返回规划，实际返回了 %+v", *p)
	}
	// 错误信息必须能指导用户下一步，而不是干巴巴一句「失败」
	for _, want := range []string{"放弃断点", "完整部署"} {
		if !containsAll(err.Error(), want) {
			t.Fatalf("错误信息缺少「%s」，用户不知道该怎么办：%s", want, err.Error())
		}
	}
}

// TestEnsurePlanForResumeSafeWhenCarveNotDone 没改写过 GPT 时重新探测是允许的。
//
// 这一分支会调用 stepPlan（需要设备），这里只验证它不会 panic：
// 没有 adb 时会返回错误，而不是崩掉。
func TestEnsurePlanForResumeSafeWhenCarveNotDone(t *testing.T) {
	a := newTestApp(t)
	// 断点只到「分区规划」，改写分区表没做过
	a.deployState = &DeployState{
		StartedAt: "2026-12-11 20:00:00",
		Done:      []string{"下载 Release", "分区规划"},
	}

	p, err := a.ensurePlanForResume(context.Background())
	// 没有设备 → 必然失败；关键是「失败」而不是「panic」，且不返回半成品
	if p != nil {
		t.Fatalf("探测失败时不应返回规划，实际返回 %+v", *p)
	}
	if err == nil {
		t.Fatal("无设备时重新探测应该失败")
	}
}

// TestCarveNodeIsInDeployStateNames 节点名必须和常量一致。
//
// 改名字而忘了同步常量，会导致「做过了也照样重跑」——
// 重跑改写 GPT 是这整套流程里最不该发生的事。
func TestCarveNodeIsInDeployStateNames(t *testing.T) {
	if carveNodeName == "" {
		t.Fatal("carveNodeName 不能为空")
	}
	a := newTestApp(t)
	a.deployState = &DeployState{Done: []string{carveNodeName}}
	if !a.deployShouldSkip(carveNodeName) {
		t.Fatal("记入 Done 之后 deployShouldSkip 应该返回 true")
	}
}

// TestNilPlanDoesNotPanic 直接回归这次的崩溃点。
//
// 旧代码在 plan 为 nil 时，stepCarve 第一行就取 p.DarwinFirst，
// 触发 invalid memory address or nil pointer dereference，
// 被 runTask 的 recover 兜成「内部异常」，用户看到的是毫无信息量的报错。
// 现在必须变成一句能照着做的错误。
func TestNilPlanDoesNotPanic(t *testing.T) {
	a := newTestApp(t)

	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("传 nil 规划不应该 panic，实际 panic: %v", r)
		}
	}()

	if err := a.stepCarve(nil); err == nil {
		t.Fatal("stepCarve(nil) 应该返回错误，而不是继续往下写 GPT")
	}
	if err := a.stepWriteImages(nil); err == nil {
		t.Fatal("stepWriteImages(nil) 应该返回错误，而不是继续往下写 15 GB")
	}
}
