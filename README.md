# K90 HackiOS Toolkit

> **本工具不是独立的 iOS 移植项目，只是 [iola1999/hackios-redmi-k90-annibale](https://github.com/iola1999/hackios-redmi-k90-annibale) 的 Windows 图形化部署工具。**
>
> loader、XNU 内核、系统盘、合成脚本、分区工具全部来自上游。本仓库不含它们的二进制文件，运行时由工具自动下载。

## 这是什么

REDMI K90（代号 `annibale`）上跑 iOS 的完整链路全部由上游项目维护。上游的体验说明是给 AI Agent 读的步骤文档——需要在命令行里逐条执行几十条 `adb` / `fastboot` / `python` 命令，中间还要处理 Windows 特有的坑（路径反斜杠、`os.fchmod` 缺失、控制台弹窗）。

本工具把这些步骤封装成一个能点按钮的 Windows 程序：

- 不用开终端，不用记命令
- 每一步有确认闸门，输错就停
- 写分区后自动回读校验
- 失败了有诊断包

**它做的事，你按上游文档手工执行也能做到。** 它省的是记命令和防手滑的功夫。

## 它不做什么

把边界说清楚，避免误解：

- **不提供任何 iOS 文件**：IPSW 从 Apple 服务器下载，系统镜像由上游脚本合成
- **不提供任何手机固件**：modem、bluetooth、ZAP、Iris、相机、Wi-Fi MAC 全部从你自己的手机读取
- **不包含上游二进制**：loader、内核、`root.apfs` 由上游 Release 提供，工具启动时下载
- **不解锁 bootloader**：需要你提前解锁并获取 root
- **不绕过任何安全机制**：不碰 AVB、不改 vbmeta 签名、不解密 FairPlay
- **不做 Apple ID 相关操作**：与 App Store、iCloud 无关

## 主要功能

### 完整部署

一条流水线走完上游文档的第 3～10 步：

| 步骤 | 内容 |
|---|---|
| 1 | 下载上游 Release 并校验 SHA-256 |
| 2 | 下载三个 IPSW 磁盘镜像并解密（约 10.4 GB） |
| 3 | 从手机读取固件（modem / bluetooth / ZAP / Iris / 相机 4 件 / 出厂 Wi-Fi MAC） |
| 4 | 合成 `boot-ios.img`（自动注入 `wifi=1`，上游默认缺失） |
| 5 | 备份 18 个关键分区 + GPT 头尾 |
| 6 | 临时启动验屏（零写入，只 boot loader 外壳） |
| 7 | 选择数据盘容量，改写 GPT 分区表 |
| 8 | 写入 iOS 系统盘（三个 dmg，逐个回读校验） |
| 9 | 重启刷新分区表，建立 APFS 数据卷 |
| 10 | 刷入 loader 并切换槽位 |

### 其他模式

- **重刷 boot（快速通道）** —— 只替换 loader，不动分区，适合换版本
- **一键回安卓** —— 切回 Android 槽位，不改任何数据
- **恢复安卓（原厂 GPT）** —— 写回原厂分区表，移除 darwin / darwin_var / darwin_nvram
- **状态分诊** —— 卡住时先跑这个，纯只读，判断现在能不能继续
- **设备体检** —— 型号、系统、槽位、Root、引导状态、电量、分区布局一览
- **固件比对** —— 把本机固件与 release 的权威清单逐项对比，只列出差异项
- **固件比对并导出** —— 同上，额外生成纯哈希清单（几十 KB，可直接发出去）
- **保存固件基线** —— 把当前固件状态存为基线，以后对比用
- **升级数据盘检查** —— 旧格式 ANNFS001 → APFS 的可行性诊断
- **一键部署环境** —— 自动补齐 Python / 7-Zip / adb / fastboot / cryptography
- **导出诊断包** —— 脱敏后的日志与设备状态，出问题时发给作者

## 安全机制

### 三道确认闸门

分区改写前必须依次输入，输错任何一步立即中止、不做任何修改：

1. `YES I KNOW THE RISK`
2. darwin 分区的起始 LBA（整数，精确匹配）
3. `GO`

### 写后回读校验

每个分区写完，在手机上算 SHA-256 回传（只回 64 字节），与源文件比对。不一致立即停止。

### 二进制安全

读分区走 `adb exec-out`，不做任何换行转换。`adb shell` 在 Windows / USB 上会把二进制里恰好出现的 `CR LF` 字节对改写成单个 `LF`——分区镜像里出现这个字节对的概率极高，一旦被改写，回读校验会全部对不上。

### GPT 备份

改写前自动备份头尾各 8 块（32768 字节）。恢复安卓全靠这两个文件，缺失时工具直接拒绝继续。

### 中止即真中止

所有外部进程登记在册，点「中止」会 `kill` 子进程树，不留孤儿进程。

### 前置检查

- 设备代号必须是 `annibale`，不是 K90 直接拒绝
- 电量低于 20% 拒绝开始写操作
- `/data` 剩余空间不足 12 GB 拒绝写系统盘
- 电脑磁盘不足 30 GB 拒绝下载 IPSW
- boot 分区容量小于镜像大小拒绝刷入

## 环境要求

**电脑**

- Windows 10/11 x64
- Python 3.10 或更新版本
- 7-Zip 23 或更新版本
- adb / fastboot（Platform Tools）
- 约 30 GB 空闲磁盘

**手机**

- REDMI K90（`annibale`），bootloader 已解锁
- Android 已用 Magisk 或 KernelSU 获取 root
- `/data` 能腾出「16 GiB 系统盘 + 自选数据盘」

## 构建

需要 Go 1.21+。

```bash
# 本机验证（不生成 exe，仅确认编译通过）
go build -tags production ./...

# Windows 原生编译
go build -tags production -ldflags="-H windowsgui -s -w" -o K90Toolkit.exe .

# 或使用 Wails CLI（会自动生成 wailsjs 绑定）
go install github.com/wailsapp/wails/v2/cmd/wails@v2.9.2
wails build -platform windows/amd64
```

> ⚠️ **务必带 `-tags production`**：Wails v2 若不带构建标签，编译能成功，但运行时会弹
> 「Wails applications will not build without the correct build tags」错误框且窗口空白。
> `-H windowsgui` 用于隐藏多余的黑色控制台窗口。

运行：`K90Toolkit.exe`，可加 `--workdir <path>` 指定工作目录（默认 exe 所在目录）。

命令行开关：

| 参数 | 作用 |
|---|---|
| `--workdir <path>` | 工作目录 |
| `--var-gib <N>` | 数据盘容量（GiB），跳过询问 |
| `--skip-download` | 跳过 release 下载，直接用工作目录里的包 |
| `--backup-full` | 备份枚举所有 ≤2 GiB 的分区（约 138 个） |
| `--dry-run` | 只打印不落盘 |

## 项目结构

```
k90rewrite/
├── main.go              # Wails 入口（无边框窗口、DWM 圆角）
├── go.mod               # Go 1.21 + Wails v2.9.2
├── backend/
│   ├── app.go           # App 主结构 + 生命周期 + 进度事件
│   ├── config.go        # 路径 / 版本常量 / 哈希 / 布局探测
│   ├── flash.go         # 分区规划 + 三闸门 + f2fs 缩容 + 写镜像
│   ├── flash2.go        # 刷 loader / 恢复 / 回安卓 / 快速通道
│   ├── flash3.go        # 完整部署主流程
│   ├── setup.go         # 建数据卷 / 重启 / 空间预检
│   ├── gate.go          # 确认闸门（token / 整数）
│   ├── proc.go          # adb / fastboot / python 进程封装
│   ├── patch.go         # 上游脚本补丁（Windows 兼容 + wifi=1）
│   ├── device.go        # 设备状态 / 体检
│   ├── firmware.go      # 固件比对 / 基线
│   ├── triage.go        # 状态分诊 / 数据盘检查
│   ├── diag.go          # 诊断包（脱敏）
│   ├── download.go      # 镜像下载 + SHA-256
│   ├── upstream.go      # 上游版本跟随
│   ├── task.go          # 任务派发
│   ├── log.go           # 日志事件
│   ├── hide_windows.go  # 子进程隐藏控制台
│   ├── disk_windows.go  # 磁盘剩余空间
│   └── dwm_windows.go   # 窗口圆角
└── frontend/dist/       # HTML / CSS / JS（最终嵌入 exe）
```

## 风险与免责声明

### 一、这个工具真的会变砖

不是免责套话。它实际会做这些事：

- 改写 GPT 分区表
- 在线缩容 `/data`
- 覆盖 `boot` 分区
- 写入约 15 GB 系统镜像

任何一步中断，后果不同：

| 中断位置 | 后果 | 恢复方式 |
|---|---|---|
| 改写 GPT 时断电 | 分区表损坏，Android 无法启动 | 9008 线刷 |
| 缩容 `/data` 时断电 | 数据损坏 | 9008 + 重刷官方包 |
| 写系统盘时断电 | darwin 分区不完整，iOS 起不来 | 重写即可，**Android 不受影响** |
| 刷 loader 时断电 | 该槽位无法启动 | 切另一个槽位 |

成功率最高的是「写系统盘」这一步，因为它只动 `darwin` 分区，不碰 Android。
风险最高的是「改写 GPT」，因为它动的是整块磁盘的顶层结构。

### 二、数据丢失

- 数据盘容量选择会**永久**占用 Android 的空间，改回来要重新分区
- 如果 `darwin_var` 上已有 APFS 容器，格式化会**删除 iOS 里的所有数据**（工具会要求输入 `FORMAT VAR` 二次确认）
- 在线缩容 `/data` 理论上不动个人数据，但**开始前必须先备份**
- 备份文件在 `backup\` 与 `carve\` 目录，**不要删**

### 三、保修

解锁 bootloader 会失去保修，这个工具无法逆转。部分厂商还会记录解锁次数。

### 四、已知的功能缺失

上游 iOS 移植本身仍在实验阶段，以下功能**不可用**：

- 没有声音（扬声器、耳机都不行）
- 没有基带（打不了电话、上不了蜂窝）
- 蓝牙配对与音频不可用
- 卫星定位、前摄人像模式不可用
- 方向、计步、光感、接近传感器读不到样本
- 拔数据线时偶发整机复位（上游已知问题，与内核 panic 无关）

**这不是本工具的缺陷，是上游移植的现状。** 本工具只负责把它装上去，不负责让它更好用。

### 五、法律

- 本工具不包含、不分发任何 Apple 版权内容
- 不包含、不分发任何小米固件
- 与小米、Redmi、Apple 均无关联
- 仅供学习研究，**严禁商用**
- 使用者需自行承担所在地法律法规的要求

### 六、责任

**使用本工具造成的一切后果由使用者自行承担。** 作者不对变砖、数据丢失、保修失效、法律纠纷负责。

如果你不完全理解上述风险，请不要使用。

## 开发说明

本工具的后端重构、界面设计、以及大量真机问题的排查，由以下 AI 模型辅助完成：

- **DeepSeek V4.1 flash**
- **ChatGPT 6.1 sol**
- **MiniMax M4**

代码、安全判断、刷写流程的最终责任仍在作者。AI 参与的是实现与排错，不是决策。

## 致谢

- 底层引导链 / XNU 移植：[@iola1999](https://github.com/iola1999/hackios-redmi-k90-annibale)
- 上游项目的所有贡献者

## 许可证

MIT，见 [LICENSE](LICENSE)。

上游组件按其各自的许可证分发；分发包含上游原创脚本的副本时，请保留 `LICENSES/hackios-redmi-k90-annibale.LICENSE`。
