# K90 HackiOS Toolkit — Go + Wails 重写版

把原 PowerShell 5.1 + VBS + WinForms 自绘的工具，重写为 **Go 后端 + Web 前端 + 单文件 exe**。

## 与原版的关系

| | 原版 v5.0(f59) | 本版 |
|---|---|---|
| 后端 | PowerShell 5.1（5483 行 / 101 函数） | Go |
| 前端 | VBS + WinForms 自绘 MIUIx 控件 | HTML / CSS / JS |
| 打包 | zip + ps1 + vbs | 单个 exe |
| 真机逻辑 | 三闸门 / 写后回读 SHA-256 / patch 注入 | **语义等价移植，行为不变** |

**原 PowerShell 版完整保留，`-fixed.zip` 可回退。** 刷机逻辑不是重新设计，是逐函数等价翻译。

## 目录结构

```
k90rewrite/
├── main.go              # Wails 应用入口（窗口 1240×830，配色 #111216）
├── go.mod               # Go 1.21 + Wails v2.9.2
├── backend/
│   ├── app.go           # App 主结构 + 生命周期 + 前端绑定入口 + 工具函数
│   ├── config.go        # 路径/版本常量/哈希（对应路径初始化区）
│   ├── util.go          # 显示宽度/清输出等（对应 Get-DisplayWidth）
│   ├── log.go           # 日志事件系统（对应 Write-Line / W-*）
│   ├── gate.go          # 确认闸门（对应 Assert-TypedToken/Number + @@ASK@@ 协议）
│   ├── proc.go          # adb/fastboot/python 进程封装（对应 Invoke-Adb）
│   ├── task.go          # 任务派发器（对应 Invoke-Node / Start-ChildTask 外壳）
│   ├── methods.go       # 前端按钮绑定的 Run* 方法
│   ├── patch.go         # patch 注入（对应 Enable-WindowsSupport 等，含探针验语法）
│   ├── download.go      # 下载镜像回退 + SHA-256（对应 Save-WithProgress）
│   ├── device.go        # 设备状态/体检（对应 Get-DeviceState / Show-HealthReport）
│   ├── basics.go        # 环境检查/文案/清理（对应 Step-Environment 等）
│   ├── triage.go        # 状态分诊/数据盘检查/固件比对
│   ├── diag.go          # 诊断包/错误包（对应 New-DiagBundle，脱敏）
│   ├── flash.go         # 分区规划 + 三闸门 + f2fs 缩容 + GPT 写入 + 写镜像校验
│   ├── flash2.go        # 刷 loader / 恢复 / 回安卓 / 快速通道
│   └── flash3.go        # 完整部署主流程（下载→校验→合成→备份→分区→刷入）
└── frontend/dist/
    ├── index.html       # GUI 布局（macOS 风格：标题栏红绿灯 + 左侧边栏动作 + 右侧日志/设备卡片）
    ├── style.css        # macOS 深色外观（系统蓝主色 / 侧栏毛玻璃 / 圆角卡片）
    ├── wailsbridge.js   # Wails 运行时桥接
    └── main.js          # 按钮绑定 / 日志事件 / 确认输入 / 设备轮询 / 窗口控制
```

> 窗口为无边框（`main.go` 里 `Frameless`），标题栏与红绿灯由前端自绘，
> 整条标题栏可拖拽、双击最大化；改回 `Frameless: false` 即恢复系统原生标题栏（红绿灯自动隐藏）。
>
> 外观：默认浅色，红绿灯右侧有「浅色 / 深色」分段开关，选择记在 `localStorage`（`k90-theme`）。
> 颜色全部走 CSS 变量（`:root` = 浅色，`:root[data-theme="dark"]` = 深色）；
> 后端 `log.go` 的日志色是给深色背景配的，前端 `main.js` 里按当前外观做显示映射（不动后端语义）。

## 构建

需要 Go 1.21+，Windows 交叉编译另需 mingw-w64。

```bash
# Linux 本机验证（不生成 exe，仅确认编译通过）
go build -tags production ./...

# 交叉编译 Windows exe（需 CGO + mingw）
sudo apt-get install -y gcc-mingw-w64-x86-64
CGO_ENABLED=1 GOOS=windows GOARCH=amd64 \
  CC=x86_64-w64-mingw32-gcc \
  go build -tags production -ldflags="-s -w -H windowsgui" -o K90Toolkit.exe .

# 或用 Wails CLI（会自动生成 wailsjs 绑定、内嵌 WebView2 引导）
go install github.com/wailsapp/wails/v2/cmd/wails@v2.9.2
wails build -platform windows/amd64
```

> ⚠️ **务必带 `-tags production`**：Wails v2 若不带 dev/production 构建标签，
> 编译虽能成功，但运行时会弹「Wails applications will not build without the correct
> build tags」错误框且窗口空白。`-H windowsgui` 用于隐藏多余的黑色控制台窗口。

运行：`K90Toolkit.exe`（可加 `--workdir <path>` 指定工作目录，默认 exe 所在目录）。

## 关键实现说明

1. **确认闸门**：原版靠子进程 stdin 管道读一行。本版改为后端 `ask` 事件 + goroutine 阻塞等待，前端输入框 `SubmitInput` 解锁。闸门语义（区分大小写的 token、整数精确匹配、GO/Y-n）完全保留。

2. **写后回读校验**：`stepWriteImages` / `stepRestore` 保留"在手机上算 SHA-256、只回传 64 字节"的做法，不一致立即中止。

3. **patch 注入**：`patch.go` 逐字保留原版字符串锚点，且保留"先写 `.probe` 临时文件、`ast.parse` 验语法通过才覆盖"的安全模式。

4. **外部工具链**：Python 合成脚本（assemble.py / fetch.py / carve 工具）原样调用，没有重写——降低风险。

## ⚠️ 真机验证清单（务必先做只读项）

由于交付时未接入真机，以下需在设备上逐项确认后再用于写操作：

- [ ] **只读**：环境检查 / 状态分诊 / 设备体检 / 固件比对 —— 输出与原版一致
- [ ] **只读**：确认输入框能弹出、回车提交、token 大小写敏感生效
- [ ] **只读**：设备状态条每 3 秒刷新，连接/槽位/Root/引导显示正确
- [ ] **写操作（谨慎）**：先跑「重刷 boot 快速通道」（22.5MB 预置镜像）验证 fastboot 流程
- [ ] **写操作（最谨慎）**：完整部署的三道闸门，逐条确认输入正确才继续

> 任何一步异常：停止，用原 `-fixed.zip` 回退，不要强行继续。

## 免责声明

**刷机有风险，变砖自负。** 本工具会改写 GPT 分区表、在线缩容 `/data`、写入 `boot` 分区。操作前请自行备份；任何一步失败都可能导致手机无法开机，恢复需要 9008 或售后。

- 免费开源，**严禁商用**。
- 本工具是 [iola1999/hackios-redmi-k90-annibale](https://github.com/iola1999/hackios-redmi-k90-annibale) 的**图形化封装**，不是替代品。Loader、内核、合成脚本、分区工具均来自上游项目，本仓库不包含它们的二进制文件——运行时由工具自动下载。
- **不包含任何 Apple 版权内容**：IPSW、系统镜像、固件全部由使用者在本地从自己的设备与 Apple 服务器获取。
- 与小米、Redmi、Apple 均无关联。
- 底层引导链 / XNU 移植：[@iola1999](https://github.com/iola1999/hackios-redmi-k90-annibale)。
- 原 PowerShell 版作者：酷安 **@bbjklk**。

## 许可证

MIT，见 [LICENSE](LICENSE)。上游组件按其各自的许可证分发；分发包含上游原创脚本的副本时，请保留 `LICENSES/hackios-redmi-k90-annibale.LICENSE`。

