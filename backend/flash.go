package backend

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// ============================================================================
//  刷写模块 —— 真机安全核心，语义等价移植自 hackios.ps1
//  保留：三道确认闸门、写后回读 SHA-256 校验、所有拒绝条件。
// ============================================================================

// Plan 对应 Step-Plan 返回的分区规划对象
//
// 带 json 标签是因为它会被落盘到 carve\plan.json：续接部署时「分区规划」
// 节点会被跳过，必须能从这里恢复出写入偏移，不能靠闭包变量。
type Plan struct {
	UserdataFirst int64 `json:"userdataFirst"`
	UserdataLast  int64 `json:"userdataLast"`
	DarwinFirst   int64 `json:"darwinFirst"`
	DarwinLast    int64 `json:"darwinLast"`
	VarFirst      int64 `json:"varFirst"`
	VarLast       int64 `json:"varLast"`
	F2fsBlocks    int64 `json:"f2fsBlocks"`
	TailSkip      int64 `json:"tailSkip"`
	TailSeek      int64 `json:"tailSeek"`
	TailCount     int64 `json:"tailCount"`
}

var (
	reUserdataLBA = regexp.MustCompile(`userdata:\s+LBA (\d+)\.\.(\d+)`)
	reDarwinLBA   = regexp.MustCompile(`darwin \(root\): LBA (\d+)\.\.(\d+)`)
	reVarLBA      = regexp.MustCompile(`darwin_var \(var\):\s+LBA (\d+)\.\.(\d+)`)
	reF2fsTarget  = regexp.MustCompile(`f2fs resize target: (\d+) blocks`)
	reTail        = regexp.MustCompile(`skip=(\d+) seek=(\d+) count=(\d+)`)
	reF2fsMount   = regexp.MustCompile(`\bf2fs\b`)
	reDmNode      = regexp.MustCompile(`/dev/block/(dm-\d+)`)
	// carve 工具输出的 f2fs 段落信息，用于判断尾部是否还有有效数据
	reF2fsTotalSegs = regexp.MustCompile(`f2fs superblock: total \d+ blocks, (\d+) main segments`)
	reF2fsNewSegs   = regexp.MustCompile(`f2fs resize target: \d+ blocks \((\d+) main segments\)`)
)

// pickCarveLayout 决定本次分区规划实际使用的容量。
//
// detected 是从上游 carve 工具探测出来的默认布局；chosen/hasChoice 是用户
// 显式选定的容量（交互输入或 --var-gib）。
//
// 抽成纯函数是为了能测：这个 bug 的成因就是「用户的选择被无条件覆盖」，
// 而原来这段判断埋在需要真机的 stepPlan 里，没有任何测试能碰到它。
// 返回第二个值表示「确实覆盖了上游默认」，供日志决定要不要提示。
func pickCarveLayout(detected CarveLayout, chosen int, hasChoice bool) (CarveLayout, bool) {
	out := detected
	if hasChoice && chosen > 0 {
		out.VarGiB = chosen
	}
	return out, out.VarGiB != detected.VarGiB
}

// parseSegmentValid 解析 /proc/fs/f2fs/<dev>/segment_info 的每个 segment 有效块数。
//
// 格式：每行 "<起始 segment 号> <x|有效块数> <x|有效块数> ..."，
// 一行可能覆盖多个连续 segment。与上游 carve 工具里的解析逻辑一致。
func parseSegmentValid(text string) map[int]int {
	m := make(map[int]int)
	for _, line := range strings.Split(text, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) < 2 {
			continue
		}
		seg, err := strconv.Atoi(fields[0])
		if err != nil {
			continue
		}
		for k, e := range fields[1:] {
			parts := strings.Split(e, "|")
			if len(parts) < 2 {
				continue
			}
			v, err := strconv.Atoi(parts[1])
			if err != nil {
				continue
			}
			m[seg+k] = v
		}
	}
	return m
}

// tailHasData 判断 [newSegs, totalSegs) 这段尾部是否还有有效块。
func tailHasData(valid map[int]int, newSegs, totalSegs int) bool {
	for s := newSegs; s < totalSegs; s++ {
		if valid[s] > 0 {
			return true
		}
	}
	return false
}

// parseF2fsSegs 从 carve 工具输出里解析 (newSegs, totalSegs)。
func parseF2fsSegs(text string) (newSegs, totalSegs int, ok bool) {
	if m := reF2fsTotalSegs.FindStringSubmatch(text); len(m) > 1 {
		totalSegs, _ = strconv.Atoi(m[1])
	}
	if m := reF2fsNewSegs.FindStringSubmatch(text); len(m) > 1 {
		newSegs, _ = strconv.Atoi(m[1])
	}
	return newSegs, totalSegs, newSegs > 0 && totalSegs > newSegs
}

// tryF2fsGc 触发 fstrim + f2fs 紧急 GC，等尾部 segment 清空。
//
// 只靠内核 GC 搬移，不写任何数据；最多等 3 分钟，失败返回 false。
// gc_urgent 在退出时一定关掉（defer），否则 GC 会一直跑着耗电。
func (a *App) tryF2fsGc(ctx context.Context, dmNode string, newSegs, totalSegs int) bool {
	// 先确认内核暴露了 gc_urgent，否则白等 3 分钟
	probe := a.invokeAdb("cat /sys/fs/f2fs/"+dmNode+"/gc_urgent 2>/dev/null", true, true)
	if strings.TrimSpace(probe) == "" {
		a.log.Warn("内核没有 gc_urgent 接口，无法触发紧急 GC")
		return false
	}
	if !a.assertToken("尾部 segment 有有效数据，将执行 fstrim + f2fs 紧急 GC 把数据搬走（只搬移有效块，不删数据）。", "GC TAIL") {
		a.log.Note("已取消 GC，未做任何修改")
		return false
	}
	a.log.Note("尾部 segment 有有效数据，尝试 fstrim + f2fs GC 把数据搬走（最多等 3 分钟）")
	a.invokeAdb("fstrim /data", true, true)
	a.invokeAdb("echo 1 > /sys/fs/f2fs/"+dmNode+"/gc_urgent", true, true)
	defer a.invokeAdb("echo 0 > /sys/fs/f2fs/"+dmNode+"/gc_urgent", true, true)

	deadline := time.Now().Add(180 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			a.log.Warn("已中止，停止等待 f2fs GC")
			return false
		case <-time.After(3 * time.Second):
		}
		seg := a.invokeAdb("cat /proc/fs/f2fs/"+dmNode+"/segment_info", true, true)
		valid := parseSegmentValid(seg)
		if len(valid) == 0 {
			continue
		}
		if !tailHasData(valid, newSegs, totalSegs) {
			a.log.Ok("f2fs GC 完成：尾部 segment 已清空")
			return true
		}
	}
	a.log.Warn("f2fs GC 等满 3 分钟，尾部仍有有效数据")
	return false
}

// stepPlan 等价 Step-Plan
func (a *App) stepPlan(ctx context.Context) (*Plan, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	tool := filepath.Join(a.cfg.RelDir, "hackios-xnu-kernel", "tools", "userdata-dual-carve.py")
	// 先拿上游默认布局（RootGiB/VarGiB/HasNvram 都从 release 的 carve 工具里读，
	// 不写死常量，上游改默认值能跟上）。
	detected := a.getCarveLayout()
	// 但用户显式选过的容量优先级更高。
	//
	// 这里原来是无条件 a.cfg.Carve = carve，等于把 askCarveSize / --var-gib
	// 的结果整个覆盖掉：用户输 32 GiB，实际仍按上游默认（v0.2.6 是 104 GiB）分区，
	// 安卓那边白白多被切走 70+ GiB，而且日志前后自相矛盾。
	// RootGiB 保持上游默认不动 —— 系统盘固定 16 GiB 是这条链路的既定前提。
	carve, overrode := pickCarveLayout(detected, a.cfg.Carve.VarGiB, a.cfg.CarveChosen)
	if overrode {
		a.log.Note(fmt.Sprintf("按你选定的容量规划：数据盘 %d GiB（上游默认 %d GiB 已忽略）",
			carve.VarGiB, detected.VarGiB))
	}
	a.cfg.Carve = carve
	a.log.Note(fmt.Sprintf("布局：darwin %d GiB + darwin_var %d GiB%s", carve.RootGiB, carve.VarGiB,
		map[bool]string{true: " + darwin_nvram", false: ""}[carve.HasNvram]))
	if _, err := os.Stat(tool); err != nil {
		return nil, fmt.Errorf("缺 carve 工具：%s", tool)
	}
	// 确认 /data 是 F2FS
	mount := a.invokeAdb(`grep " /data " /proc/mounts`, true, true)
	// 先分清「adb 连不上」和「真不是 F2FS」。
	// 不区分的话，设备掉线会报成「/data 不是 F2FS」，
	// 用户会去换 ROM，实际只是线松了。
	if msg, gone := adbDeviceGone(mount); gone {
		return nil, fmt.Errorf("读取 /data 挂载信息失败：%s\n这不是文件系统问题，是设备连接断了。重新插线、确认 `adb devices` 里只有这台 K90（状态为 device）再重试。", msg)
	}
	if strings.TrimSpace(mount) == "" {
		return nil, fmt.Errorf("读取 /data 挂载信息为空。手机可能没有 root，或者 adb shell 被拦了。先跑「状态分诊」确认设备状态。")
	}
	if !reF2fsMount.MatchString(mount) {
		return nil, fmt.Errorf("/data 不是 F2FS（当前：%s）。在线缩容只支持 F2FS，换回官方澎湃 OS 再试。", strings.TrimSpace(mount))
	}
	// 超级块必须从 dm 设备读，从 by-name/userdata 读到的不是 f2fs
	meta := filepath.Join(a.cfg.CarveDir, "userdata-meta-before.bin")
	dmNode := ""
	if m := reDmNode.FindStringSubmatch(mount); len(m) > 1 {
		dmNode = m[1]
	}
	if dmNode == "" {
		// 以前兜底成 dm-58：猜错就是读错设备，宁可停下让人看
		return nil, fmt.Errorf("没能从 /proc/mounts 里认出 /data 的 dm 节点（读到：%s）。先别动手，把这段输出发给作者。", strings.TrimSpace(mount))
	}
	a.log.Note("检测到 /data 位于 " + dmNode)
	if err := a.invokeAdbBin(fmt.Sprintf("dd if=/dev/block/%s bs=4096 count=1 2>/dev/null", dmNode), meta); err != nil {
		return nil, fmt.Errorf("读 /data 超级块失败：%s", fmtErr(err))
	}
	seg := a.invokeAdb("cat /proc/fs/f2fs/"+dmNode+"/segment_info", true, false)
	_ = os.WriteFile(filepath.Join(a.cfg.CarveDir, "segment_info-before.txt"), []byte(seg), 0644)

	py := a.findPython()
	if py == "" { return nil, fmt.Errorf("找不到 Python，无法运行分区规划工具") }
	cmd := hideWindow(exec.Command(py, tool, a.cfg.CarveDir, "--root-gib", strconv.Itoa(carve.RootGiB), "--var-gib", strconv.Itoa(carve.VarGiB)))
	// 走统一执行器：分区规划可能跑几分钟，必须能在中止时被杀掉
	res := a.runCmdObj(cmd)
	err := res.Err
	text := res.Combined
	for _, l := range strings.Split(text, "\n") { a.log.Note(l) }
	if err != nil {
		a.log.Warn("carve 工具退出码非 0，继续检查输出关键字")
	}
	if strings.Contains(text, "does not contain valid 4K f2fs superblock") {
		return nil, fmt.Errorf("超级块无效（是不是从 by-name 读了？必须从 dm 节点读）")
	}
	if strings.Contains(text, "segments past new boundary contain valid blocks") {
		// 尾部有有效数据：先试 fstrim + f2fs 紧急 GC 把数据搬走，再重跑规划。
		// 很多机器 /data 空间够，但 f2fs 的日志式分配把零散数据落在尾部，
		// 直接拒绝会让用户卡死在这一步。
		if newSegs, totalSegs, ok := parseF2fsSegs(text); ok && a.tryF2fsGc(ctx, dmNode, newSegs, totalSegs) {
			// carve 工具读的是 segment_info-before.txt，GC 后必须重新落盘
			segNew := a.invokeAdb("cat /proc/fs/f2fs/"+dmNode+"/segment_info", true, false)
			_ = os.WriteFile(filepath.Join(a.cfg.CarveDir, "segment_info-before.txt"), []byte(segNew), 0644)
			res = a.runCmdObj(hideWindow(exec.Command(py, tool, a.cfg.CarveDir, "--root-gib", strconv.Itoa(carve.RootGiB), "--var-gib", strconv.Itoa(carve.VarGiB))))
			text = res.Combined
			for _, l := range strings.Split(text, "\n") { a.log.Note(l) }
		}
		if strings.Contains(text, "segments past new boundary contain valid blocks") {
			return nil, fmt.Errorf("尾部 segment 有有效数据，缩容会丢数据，拒绝继续。\n" +
				"建议：先把数据盘容量调小（--var-gib 32）再试；或在手机上清理 /data 后重试；\n" +
				"最彻底的办法是备份 /data 后格式化再部署。")
		}
	}
	if !strings.Contains(text, "all tail segments are empty and safe to shrink") {
		return nil, fmt.Errorf("未通过 segment 安全校验，拒绝继续")
	}
	a.log.Ok("segment 校验通过：被切走的区域没有有效块")

	p := &Plan{}
	if m := reUserdataLBA.FindStringSubmatch(text); len(m) > 2 { p.UserdataFirst, _ = strconv.ParseInt(m[1], 10, 64); p.UserdataLast, _ = strconv.ParseInt(m[2], 10, 64) }
	if m := reDarwinLBA.FindStringSubmatch(text); len(m) > 2 { p.DarwinFirst, _ = strconv.ParseInt(m[1], 10, 64); p.DarwinLast, _ = strconv.ParseInt(m[2], 10, 64) }
	if m := reVarLBA.FindStringSubmatch(text); len(m) > 2 { p.VarFirst, _ = strconv.ParseInt(m[1], 10, 64); p.VarLast, _ = strconv.ParseInt(m[2], 10, 64) }
	if m := reF2fsTarget.FindStringSubmatch(text); len(m) > 1 { p.F2fsBlocks, _ = strconv.ParseInt(m[1], 10, 64) }
	if m := reTail.FindStringSubmatch(text); len(m) > 3 {
		p.TailSkip, _ = strconv.ParseInt(m[1], 10, 64)
		p.TailSeek, _ = strconv.ParseInt(m[2], 10, 64)
		p.TailCount, _ = strconv.ParseInt(m[3], 10, 64)
	}
	if p.DarwinFirst == 0 {
		return nil, fmt.Errorf("没能解析出 LBA，请人工核对工具输出")
	}
	for name, v := range map[string]int64{"F2fsBlocks": p.F2fsBlocks, "TailSkip": p.TailSkip, "TailSeek": p.TailSeek, "TailCount": p.TailCount} {
		if v <= 0 { return nil, fmt.Errorf("工具输出里没有解析到 %s，拒绝继续。请把上面的输出发给作者。", name) }
	}

	// 交叉校验：期望的 darwin 起始 LBA 由探测到的布局推出来，不是写死的常量。
	// 不一致只警告不中止（跟 PS1 一样），提醒用户「勿抄任何数字」。
	if total := K90Baseline.TotalBlocks; total > 0 {
		carveBlocks := int64(carve.RootGiB+carve.VarGiB) * (1 << 30) / 4096
		expectFirst := total - carveBlocks
		if expectFirst > 0 && p.DarwinFirst != expectFirst {
			a.log.Warn(fmt.Sprintf("darwin 起始 LBA 为 %d，按 %d+%d GiB 布局算是 %d——按本机 GPT 重算，勿抄任何数字",
				p.DarwinFirst, carve.RootGiB, carve.VarGiB, expectFirst))
		}
	}

	a.log.Emit("", ColorDefault)
	a.log.Emit("     +--------------+----------------------+------------+", ColorWhite)
	a.log.Emit("     | 分区         | LBA 范围             | 大小       |", ColorWhite)
	a.log.Emit("     +--------------+----------------------+------------+", ColorWhite)
	row := func(name string, first, last int64) {
		gib := float64(last-first+1) * 4096 / (1 << 30)
		a.log.Emit(fmt.Sprintf("     | %-12s | %8d - %7d | %7.1f GiB|", name, first, last, gib), ColorWhite)
	}
	row("userdata", p.UserdataFirst, p.UserdataLast)
	row("darwin", p.DarwinFirst, p.DarwinLast)
	row("darwin_var", p.VarFirst, p.VarLast)
	a.log.Emit("     +--------------+----------------------+------------+", ColorWhite)
	return p, nil
}

// stepCarve 等价 Step-Carve（三道确认闸门 + f2fs 缩容 + GPT 写入）
func (a *App) stepCarve(p *Plan) error {
	// p 为 nil 说明上游没把规划传下来（续接状态异常）。这里必须显式拒绝：
	// 空指针 panic 会发生在取 DarwinFirst 那一行，比明确报错难查得多。
	if p == nil {
		return fmt.Errorf("分区规划为空（续接状态异常），未做任何修改。请点「放弃断点」后从头部署。")
	}
	// 前置校验：少任何一个字段都不能开始
	if p.DarwinFirst <= 0 || p.F2fsBlocks <= 0 || p.TailSkip <= 0 || p.TailSeek <= 0 || p.TailCount <= 0 {
		return fmt.Errorf("分区规划的字段不完整，未做任何修改。请重新运行分区规划。")
	}
	a.log.Big("D A N G E R", "下一步会缩小 Android 的 /data", "并改写 GPT 分区表", "")
	// 缩容量按本次实际计划算，不写死：v0.2.6 是 16 GiB 系统盘 + 104 GiB 数据盘 + 32 MiB nvram
	carveGiB := float64((p.DarwinLast-p.DarwinFirst+1)+(p.VarLast-p.VarFirst+1)) * 4096 / (1 << 30)
	a.log.Warn(fmt.Sprintf("开始后不能重启、不能断线。缩小的是尾部约 %.0f GiB，工具已确认该区域无有效块。", carveGiB))
	a.log.Note("个人数据不会被动，但请自行确认已备份。")

	// 闸门 1：风险确认
	if !a.assertToken("这是最后一道确认。", "YES I KNOW THE RISK") { return errAborted }
	// 闸门 2：数字确认
	if !a.assertNumber("请输入 darwin 起始 LBA 以确认你看过上面的表：", p.DarwinFirst) { return errAborted }
	// 闸门 3：GO
	a.log.Emit("", ColorDefault)
	ans, ok := a.askText("输入 GO 开始（其他任意键放弃）")
	if !ok || trimToken(ans) != "GO" {
		a.log.Err("已放弃，未做任何修改。")
		return errAborted
	}

	// f2fs 缩容
	tool := filepath.Join(a.cfg.RelDir, "android", "f2fs-resize")
	if _, e := os.Stat(tool); e != nil { return fmt.Errorf("找不到 %s", tool) }
	// 推上去必须确认到位：推失败还往下走，执行的是手机上的残留旧文件
	if err := a.pushFile(tool, "/data/local/tmp/f2fs-resize"); err != nil { return err }
	a.invokeAdb("chmod 755 /data/local/tmp/f2fs-resize", true, false)
	r := a.invokeAdb(fmt.Sprintf("/data/local/tmp/f2fs-resize /data %d", p.F2fsBlocks), true, true)
	a.log.Note(r)
	if !strings.Contains(r, "done") { return fmt.Errorf("f2fs 缩容失败：%s", r) }
	a.log.Ok("f2fs 缩容完成")

	// 写 GPT
	head := filepath.Join(a.cfg.CarveDir, "gpt-head.new")
	tail := filepath.Join(a.cfg.CarveDir, "gpt-tail.new")
	if _, e := os.Stat(head); e != nil { return fmt.Errorf("找不到 gpt-head.new，先跑分区规划") }
	if _, e := os.Stat(tail); e != nil { return fmt.Errorf("找不到 gpt-tail.new，先跑分区规划") }
	if err := a.pushFile(head, "/data/local/tmp/gpt-head.new"); err != nil { return err }
	if err := a.pushFile(tail, "/data/local/tmp/gpt-tail.new"); err != nil { return err }
	cmds := []string{
		"dd if=/data/local/tmp/gpt-head.new of=/dev/block/sda bs=4096 skip=2 seek=2 count=2 conv=notrunc,fsync",
		"dd if=/data/local/tmp/gpt-head.new of=/dev/block/sda bs=4096 skip=1 seek=1 count=1 conv=notrunc,fsync",
		fmt.Sprintf("dd if=/data/local/tmp/gpt-tail.new of=/dev/block/sda bs=4096 skip=%d seek=%d count=%d conv=notrunc,fsync", p.TailSkip, p.TailSeek, p.TailCount),
	}
	for _, c := range cmds {
		o := a.invokeAdb(c, true, true)
		if !ddSucceeded(o) {
			return fmt.Errorf("GPT 写入失败：%s", strings.TrimSpace(o))
		}
		short := c; if len(short) > 60 { short = short[:60] }
		a.log.Ok(short + "…")
	}
	a.log.Ok("GPT 已写入")
	return nil
}

var (
	errAborted = fmt.Errorf("用户中止")
	regexpErr  = regexp.MustCompile(`error|cannot|No space`)
)

// refuse 打印错误并返回一个错误，专供「主动拒绝执行」的分支使用。
//
// 存在这个函数的唯一理由，是消灭一类反复出现的 bug：
// 函数里 a.log.Err("没检测到设备") 之后写 return nil，
// runTask 拿到 nil 就报告「跑完了」，界面绿字、进度 100%，
// 而用户什么都没做成。刷机工具最不能容忍这种假成功 ——
// 用户会以为刷进去了，然后去排查为什么开不了机。
//
// 约定：任何「没做成」的出口都必须返回 error，哪怕它只是环境不满足。
func (a *App) refuse(format string, args ...interface{}) error {
	msg := fmt.Sprintf(format, args...)
	a.log.Err(msg)
	return errors.New(msg)
}

// ddSucceeded 判断一次 dd 写入是否真的成功。
//
// 原来的判定是 `regexpErr = error|cannot|No space`，漏了最典型的一种失败：
// root 授权被撤、dm 只读时的 "Permission denied" / "Operation not permitted"。
// 漏判的后果不是报错，而是继续往下走 —— 分区表根本没写进去，
// 日志却打「GPT 已写入」，接着往一个旧布局里写 15 GB。
//
// 现在的判定反过来：必须看到 dd 自己的统计行 "records out" 才算成功。
// 宁可误报失败让人重试，也不能漏报失败让人以为写好了。
func ddSucceeded(out string) bool {
	if strings.TrimSpace(out) == "" {
		return false
	}
	if regexpWriteDeny.MatchString(out) {
		return false
	}
	return strings.Contains(out, "records out")
}

// stepWriteImages 等价 Step-WriteImages（写入 + 写后回读 SHA-256 校验）
func (a *App) stepWriteImages(p *Plan) error {
	// 同 stepCarve：没有规划就算不出 seek 偏移，宁可停下也不猜
	if p == nil {
		return fmt.Errorf("分区规划为空（续接状态异常），未写入任何镜像。请点「放弃断点」后从头部署。")
	}
	// 写之前先确认手机放得下（最大单个 dmg 约 9.8 GB）。
	// /data 不够会在写到一半失败、留下不完整分区，比提前拒绝危险得多。
	if err := a.checkPhoneFreeSpace(12); err != nil {
		return err
	}
	// 不管成功失败，最后都把 /data/local/tmp 里的暂存镜像删掉：
	// 三个 dmg 加起来 15 GB，留在手机上会一直占着空间。
	defer func() {
		a.invokeAdb("rm -f /data/local/tmp/os.dmg /data/local/tmp/systemos.dmg /data/local/tmp/appos.dmg", true, true)
	}()
	type img struct { f string; seek int64 }
	imgs := []img{
		{"os.dmg", p.DarwinFirst},
		{"systemos.dmg", p.DarwinFirst + 2382336},
		{"appos.dmg", p.DarwinFirst + 3666944},
	}
	done := 0
	for _, m := range imgs {
		src := filepath.Join(a.cfg.RelDir, "ipsw", m.f)
		info, err := os.Stat(src)
		if err != nil { return fmt.Errorf("缺文件：%s", src) }
		// 回读校验按块算哈希：文件大小必须是 4096 的整数倍，
		// 否则 dd 写出的是不完整块，回读哈希必然对不上（误报「写坏了」）
		if info.Size()%4096 != 0 {
			return fmt.Errorf("%s 大小 %d 不是 4096 的整数倍（余 %d 字节）。这个 dmg 不完整或来源不对，拒绝写入，先查清再继续。", m.f, info.Size(), info.Size()%4096)
		}
		a.log.Note(fmt.Sprintf("%s -> LBA %d", m.f, m.seek))
		if err := a.pushFile(src, "/data/local/tmp/"+m.f); err != nil { return err }
		c := fmt.Sprintf("dd if=/data/local/tmp/%s of=/dev/block/sda bs=4096 seek=%d conv=notrunc,fsync && rm -f /data/local/tmp/%s", m.f, m.seek, m.f)
		o := a.invokeAdb(c, true, true)
		if !ddSucceeded(o) {
			return fmt.Errorf("写入 %s 失败：%s", m.f, strings.TrimSpace(o))
		}
		// 写后回读校验：哈希在手机上算，只有 64 字节回传
		blocks := info.Size() / 4096
		expect, err := sha256Lower(src)
		if err != nil { return err }
		dev := a.invokeAdb(fmt.Sprintf("dd if=/dev/block/sda bs=4096 skip=%d count=%d 2>/dev/null | sha256sum", m.seek, blocks), true, true)
		fields := strings.Fields(dev)
		got := ""
		if len(fields) > 0 { got = strings.ToLower(fields[0]) }
		if got != expect { return fmt.Errorf("%s 回读校验失败：device=%s host=%s", m.f, got, expect) }
		short := got; if len(short) > 16 { short = short[:16] }
		a.log.Ok(fmt.Sprintf("%s 已写入并校验（%d 块，%s）", m.f, blocks, short))
		done++
		a.stageProgress(done*100/len(imgs), fmt.Sprintf("%d/%d 个镜像", done, len(imgs)))
	}
	return nil
}