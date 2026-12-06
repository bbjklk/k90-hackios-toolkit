package backend

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"time"
)

// GateManager 管理确认闸门：任务 goroutine 发 ask 并阻塞等待，前端调用 Submit 解锁。
// 等价替代 PowerShell 的 Assert-TypedToken / Assert-TypedNumber / Read-Host。
type GateManager struct {
	mu       sync.Mutex
	ctx      context.Context
	seq      int
	pending  chan string
	active   bool
	prompt   string
}

func NewGateManager() *GateManager {
	return &GateManager{}
}

func (g *GateManager) SetContext(ctx context.Context) {
	g.mu.Lock()
	g.ctx = ctx
	g.mu.Unlock()
}

// Submit 前端提交输入（绑定方法调用入口）。返回是否成功递交给等待者。
func (g *GateManager) Submit(value string) bool {
	g.mu.Lock()
	ch := g.pending
	active := g.active
	g.mu.Unlock()
	if !active || ch == nil {
		return false
	}
	select {
	case ch <- value:
		return true
	case <-time.After(2 * time.Second):
		return false
	}
}

// IsActive 是否有等待中的闸门（前端据此显示/隐藏输入框）
func (g *GateManager) IsActive() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.active
}

// ask 发 ask 事件并等待前端输入，带超时保护
func (g *GateManager) ask(prompt string, timeout time.Duration) (string, bool) {
	g.mu.Lock()
	g.seq++
	seq := g.seq
	ch := make(chan string, 1)
	g.pending = ch
	g.active = true
	g.prompt = prompt
	ctx := g.ctx
	g.mu.Unlock()

	defer func() {
		g.mu.Lock()
		g.active = false
		g.pending = nil
		g.mu.Unlock()
		emit(ctx, "ask:clear", nil)
	}()

	if ctx != nil {
		emit(ctx, "ask", map[string]interface{}{
			"seq":    seq,
			"prompt": prompt,
		})
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	// ctx 可能是 nil（OnStartup 之前就被调用），nil 接口调 Done() 会 panic，
	// 所以先取成一个可能为 nil 的 channel，nil channel 在 select 里永远阻塞。
	var done <-chan struct{}
	if ctx != nil {
		done = ctx.Done()
	}
	select {
	case v := <-ch:
		return v, true
	case <-timer.C:
		return "", false
	case <-done:
		return "", false
	}
}

// assertToken 对应 Assert-TypedToken：输入必须严格等于 token（大小写敏感）
func (a *App) assertToken(prompt, token string) bool {
	a.log.Emit("", ColorDefault)
	a.log.Emit("     "+prompt, ColorYellow)
	a.log.Emit("     请输入（区分大小写）："+token, ColorWhite)
	ans, ok := a.gate.ask("请输入（区分大小写）："+token, 5*time.Minute)
	if !ok {
		a.log.Err("等待输入超时，已中止，未做任何修改。")
		return false
	}
	if ans != token { // Go 的 == 天然大小写敏感，等价 -cne
		a.log.Err("输入不匹配，已中止，未做任何修改。")
		return false
	}
	a.log.Ok("已确认。")
	return true
}

// assertNumber 对应 Assert-TypedNumber：输入必须是整数且等于 expected
func (a *App) assertNumber(prompt string, expected int64) bool {
	a.log.Emit("", ColorDefault)
	a.log.Emit("     "+prompt, ColorYellow)
	a.log.Emit("     期望值："+strconv.FormatInt(expected, 10), ColorWhite)
	ans, ok := a.gate.ask("期望值："+strconv.FormatInt(expected, 10), 5*time.Minute)
	if !ok {
		a.log.Err("等待输入超时，已中止，未做任何修改。")
		return false
	}
	if trimToken(ans) == "" {
		a.log.Err("没有输入，已中止，未做任何修改。")
		return false
	}
	v, err := strconv.ParseInt(trimToken(ans), 10, 64)
	if err != nil || v != expected {
		a.log.Err(fmt.Sprintf("输入不匹配（你输入的是 '%s'），已中止。", ans))
		return false
	}
	a.log.Ok("数字一致。")
	return true
}

// askText 通用单行输入（对应 Step-Carve 里的 "输入 GO" 和确认重启 Y/n）
func (a *App) askText(prompt string) (string, bool) {
	a.log.Emit("     "+prompt, ColorYellow)
	return a.gate.ask(prompt, 5*time.Minute)
}
