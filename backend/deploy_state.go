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
	"encoding/json"
	"os"
	"path/filepath"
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
	a.log.Note("已清除部署断点，下次部署从头开始")
	return true
}
