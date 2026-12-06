package backend

import (
	"context"
	"fmt"
)

// runTask 通用任务派发器：在 goroutine 里执行 fn，统一处理 busy/取消/异常/错误包。
// 等价替代 Invoke-GuiTask / Invoke-GuiReadonly / Invoke-Node + Start-ChildTask 的外壳。
func (a *App) runTask(label string, clearLog bool, fn func(ctx context.Context) error) {
	a.busyMu.Lock()
	if a.busy {
		a.busyMu.Unlock()
		a.log.Warn("已有一个任务在跑，先等它结束（或点「中止」）。")
		return
	}
	a.busy = true
	a.aborted = false
	parent := a.ctx
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	a.cancel = cancel
	a.busyMu.Unlock()

	if clearLog {
		a.log.Clear()
	}
	a.log.TaskStart(label)
	a.startProgress(0)

	go func() {
		defer func() {
			if r := recover(); r != nil {
				a.log.Err(fmt.Sprintf("「%s」内部异常：%v", label, r))
				_, _ = a.newErrorBundle(label, fmt.Errorf("%v", r))
			}
			a.busyMu.Lock()
			a.busy = false
			a.cancel = nil
			a.busyMu.Unlock()
			cancel()
		}()

		err := fn(ctx)
		if err != nil {
			a.log.Err(fmt.Sprintf("「%s」失败：%s", label, fmtErr(err)))
			_, _ = a.newErrorBundle(label, err)
			a.emitProgress(label, 100, 100, "失败")
			emit(a.ctx, "device-refresh", nil)
			a.log.TaskDone(label, false)
			return
		}
		a.log.Ok(label + " 跑完了")
		a.emitProgress(label, 100, 100, "")
		// 写操作刚改过槽位/分区，让前端立刻刷新状态卡，不用等下一次 3 秒轮询
		emit(a.ctx, "device-refresh", nil)
		a.log.TaskDone(label, true)
	}()
}