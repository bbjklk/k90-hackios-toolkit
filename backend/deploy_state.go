package backend

// 部署断点续跑。
//
// 完整部署要 1~2 小时，中间断一次从头再来非常折磨。这里把「已经完成的节点」
// 记在 state.json 里，下次启动时如果发现未完成的部署，可以从断点继续。
//
// 只记节点名，不记参数：参数（darwin 起始 LBA、数据盘容量）在分区规划那一步
// 才确定，而规划本身要重跑一次确认现状。记录的粒度是「这个阶段整体跑完了」，
// 不试图在阶段中间续（阶段内部的中间态没有可靠的判断依据）。

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// deployStateFile 断点文件名（放在工作目录）
const deployStateFile = "deploy_state.json"

// DeployState 一次部署的进度
type DeployState struct {
	// StartedAt 本次部署的开始时间
	StartedAt string `json:"startedAt"`
	// UpdatedAt 最后一次更新
	UpdatedAt string `json:"updatedAt"`
	// Done 已完成的节点名（按执行顺序）
	Done []string `json:"done"`
	// Failed 失败时的节点名，空表示没失败过
	Failed string `json:"failed,omitempty"`
	// Note 失败原因摘要
	Note string `json:"note,omitempty"`
	// Finished 整条流水线是否跑完
	Finished bool `json:"finished"`
	// VarGiB 用户选定的数据盘容量（GiB）。0 表示这次部署没记录过。
	//
	// 必须记下来：续接时「确认数据盘容量」节点会被跳过，
	// 而分区规划可能因为 plan.json 丢失需要重新探测 ——
	// 那时如果拿不到这个值，就会退回上游默认（104 GiB），
	// 和用户当初选的完全不是一回事。
	VarGiB int `json:"varGiB,omitempty"`
	// ReleaseVer 这次部署选用的上游版本（v0.3.3 / v0.3.4-rpmb.1）。
	// 续接时必须沿用同一个版本，否则会拿错解包目录和校验值。
	ReleaseVer string `json:"releaseVer,omitempty"`
}

func (a *App) deployStatePath() string {
	return filepath.Join(a.cfg.WorkDir, deployStateFile)
}

// loadDeployState 读断点；不存在或损坏返回 nil
func (a *App) loadDeployState() *DeployState {
	data, err := os.ReadFile(a.deployStatePath())
	if err != nil {
		return nil
	}
	var st DeployState
	if err := json.Unmarshal(data, &st); err != nil {
		return nil
	}
	if st.Finished || len(st.Done) == 0 {
		return nil
	}
	return &st
}

// saveDeployState 写断点（原子替换）
func (a *App) saveDeployState(st *DeployState) {
	if st == nil {
		return
	}
	st.UpdatedAt = time.Now().Format("2006-01-02 15:04:05")
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return
	}
	_ = writeFileSafe(a.deployStatePath(), data)
}

// clearDeployState 删除断点（部署完成或用户要求重来时调用）
func (a *App) clearDeployState() {
	_ = os.Remove(a.deployStatePath())
}

// deployMarkDone 记录一个节点已完成
func (a *App) deployMarkDone(name string) {
	if a.deployState == nil {
		return
	}
	for _, d := range a.deployState.Done {
		if d == name {
			return
		}
	}
	a.deployState.Done = append(a.deployState.Done, name)
	a.saveDeployState(a.deployState)
}

// deployMarkFailed 记录失败节点
func (a *App) deployMarkFailed(name, reason string) {
	if a.deployState == nil {
		return
	}
	a.deployState.Failed = name
	a.deployState.Note = reason
	a.saveDeployState(a.deployState)
}

// deployShouldSkip 这个节点是否上次已经完成了
func (a *App) deployShouldSkip(name string) bool {
	if a.deployState == nil {
		return false
	}
	for _, d := range a.deployState.Done {
		if d == name {
			return true
		}
	}
	return false
}

// HasPendingDeploy 是否有未完成的部署（前端据此显示「续接当前部署」）
func (a *App) HasPendingDeploy() bool {
	return a.loadDeployState() != nil
}

// PendingDeployInfo 给前端显示断点摘要
type PendingDeployInfo struct {
	Exists    bool   `json:"exists"`
	StartedAt string `json:"startedAt"`
	UpdatedAt string `json:"updatedAt"`
	DoneCount int    `json:"doneCount"`
	LastDone  string `json:"lastDone"`
	Failed    string `json:"failed"`
	Note      string `json:"note"`
}

// GetPendingDeploy 前端查询断点
func (a *App) GetPendingDeploy() PendingDeployInfo {
	st := a.loadDeployState()
	if st == nil {
		return PendingDeployInfo{}
	}
	last := ""
	if len(st.Done) > 0 {
		last = st.Done[len(st.Done)-1]
	}
	return PendingDeployInfo{
		Exists:    true,
		StartedAt: st.StartedAt,
		UpdatedAt: st.UpdatedAt,
		DoneCount: len(st.Done),
		LastDone:  last,
		Failed:    st.Failed,
		Note:      st.Note,
	}
}

// DiscardPendingDeploy 放弃断点，从头开始
func (a *App) DiscardPendingDeploy() bool {
	a.clearDeployState()
	// 规划也是断点的一部分：留着它，下次续接可能拿到一份和现状不符的布局
	_ = os.Remove(a.planPath())
	a.log.Note("已清除部署断点与分区规划，下次部署从头开始")
	return true
}

// ============================================================================
//  分区规划的落盘与恢复
//
//  为什么需要这个文件：
//  「分区规划」节点一旦被断点跳过，闭包里那个 plan 变量就一直是 nil，
//  而后面改写 GPT、写系统盘都要靠它算 LBA 偏移 —— 原来的代码在这里直接
//  空指针 panic，被 recover 兜成「内部异常」，用户每次续接都崩在同一步。
//
//  所以规划必须落盘：续接时从磁盘读回来，而不是指望内存里还有个变量。
// ============================================================================

// planFile 分区规划文件名（放在 carve\ 下，和 gpt-head.new 等产物同目录）
const planFile = "plan.json"

// carveNodeName 改写分区表这一步的节点名。
// 独立成常量是因为「能否安全重算规划」要靠它判断，名字改了两边必须同步。
const carveNodeName = "改写分区表（GPT）"

// planPath 分区规划文件路径
func (a *App) planPath() string {
	return filepath.Join(a.cfg.CarveDir, planFile)
}

// savePlan 把规划落盘（原子写）
func (a *App) savePlan(p *Plan) error {
	if p == nil {
		return fmt.Errorf("内部错误：分区规划为空")
	}
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	return writeFileSafe(a.planPath(), data)
}

// loadPlan 读回落盘的规划；不存在或损坏返回错误
func (a *App) loadPlan() (*Plan, error) {
	data, err := os.ReadFile(a.planPath())
	if err != nil {
		return nil, err
	}
	var p Plan
	if err := json.Unmarshal(data, &p); err != nil {
		return nil, err
	}
	// 字段残缺的规划等于没有，宁可报错也不要用半截数据算偏移
	if p.DarwinFirst <= 0 || p.F2fsBlocks <= 0 || p.TailSkip <= 0 || p.TailSeek <= 0 || p.TailCount <= 0 {
		return nil, fmt.Errorf("plan.json 字段不完整")
	}
	return &p, nil
}

// deviceAlreadyCarved 直接问设备：darwin 分区是不是已经存在了。
//
// 为什么不能只看断点：旧版本的「改写分区表」是裸调用，不记断点，
// 所以老 deploy_state.json 里可能「GPT 已经改过，但没有这一条记录」。
// 只看断点会把这种情况误判成「没改过」，进而去重新探测一台已经变过布局的手机。
func (a *App) deviceAlreadyCarved() bool {
	ls := a.invokeAdb("ls /dev/block/by-name", true, true)
	// darwin_var 也会命中 "darwin"，两者都说明已经改过分区表
	return strings.Contains(ls, "darwin")
}

// ensurePlanForResume 拿到本次部署可用的分区规划。
//
// runNode 命中「上次已完成」时会直接跳过，不会执行闭包，plan 保持 nil。
// 这里分三种情况处理，优先级从高到低：
//
//  1. carve\plan.json 存在
//     直接用它。它和上次实际写进 GPT 的那份完全一致，最可靠。
//
//  2. plan.json 缺失，且分区表确实还没改过
//     设备分区还是原样（旧版本断点、或上次卡在规划之前），
//     重新探测一次是只读操作，安全。
//
//  3. plan.json 缺失，但分区表已经改过
//     状态不可信：GPT 已改、/data 已缩容，此时再跑 carve 工具会算出
//     和现状不符的布局，按它写入等于往错的位置写 15 GB。
//     这种情况必须明确报错停下，绝不猜。
//
// 「改没改过」同时看两个来源：断点记录 + 设备上的 darwin 分区实况。
// 只看断点会漏掉旧版本留下的断点（那时这一步还不记断点）。
func (a *App) ensurePlanForResume(ctx context.Context) (*Plan, error) {
	if p, err := a.loadPlan(); err == nil {
		a.log.Ok(fmt.Sprintf("已恢复上次的分区规划（darwin %d..%d，darwin_var %d..%d）",
			p.DarwinFirst, p.DarwinLast, p.VarFirst, p.VarLast))
		return p, nil
	}

	// 断点已经能判定时不再去问设备：那是一次 adb 往返，没必要
	carvedByState := a.deployShouldSkip(carveNodeName)
	carvedByDevice := false
	if !carvedByState {
		carvedByDevice = a.deviceAlreadyCarved()
	}
	if carvedByState || carvedByDevice {
		why := "断点显示分区表已经改写过"
		if !carvedByState {
			why = "手机上已经存在 darwin 分区（说明上次已经改写过分区表，只是旧版本没记进断点）"
		}
		return nil, fmt.Errorf(
			"续接失败：%s，但找不到分区规划文件 %s。\n"+
				"此时手机的分区布局已经变了，重新探测会得到和实际不符的结果，按它写入会写到错误位置。\n"+
				"为安全起见这里停止，不做任何修改。\n"+
				"请点「放弃断点」，然后重新跑一次「完整部署」（已下载的镜像和固件会复用，不会重下 15 GB）。",
			why, a.planPath())
	}

	a.log.Note("断点里没有可复用的分区规划，且分区表尚未改写 —— 重新探测一次（只读，不碰手机数据）")
	p, err := a.stepPlan(ctx)
	if err != nil {
		return nil, fmt.Errorf("重新探测分区规划失败：%s", fmtErr(err))
	}
	if err := a.savePlan(p); err != nil {
		return nil, fmt.Errorf("保存分区规划失败（续接会失效）：%s", fmtErr(err))
	}
	return p, nil
}
