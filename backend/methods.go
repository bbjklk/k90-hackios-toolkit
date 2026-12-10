package backend

import (
	"context"
)

// ===== 前端按钮绑定方法 =====
// 每个方法对应 GUI 上的一个按钮，全部通过 runTask 派发，避免阻塞 UI 线程。

// RunEnvCheck 环境检查（只读，不装东西）
func (a *App) RunEnvCheck() {
	a.runTask("环境检查", true, func(ctx context.Context) error {
		return a.stepEnvironment(false)
	})
}

// RunEnvFix 一键部署环境：检查 → 缺项确认 → winget/pip 自动补齐 → 复查
func (a *App) RunEnvFix() {
	a.runTask("一键部署环境", true, func(ctx context.Context) error {
		return a.stepEnvironment(true)
	})
}

// RunHealth 设备体检（只读，需环境）
func (a *App) RunHealth() {
	a.runTask("设备体检", true, func(ctx context.Context) error {
		return a.showHealthReport()
	})
}

// RunTriage 状态分诊（只读）
func (a *App) RunTriage() {
	a.runTask("状态分诊", true, func(ctx context.Context) error {
		a.startTriage()
		return nil
	})
}

// RunMigrate 升级数据盘检查（只读）
func (a *App) RunMigrate() {
	a.runTask("升级数据盘检查", true, func(ctx context.Context) error {
		a.startMigrateDataVolume()
		return nil
	})
}

// RunFirmware 固件比对（只读）
func (a *App) RunFirmware() {
	a.runTask("固件比对", true, func(ctx context.Context) error {
		return a.startFirmwareCheck(false)
	})
}

// RunFirmwareExport 固件比对 + 导出哈希清单（只读）
func (a *App) RunFirmwareExport() {
	a.runTask("固件比对并导出哈希", true, func(ctx context.Context) error {
		return a.startFirmwareCheck(true)
	})
}

// RunDiag 导出诊断包
func (a *App) RunDiag() {
	a.runTask("导出诊断包", true, func(ctx context.Context) error {
		zip, err := a.newDiagBundle()
		if err != nil {
			return err
		}
		if zip != "" {
			a.log.Ok("诊断包：" + zip)
		}
		return nil
	})
}

// RunClearPreview 清理预览（只读）
func (a *App) RunClearPreview() {
	a.runTask("清理预览", true, func(ctx context.Context) error {
		a.clearCacheResidue(true)
		return nil
	})
}

// RunClear 清理缓存（会删文件）
func (a *App) RunClear() {
	a.runTask("清理缓存", true, func(ctx context.Context) error {
		a.clearCacheResidue(false)
		return nil
	})
}

// RunBootInfo 开机/切换说明
func (a *App) RunBootInfo() {
	a.runTask("开机说明", true, func(ctx context.Context) error {
		a.showBootInstructions()
		a.showCapabilityWarning()
		return nil
	})
}

// RunDisclaimer 免责声明
func (a *App) RunDisclaimer() {
	a.runTask("免责声明", true, func(ctx context.Context) error {
		a.showDisclaimer()
		return nil
	})
}

// RunInstall 完整部署（写操作，多闸门）
func (a *App) RunInstall() {
	a.runTask("完整部署", false, func(ctx context.Context) error {
		return a.startInstall(ctx)
	})
}

// RunResumeInstall 从断点继续部署。
//
// 实际的续跑判断在 startInstall 里（读 deploy_state.json，跳过已完成节点），
// 这里只是换一个任务名，让日志里能看出这次是「续接」而不是「新建」。
func (a *App) RunResumeInstall() {
	a.runTask("续接部署", false, func(ctx context.Context) error {
		return a.startInstall(ctx)
	})
}

// RunRestore 恢复安卓（写操作）
func (a *App) RunRestore() {
	a.runTask("恢复安卓", false, func(ctx context.Context) error {
		return a.stepRestore()
	})
}

// RunFastFlash 重刷 boot 快速通道（写操作）
func (a *App) RunFastFlash() {
	a.runTask("重刷 boot（快速通道）", false, func(ctx context.Context) error {
		return a.stepFastFlash()
	})
}

// RunBackToAndroid 一键回安卓（切 a 槽）
func (a *App) RunBackToAndroid() {
	a.runTask("一键回安卓", false, func(ctx context.Context) error {
		return a.stepBackToAndroid()
	})
}

// RunFirmwareBaseline 保存固件基线
func (a *App) RunFirmwareBaseline() {
	a.runTask("保存固件基线", false, func(ctx context.Context) error {
		return a.startFirmwareCheckWithBaseline(true)
	})
}

// GetDeviceInfo 供前端轮询显示的实时设备状态（轻量，非任务）
func (a *App) GetDeviceInfo() map[string]string {
	return a.pollDeviceInfo()
}