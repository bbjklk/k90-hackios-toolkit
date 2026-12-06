// REDMI K90 (annibale) HackiOS 双系统工具包 —— Go + Wails + Web 重写版
// 原版：PowerShell 5.1 + VBS + WinForms 自绘（hackios.ps1, 5483 行）
// 本版保持真机刷写逻辑的语义等价，仅替换前后端实现。
package main

import (
	"embed"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"

	"k90toolkit/backend"
)

//go:embed all:frontend/dist
var assets embed.FS

func main() {
	app := backend.NewApp()

	// 无边框窗口：标题栏与红绿灯由前端 index.html 自绘（.titlebar 标了 --wails-draggable: drag）。
	// 改成 false 即恢复系统原生标题栏，前端会自动隐藏红绿灯（见 GetInfo 的 frameless 字段）。
	const frameless = true
	app.Frameless = frameless

	err := wails.Run(&options.App{
		Title:  "K90 HackiOS Toolkit · Go",
		Width:  1240,
		Height: 830,
		MinWidth:  980,
		MinHeight: 680,
		AssetServer: &assetserver.Options{
			Assets: assets,
		},
		BackgroundColour: &options.RGBA{R: 235, G: 235, B: 237, A: 255}, // #EBEBED（= style.css 的 --win，避免启动闪色）
		Frameless: frameless,
		OnStartup:  app.OnStartup,
		OnShutdown: app.OnShutdown,
		Bind: []interface{}{
			app,
		},
	})
	if err != nil {
		println("Error:", err.Error())
	}
}
