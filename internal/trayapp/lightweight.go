package trayapp

// 轻量模式（Lightweight Mode）生命周期控制：
// 窗口关闭隐藏后启动延迟定时器（默认 1 分钟），到期且仍隐藏时销毁 WebView 窗口以释放内存，
// 托盘与后台同步/传输继续运行；再次打开时懒重建窗口，并以 Hidden: true + WindowRuntimeReady
// （附 1.5 秒兜底定时器）方式显示，避免首帧白屏闪烁。

import (
	"runtime"
	"runtime/debug"
	"sync"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"

	"mytgfs/internal/push"
)

const (
	defaultLightweightDelay = time.Minute
	defaultRevealFallback   = 1500 * time.Millisecond
)

// freeOSMemory 默认调用 debug.FreeOSMemory，供单测替换为计数桩。
var freeOSMemory = debug.FreeOSMemory

// windowHandle 抽象主窗口最小操作集，方便单测在不启动 GUI 主循环的情况下验证生命周期。
type windowHandle interface {
	Show()
	Focus()
	Hide()
	SetURL(url string)
	Close()
}

type wailsWindow struct {
	w *application.WebviewWindow
}

func (w wailsWindow) Show()             { w.w.Show() }
func (w wailsWindow) Focus()            { w.w.Focus() }
func (w wailsWindow) Hide()             { w.w.Hide() }
func (w wailsWindow) SetURL(url string) { w.w.SetURL(url) }
func (w wailsWindow) Close()            { w.w.Close() }

// revealGate 保证懒重建窗口在 WindowRuntimeReady 或兜底定时器到期时仅显窗一次，防止白屏闪烁。
type revealGate struct {
	mu    sync.Mutex
	done  bool
	timer *time.Timer
	fn    func()
}

func newRevealGate(fallback time.Duration, fn func()) *revealGate {
	if fallback <= 0 {
		fallback = defaultRevealFallback
	}
	g := &revealGate{fn: fn}
	g.mu.Lock()
	g.timer = time.AfterFunc(fallback, g.Trigger)
	g.mu.Unlock()
	return g
}

// Trigger 立即执行一次显窗回调并停掉兜底定时器。
func (g *revealGate) Trigger() {
	if g == nil {
		return
	}
	g.mu.Lock()
	if g.done {
		g.mu.Unlock()
		return
	}
	g.done = true
	if g.timer != nil {
		g.timer.Stop()
		g.timer = nil
	}
	fn := g.fn
	g.mu.Unlock()
	if fn != nil {
		fn()
	}
}

// Stop 取消尚未触发的兜底显窗，避免窗口被销毁或重新隐藏后延迟弹出。
func (g *revealGate) Stop() {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.done = true
	if g.timer != nil {
		g.timer.Stop()
		g.timer = nil
	}
	g.mu.Unlock()
}

// lightweightController 管理「隐藏 -> 延迟销毁 WebView」的无竞态状态机。
type lightweightController struct {
	mu       sync.Mutex
	delay    time.Duration
	enabled  func() bool
	onExpire func()

	hidden bool
	closed bool
	timer  *time.Timer
	gen    uint64
}

func newLightweightController(delay time.Duration, enabled func() bool, onExpire func()) *lightweightController {
	if delay <= 0 {
		delay = defaultLightweightDelay
	}
	return &lightweightController{
		delay:    delay,
		enabled:  enabled,
		onExpire: onExpire,
	}
}

// OnHidden 在主窗口关闭转入后台隐藏时调用：开启轻量模式则启动销毁定时器。
func (c *lightweightController) OnHidden() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	c.hidden = true
	if c.enabled != nil && c.enabled() {
		c.armLocked()
	}
}

// OnShow 在主窗口重新打开/显示时调用：立即取消尚未触发的销毁定时器。
func (c *lightweightController) OnShow() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.hidden = false
	c.disarmLocked()
}

// OnSettingChanged 在设置变更时调用：关闭立即撤防；隐藏期开启则立即布防。
func (c *lightweightController) OnSettingChanged(on bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	if !on {
		c.disarmLocked()
		return
	}
	if c.hidden && c.timer == nil {
		c.armLocked()
	}
}

// Close 在应用退出时停掉所有定时器并阻止后续回调。
func (c *lightweightController) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	c.hidden = false
	c.disarmLocked()
}

func (c *lightweightController) armLocked() {
	c.disarmLocked()
	gen := c.gen
	c.timer = time.AfterFunc(c.delay, func() {
		c.fire(gen)
	})
}

func (c *lightweightController) disarmLocked() {
	c.gen++
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
}

func (c *lightweightController) fire(gen uint64) {
	c.mu.Lock()
	if c.closed || !c.hidden || c.gen != gen {
		c.mu.Unlock()
		return
	}
	c.timer = nil
	if c.enabled != nil && !c.enabled() {
		c.mu.Unlock()
		return
	}
	cb := c.onExpire
	c.mu.Unlock()

	if cb != nil {
		cb()
	}
}

// createMainWindow 创建主 WebView 窗口并挂接 WindowClosing / WindowRuntimeReady 钩子。
// hidden 为 true 时按防白屏模式先隐藏创建，等 WindowRuntimeReady 或兜底定时器到期再 Show+Focus。
func (rt *trayRuntime) createMainWindow(targetURL string, hidden bool) (windowHandle, func()) {
	if targetURL == "" {
		targetURL = "/"
	}
	if rt.createWinFn != nil {
		return rt.createWinFn(targetURL, hidden)
	}
	if rt.wailsApp == nil {
		return nil, nil
	}
	win := rt.wailsApp.Window.NewWithOptions(application.WebviewWindowOptions{
		Name:   "main",
		Title:  "mytgfs",
		Width:  1120,
		Height: 760,
		URL:    targetURL,
		Hidden: hidden,
	})
	handle := wailsWindow{w: win}
	// 关窗只隐藏，托盘与后台同步继续运行；隐藏后推送只记脏标记不再 Emit，并回收空闲块缓存
	unhookClose := win.RegisterHook(events.Common.WindowClosing, func(e *application.WindowEvent) {
		e.Cancel()
		rt.handleWindowHidden(handle)
	})
	var gate *revealGate
	if hidden {
		gate = newRevealGate(rt.revealFallback, func() {
			rt.winMu.Lock()
			same := rt.win == handle && rt.winVisible.Load()
			rt.winMu.Unlock()
			if same {
				handle.Show()
				handle.Focus()
			}
		})
	}
	// WebView 运行时就绪后才可安全 Emit：此前 Hub 发出的 status 事件没有接收者，
	// 首屏会永久停在挂载前的空状态。就绪时补推一次，让面板重取完整快照。
	win.OnWindowEvent(events.Common.WindowRuntimeReady, func(*application.WindowEvent) {
		if gate != nil {
			gate.Trigger()
		}
		if rt.pushHub != nil {
			rt.pushHub.Publish(push.TopicStatus)
		}
	})
	cleanup := func() {
		if gate != nil {
			gate.Stop()
		}
		if unhookClose != nil {
			unhookClose()
		}
	}
	return handle, cleanup
}

// handleWindowHidden 在主窗口被关闭转入托盘隐藏时更新可见态、回收缓存并按需启动轻量模式定时器。
func (rt *trayRuntime) handleWindowHidden(win windowHandle) {
	rt.winVisible.Store(false)
	if win != nil {
		win.Hide()
	}
	rt.pruneIdleCaches()
	if rt.lightweight != nil && runtime.GOOS != "android" {
		rt.lightweight.OnHidden()
	}
}

// destroyWindowForLightweight 在轻量模式定时器到期时安全销毁 WebView 窗口并向系统归还内存。
func (rt *trayRuntime) destroyWindowForLightweight() {
	rt.winMu.Lock()
	if rt.winVisible.Load() {
		rt.winMu.Unlock()
		return
	}
	win := rt.win
	unhook := rt.winUnhook
	rt.win = nil
	rt.winUnhook = nil
	rt.winMu.Unlock()

	if win != nil {
		// 先卸载 WindowClosing 拦截钩子，确保 Close() 真正销毁窗口而不会被 e.Cancel() 拦下
		if unhook != nil {
			unhook()
		}
		win.Close()
	}
	rt.pruneIdleCaches()
	freeOSMemory()
}

// showWindowAt 显示主窗口（可选跳转目标 URL）；若窗口已被轻量模式销毁则按防白屏模式懒重建。
func (rt *trayRuntime) showWindowAt(targetURL string) {
	if rt.lightweight != nil {
		rt.lightweight.OnShow()
	}
	rt.winMu.Lock()
	wasDestroyed := rt.win == nil
	if wasDestroyed {
		url := targetURL
		if url == "" {
			url = "/"
		}
		rt.win, rt.winUnhook = rt.createMainWindow(url, true)
	}
	win := rt.win
	shouldPush := gateOnShow(&rt.winVisible, &rt.dirtyHidden)
	rt.winMu.Unlock()

	if win != nil && !wasDestroyed {
		if targetURL != "" {
			win.SetURL(targetURL)
		}
		win.Show()
		win.Focus()
	}
	if shouldPush && rt.pushHub != nil {
		rt.pushHub.Publish(push.TopicStatus)
	}
	rt.wakeAllSync()
}
