# PS1 → Go 安全语义回填说明（v2.1，含第二轮自检补充）

回填原则：**PS1 里的每个安全判断都搬过来，行为不改；Go 版自己已经做得更好的地方全部保留。**

> 环境限制：本机没有 Go 工具链，改动是逐文件人工核对 + 括号配平检查，
> 请务必在 Windows 上先跑 `go build -tags production ./...` 再打包。

---

## 第一轮：安全语义（15 项）

### 1. 二进制读取（最严重）

`proc.go` → `invokeAdbBin`

- 改前：`adb shell <cmd>` + `bytes.ReplaceAll(stdout, "\r\n", "\n")`
- 改后：`adb exec-out su -c '<cmd>'`，一个字节都不碰，直接 `writeFileSafe`
- 影响面：GPT 备份、modemst / fsg / persist 分区 dump、`userdata-meta-before.bin`、固件采集
- 输出为空直接报错，不再拿空文件冒充成功

### 2. 验屏闸门

`flash3.go` → `stepSmokeTest`

1. 镜像改回 `payload/loader-shell.img`（2.15 MB 外壳）
2. `fastboot boot` 被拒绝时，输 `SKIP` 才继续，否则中止
3. boot 后等 22 秒，确认 `fastboot devices` 里出现 `xnuloader`
4. 强制输入 `SAW MENU`，不匹配 `return errAborted`
5. 无论走哪条路先 `sendRebootToAndroid()`，再 `waitForAndroid(180)`
6. 没收到确认输入也中止，保证手机已离开 bootloader

### 3. 备份清单

`flash3.go` → `stepBackup`

- 默认恢复 PS1 的 18 项：boot_a/b、init_boot_a/b、vendor_boot_a/b、dtbo_a/b、
  modem_a、modemst1、modemst2、fsg、persist、keystore、devinfo、secdata、vbmeta_a/b
- `full` 恢复「枚举所有 ≤2 GiB 的具名分区」（跳过 super / userdata），枚举为空直接报错
- GPT 复用已有文件时也校验 32768 字节
- 失败分区汇总成一条警告，点名那四个不可恢复的分区

### 4. 多设备保护

`proc.go` → `selectAdbSerial` / `adbArgs` / `fastbootArgs` / `refreshAdbDevices`

- 多台时逐台查 `ro.product.device`，只认 `annibale`，认不出就抛错
- 选定后所有 adb / fastboot 统一带 `-s`
- 插拔后自动作废缓存重选

### 5. 中止是真中止

`app.go` / `proc.go` / `flash3.go`

- `runCmdObj` 改成 `Start()` → 登记 → `Wait()` → 注销
- `AbortTask`：置 aborted、cancel ctx、`killProcs()`
- `OnShutdown` 也 killProcs，不留孤儿
- `waitForFastboot` / `waitForAndroid` 循环检查 `Aborted()`
- `runNode` 在阶段开始前和结束后都检查中止标记

### 6. 轮询降载

`device.go` → `pollDeviceInfo`

- 只跑 `adb devices`；任务在跑直接返回 `busy`；有设备时只补 6 条轻量 getprop + 一次 `dumpsys battery`
- fastboot 探测只在没有 adb 设备时做，至少隔 12 秒（对应 PS1 `$DevLastFb`）
- 前端 `stateText` 增加 `busy: '任务执行中'`

### 7. push 结果校验

`proc.go` → `pushFile`：exit code + 输出含 `pushed` + `wc -c` 三重校验

### 8. dmg 块数取整

`flash.go` → `stepWriteImages`：写入前断言 `size % 4096 == 0`，不满足直接拒绝

### 9. dm 节点不再猜

`flash.go` → `stepPlan`：删掉 `dm-58` 兜底，认不出就报错；读超级块失败也报错

### 10. 布局探测 + LBA 交叉校验

`config.go` → `getCarveLayout`（读 `NVRAM_NAME` / `--root-gib default` / `--var-gib default`，无 nvram 旧版按 32 GiB）
`flash.go` → `stepPlan` 加 darwin 起始 LBA 交叉校验，不一致警告「按本机 GPT 重算，勿抄任何数字」

### 11. Python 定位

`patch.go` → `findPython` / `isStoreAlias` / `pythonOK`

- 跳过 Microsoft Store 零字节别名，保留 WindowsApps 下的真 Python
- glob 展开常见安装位置（含 python.org Install Manager、anaconda、miniconda）
- 每个候选真跑 `sys.version_info`，要求 3.10+

### 12. 错误包内容

`diag.go` → `newErrorBundle`：补回 console.log、device_state（含 df /data）、
dmesg、logcat crash、tombstones 清单、environment，全部过 `protectLogText` 脱敏

### 13. 完整部署前置检查

`flash3.go` → `startInstall`：先 `requireEnvReady()`，再 `showHealthReport()`，
拦代号不是 annibale、电量 < 20%

### 14. 快速通道镜像校验

`flash2.go` → `stepFastFlash`：允许 WorkDir 或 RelDir；小于 1 MB 直接拒绝

### 15. 前端体验

- 日志 DOM 上限 3000 行，手动上翻时暂停跟随
- `syncGate()` 每 2 秒问 `GateActive`，补回错过的 ask 事件
- CLI 开关 `--skip-download` / `--backup-full` / `--dry-run` 接上，启动横幅显示当前生效项

---

## 第三轮：一键部署环境（按你的要求补全）

你说得对，免去繁杂的部署环境本来就是这个工具的初衷。这一轮把 PS1 的
`Repair-WithWinget` + `Step-Environment` 的「问一句 → 自动补齐 → 复查」完整搬了过来。

### 24. 一键部署环境

`basics.go` → `stepEnvironment(install bool)` / `repairWithWinget` / `installCryptography` / `showEnvTable` / `missingRequired`

跟 PS1 一致的流程：

1. 检查环境，按固定顺序打印表格（`OK` / `--` 可选 / `MISS` 必需）
2. 有缺项时在日志下方问一句「是否尝试自动补齐？(Y = 补齐 / n = 跳过)」
3. 说 Y 就逐项处理：
   - `Python` → `winget install Python.Python.3.12`
   - `7-Zip` → `winget install 7zip.7zip`
   - `adb` / `fastboot` → `winget install Google.PlatformTools`
   - `cryptography` → `pip install cryptography -i 阿里云镜像`
4. winget 走 600 秒超时，失败只回显最多 3 行含 error / 错误 / 0x 的行
5. **复查一遍**（不直接信任第一次安装结果），还缺就明确列出

前端新增按钮 **「一键部署环境（自动补齐）」**（`RunEnvFix`，主色样式，放在「环境与只读诊断」分组第一位）。
`RunEnvCheck` 保持只读，不装任何东西。

### 25. 完整部署前自动过环境闸口

`flash3.go` → `startInstall` 开头改为 `ensureEnvForInstall()`

- 环境齐全 → 直接过
- 环境缺 → 打印表格 + 就地走一次「自动补齐」流程
- 补齐后仍缺 → 明确报错并**不开始任何刷写操作**

这对应 PS1 `Start-Install` 开头那句 `if (-not $script:EnvOk) { if (-not (Step-Environment)) { return } }`。

### 26. 启动时轻量提示

`app.go` → `quickEnvHint`

启动横幅后面加一行：缺什么就直说「环境提示：未找到 Python、7-Zip。」，
并提示可以点「一键部署环境」。只查存在性，不装东西、不起 adb server，
所以不会拖慢启动，也不会在用户没同意时改动系统。

---

## 第二轮：自检发现的漏项（8 项）

### 16. 固件比对几乎是空的 ← 最严重

原 v2 的 `firmwareCheck` 只对三条 zap 路径跑 `sha256sum`，然后「导出」。
PS1 的 `Start-FirmwareCheck` 是整套：

- 从 release 的 `manifest.json` 读 `expected.firmware_sha256`（权威清单）
- 逐项在 `fw\` / `fw\_chk_wifi\` / `fw\_chk_bt\` 找文件，算哈希
- 与本机基线 / 随包 `fw-baseline-known-good.json` 逐项对比
- 只有「与基线不同」的那几项才是真正的线索
- 可保存基线（`LOCALAPPDATA\hackios\fw-baseline.json`）
- 可导出纯哈希清单（几十 KB，可直接发出去对比）

→ 新增 `backend/firmware.go`，完整重写。`triage.go` 里的旧实现已删除。
按钮拆分：`RunFirmware`（只比对）/ `RunFirmwareExport`（比对并导出）/ `RunFirmwareBaseline`（保存基线）。

### 17. 环境检查缺 PS1 的几处实际做法

`basics.go` → `stepEnvironment` / `checkEnv` / `refreshEnvPath` / `checkLzfse` / `requireEnvReady`

- PATH 拼上 ProgramFiles / ProgramFiles(x86) / LOCALAPPDATA 与 `C:\Program Files\7-Zip`
- Python 找到后把它所在目录插进 PATH
- adb / fastboot 都 OK 时顺手 `adb start-server`
- `cryptography` 缺失时点「环境检查」会真的装（阿里云镜像，只打印最后两行）
- `lzfse.dll` + `sitecustomize.py` 存在时把目录挂到 `PYTHONPATH`
- 固定显示顺序（`envOrder`），不再因 map 迭代顺序每次乱
- `requireEnvReady()` 给只读诊断用：缺必需组件就拦住

### 18. 7-Zip 不在 PATH 时找不到

`flash3.go` → `find7z`：补 `C:\Program Files\7-Zip\7z.exe` 等常见路径，认 `7za`

### 19. 解包方式

`flash3.go` → `stepUnpack`

- 优先系统 `tar -xzf`（Windows 10+ 自带），失败退回 7-Zip
- 解包后必须存在 `manifest.json`，否则判为不完整

### 20. release 校验的提示信息

`flash3.go` → `stepVerify`：打印计算值与官方值，不匹配时文案与 PS1 一致（「可能下载不完整或被篡改」）

### 21. dmg 内容校验缓存

`flash3.go` → `dmgVerifiedFresh` / `writeDmgVerified`

- 搬回 PS1 的 `.verified` 标记（每项记「文件名|大小|mtime」）
- 命中就跳过重算（PS1 注释里写「约 20 秒」）；内容不符时连标记一起删

### 22. 固件提取自检

`flash3.go` → `stepFirmware` 末尾

- 调 `mk-fw-wifi.py extract` / `mk-fw-bt.py extract` 自检
- 工具不存在或输入缺失时跳过，不算失败
- 失败时打印该工具原始输出，提示「版本可能不兼容」

### 23. 下载阶段的中止检查

`flash3.go` → `stepDownload` 开头加 `Aborted()` 检查

---

## 保留的 v2 原有改进（未改动）

- `stepIpsw` 的完整下载解密链路（大小比对 → 内容校验 → 复用兄弟目录 → `assemble.py ipsw` → 产物复核 → 再验内容）
- `stepAssemble` 的完整参数拼装（`--ipsw --modem --bluetooth --zap [--iris] [--camera] [--wifi-mac-file]`）
- `stepFirmware` 的 ZAP 四路径探测、相机配方从 plist 读、`readFactoryWifiMac` / `validFactoryMac`
- `ensureWifiArg` 注入 `wifi=1`
- `upstream.go` 上游版本跟随（无可信 SHA 时拒绝自动跟进）
- `hideWindow` 隐藏子进程黑窗
- `wailsbridge.js` 兼容 `window.go.backend.App`

---

## 仍然存在、需要你决定或确认的

1. **没编译过**：本机无 Go 工具链，请先 `go build -tags production ./...`
2. **`payload/loader-shell.img` 是否存在**：新版验屏硬依赖它。如果上游 v0.2.6 的
   release 里没有这个文件，验屏会直接报「找不到」并中止。需要你确认一次。
3. **PS1 的 winget 自动修复**：已按你的要求补上（第 24~25 条）。现在的行为是
   「先问一句再装」，不是静默安装。如果你想完全静默（不弹确认框），我可以加一个
   `--yes-env` 开关，但建议保留确认。
4. **PS1 的图形界面（WinForms 自绘 MIUIx）** 没有对应移植，前端是 Web 复刻。
   视觉细节（圆角、阴影、按钮悬停说明）如果要完全一致，还得单独比一轮。
5. **`Config.SkipDownload` 的语义**：现在 `--skip-download` 会跳过下载但仍做校验，
   如果文件不存在会在 `stepVerify` 报「找不到下载文件」——这符合 PS1 行为，但提示可以更友好。
6. **`stepBackup` 已有文件直接跳过**，所以中途失败后重跑是「续做」，但界面没提示哪些是复用的。