package backend

import (
	"os"
	"path/filepath"
	"testing"
)

// ============================================================================
//  自定义数据盘容量
//
//  这组测试锁的是这个 bug：用户选了 32 GiB，stepPlan 里一句
//  a.cfg.Carve = carve 把它整个覆盖成上游默认值（v0.2.6 是 104 GiB），
//  安卓那边白白多被切走 70+ GiB，而日志里前后数字还自相矛盾。
// ============================================================================

// TestPickCarveLayoutUsesChoice 用户选过的容量必须盖过上游默认。
func TestPickCarveLayoutUsesChoice(t *testing.T) {
	detected := CarveLayout{RootGiB: 16, VarGiB: 104, HasNvram: true}

	got, overrode := pickCarveLayout(detected, 32, true)

	if got.VarGiB != 32 {
		t.Fatalf("用户选 32 GiB，实际得到 %d GiB —— 选择被覆盖了", got.VarGiB)
	}
	if got.RootGiB != 16 {
		t.Fatalf("系统盘应保持上游默认 16 GiB，实际 %d", got.RootGiB)
	}
	if !got.HasNvram {
		t.Fatal("HasNvram 不应被改动")
	}
	if !overrode {
		t.Fatal("32 != 104，应该报告「覆盖了上游默认」")
	}
}

// TestPickCarveLayoutFollowsUpstreamWhenNoChoice 没选过就跟上游默认走。
//
// 这是原设计的意图（上游改默认值能自动跟上），必须保住。
func TestPickCarveLayoutFollowsUpstreamWhenNoChoice(t *testing.T) {
	detected := CarveLayout{RootGiB: 16, VarGiB: 104, HasNvram: true}

	got, overrode := pickCarveLayout(detected, 0, false)

	if got.VarGiB != 104 {
		t.Fatalf("没选过时应跟上游默认 104，实际 %d", got.VarGiB)
	}
	if overrode {
		t.Fatal("没选过时不应报告覆盖")
	}
}

// TestPickCarveLayoutChoiceEqualsDefault 用户选的正好等于上游默认。
//
// 关键边界：这时不该打印「已忽略上游默认」，否则日志会自相矛盾。
func TestPickCarveLayoutChoiceEqualsDefault(t *testing.T) {
	detected := CarveLayout{RootGiB: 16, VarGiB: 32, HasNvram: true}

	got, overrode := pickCarveLayout(detected, 32, true)

	if got.VarGiB != 32 {
		t.Fatalf("应保持 32，实际 %d", got.VarGiB)
	}
	if overrode {
		t.Fatal("选择等于默认值时不应报告覆盖")
	}
}

// TestPickCarveLayoutIgnoresZeroChoice hasChoice 为真但值是 0（异常输入）时不能把容量写成 0。
//
// 容量 0 会让分区规划算出负数长度，是最坏的一类失败。
func TestPickCarveLayoutIgnoresZeroChoice(t *testing.T) {
	detected := CarveLayout{RootGiB: 16, VarGiB: 32, HasNvram: true}

	got, _ := pickCarveLayout(detected, 0, true)

	if got.VarGiB != 32 {
		t.Fatalf("选值为 0 时应回退到默认 32，实际 %d", got.VarGiB)
	}
}

// TestApplyCarveChoice 记录选择时必须同时做三件事：
// 固定系统盘、记下数据盘、置位 CarveChosen，并写进断点。
func TestApplyCarveChoice(t *testing.T) {
	a := newTestApp(t)
	a.deployState = &DeployState{StartedAt: "2026-12-11 20:00:00"}

	a.applyCarveChoice(48)

	if a.cfg.Carve.RootGiB != 16 {
		t.Fatalf("系统盘应为 16 GiB，实际 %d", a.cfg.Carve.RootGiB)
	}
	if a.cfg.Carve.VarGiB != 48 {
		t.Fatalf("数据盘应为 48 GiB，实际 %d", a.cfg.Carve.VarGiB)
	}
	if !a.cfg.CarveChosen {
		t.Fatal("CarveChosen 必须置位，否则 stepPlan 会忽略这次选择")
	}
	if a.deployState.VarGiB != 48 {
		t.Fatalf("断点里应记下 48，实际 %d", a.deployState.VarGiB)
	}
}

// TestApplyCarveChoicePersistsToDisk 选择必须落盘，续接时才拿得回来。
//
// 注意：断点里必须至少有一个已完成节点，否则 loadDeployState 会按设计
// 返回 nil（没有完成过任何节点的断点没有续接价值）。真实流程里
// askCarveSize 是第 10 个节点，前面已经记了 9 个。
func TestApplyCarveChoicePersistsToDisk(t *testing.T) {
	a := newTestApp(t)
	a.deployState = &DeployState{
		StartedAt: "2026-12-11 20:00:00",
		Done:      []string{"下载 Release", "校验 SHA-256"},
	}
	a.saveDeployState(a.deployState)

	a.applyCarveChoice(64)

	// 重新从磁盘读，模拟「下次启动」
	st := a.loadDeployState()
	if st == nil {
		t.Fatal("断点文件读不回来")
	}
	if st.VarGiB != 64 {
		t.Fatalf("落盘后应能读回 64，实际 %d", st.VarGiB)
	}
}

// TestDeployStateVarGiBBackwardCompatible 旧的 deploy_state.json 没有 varGiB 字段。
//
// 读旧文件不能报错，VarGiB 应为 0，续接流程按「没记录」处理。
func TestDeployStateVarGiBBackwardCompatible(t *testing.T) {
	a := newTestApp(t)
	old := `{"startedAt":"2026-12-10 10:00:00","updatedAt":"2026-12-10 11:00:00","done":["下载 Release","分区规划"]}`
	if err := os.WriteFile(a.deployStatePath(), []byte(old), 0o644); err != nil {
		t.Fatalf("写测试文件失败：%v", err)
	}

	st := a.loadDeployState()
	if st == nil {
		t.Fatal("旧格式断点应该能正常读出")
	}
	if st.VarGiB != 0 {
		t.Fatalf("旧文件没有 varGiB，应为 0，实际 %d", st.VarGiB)
	}
	if len(st.Done) != 2 {
		t.Fatalf("Done 应读出 2 项，实际 %d", len(st.Done))
	}
}

// TestGetCarveLayoutFallback 探测不到 carve 工具时退回内置默认，不能返回零值。
//
// 返回 VarGiB=0 会让 --var-gib 0 传给工具，算出负长度。
func TestGetCarveLayoutFallback(t *testing.T) {
	a := newTestApp(t)
	// RelDir 指向不存在的目录，必然读不到 carve 工具
	a.cfg.RelDir = filepath.Join(a.cfg.WorkDir, "not-unpacked-yet")

	got := a.getCarveLayout()

	if got.RootGiB <= 0 || got.VarGiB <= 0 {
		t.Fatalf("探测失败时应退回内置默认（16/32），实际 %+v", got)
	}
	if got.RootGiB != DefaultCarve.RootGiB || got.VarGiB != DefaultCarve.VarGiB {
		t.Fatalf("应等于 DefaultCarve %+v，实际 %+v", DefaultCarve, got)
	}
}
