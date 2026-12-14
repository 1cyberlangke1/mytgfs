package trayapp

// trayRuntime 是托盘进程的运行期状态：窗口、推送、客户端与卷账本的唯一持有者。
//
// 初始化集中在 newTrayRuntime，清理走 run 收尾与各方法；
// 卷对账与连接循环在 reconcile.go，菜单与悬浮提示在 traymenu.go。

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gotd/td/tg"
	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"

	"mytgfs/internal/app"
	"mytgfs/internal/brand"
	"mytgfs/internal/config"
	"mytgfs/internal/datadir"
	"mytgfs/internal/fm"
	"mytgfs/internal/i18n"
	"mytgfs/internal/index"
	"mytgfs/internal/logging"
	"mytgfs/internal/notify"
	"mytgfs/internal/push"
	"mytgfs/internal/sessionstore"
	tgsync "mytgfs/internal/sync"
	"mytgfs/internal/telegramstore"
	"mytgfs/internal/tgclient"
	"mytgfs/internal/uploadcache"
	"mytgfs/internal/vfs"
)

// trayRuntime 持有 Run 拆分后的全部运行期状态。
//
// 输入：由 newTrayRuntime 按启动参数构造
// 输出：无（结构体）
// 预期：所有字段只在 trayapp 包内使用，不导出
type trayRuntime struct {
	opts    Options
	cfg     config.Config
	cfgPath string
	apiHash string

	rootCtx    context.Context
	rootCancel context.CancelFunc

	mu      sync.Mutex
	cancels map[string]context.CancelFunc
	wg      sync.WaitGroup

	hmu   sync.RWMutex
	inner http.Handler

	win         *application.WebviewWindow
	winVisible  atomic.Bool
	dirtyHidden atomic.Bool
	wailsApp    *application.App
	sysTray     *application.SystemTray

	ready atomic.Bool

	statusItem *application.MenuItem
	trayMenu   *application.Menu

	reg *app.VolumeRegistry[*trayVolume]

	syncOn func() bool

	stateMu  sync.Mutex
	connKey  string
	connText string

	authLost atomic.Bool

	pushHub       *push.Hub
	notifyHub     *notify.Hub
	appRoot       *app.App
	coverProvider *app.CoverProvider
	client        *tgclient.Client

	lastMountErr atomic.Pointer[error]

	networkReady atomic.Bool
	attachMu     sync.Mutex

	goneMu sync.Mutex
	gone   map[string]bool

	sharedPoolMu sync.Mutex
	sharedAPI    *tg.Client
	sharedClose  func()

	reconcileMu   sync.Mutex
	lastCfgSig    fileSig
	lastCfgLoaded bool

	tipMu     sync.Mutex
	usage     []string
	usageAt   time.Time
	upSamples map[int64]tipSample

	xferMu        sync.Mutex
	prevUploads   map[int64]string
	prevDownloads map[string]string

	// onIdlePrune 是空闲块缓存回收的扩展钩子（窗口隐藏、Android 退后台、空闲态触发）。
	onIdlePrune func()
}

// trayVolume 是一个已挂载卷的运行时句柄，供状态展示与手动同步使用。
type trayVolume struct {
	vf     *app.VolumeFS
	name   string
	idx    *index.Index
	fsys   *vfs.FileSystem
	fmgr   *fm.Manager
	store  *telegramstore.Store
	differ tgsync.ChannelDiffer
	// proxy 让卷在联网前就能用本地索引：Store 持它，attach 时再接线
	proxy  *telegramstore.APIProxy
	chatID int64
	// attached 表示该卷已接线并起过同步协程；由连接循环置位，面板只读
	attached atomic.Bool
	// syncWG 等 attach 起的同步协程退出；清理协程统一等它
	syncWG sync.WaitGroup
	// ctx 是该卷的生命周期上下文，接线时传给同步协程
	ctx context.Context
	// wake 用于窗口重新显示或本端写入时立即复位退避并唤醒同步协程
	wake chan struct{}
	mu   sync.Mutex // 自动同步与手动同步互斥
	// cancel 停掉该卷的同步协程；done 在清理协程关完索引与连接池后关闭。
	// 删卷时先摘列表再 cancel 并等 done，之后才能安全删除索引文件
	//（Windows 下打开中的 SQLite 文件删除会失败）。
	cancel context.CancelFunc
	done   chan struct{}
}

// newTrayRuntime 创建托盘运行期状态并完成窗口、推送、客户端的初始化。
//
// 输入：opts 启动参数；cfg 已加载配置；cfgPath 配置文件路径；key 会话加密密钥
// 输出：*trayRuntime，字段已接线齐全（volumes 尚未挂载，由 run 对账）
// 预期：只构造对象不启协程；协程统一在 run 中启动，退出路径单一
func newTrayRuntime(opts Options, cfg config.Config, cfgPath string, key []byte) *trayRuntime {
	rt := &trayRuntime{
		opts: opts, cfg: cfg, cfgPath: cfgPath, apiHash: cfg.APIHash(),
		cancels:       map[string]context.CancelFunc{},
		gone:          map[string]bool{},
		upSamples:     map[int64]tipSample{},
		prevUploads:   map[int64]string{},
		prevDownloads: map[string]string{},
		onIdlePrune:   defaultIdlePrune,
	}
	rt.rootCtx, rt.rootCancel = context.WithCancel(context.Background())

	// 桌面壳（Wails）：窗口 + 托盘，不监听端口、不打开浏览器
	rt.inner = http.Handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<!doctype html><meta charset=utf-8><body style=\"font:14px system-ui;padding:24px\">mytgfs</body>"))
	}))
	// winVisible/dirtyHidden 是隐藏窗口的推送门控：窗口隐藏时不再 Emit，
	// 只记脏标记，重新显示时补推一次（避免后台 WebView2 不断 eval 堆积）
	rt.winVisible.Store(true) // 窗口选项未设 Hidden，初始即显示

	// 单实例锁：第二个实例启动时唤起已有窗口后自行退出；CLI 子命令不经过这里
	var single *application.SingleInstanceOptions
	if opts.SingleInstance {
		single = &application.SingleInstanceOptions{
			UniqueID: "com.mytgfs.tray",
			OnSecondInstanceLaunch: func(application.SecondInstanceData) {
				rt.showWindow()
			},
		}
	}
	notifySender, notifySvc := notify.NewPlatform()
	var extraServices []application.Service
	if notifySvc != nil {
		extraServices = append(extraServices, *notifySvc)
	}
	wailsOpts := shellOptions(rt.assetsHandler(), extraServices...)
	wailsOpts.SingleInstance = single
	wailsOpts.Windows = application.WindowsOptions{AdditionalBrowserArgs: mergeWindowsBrowserArgs(e2eBrowserArgs())}
	rt.wailsApp = application.New(wailsOpts)
	rt.win = rt.wailsApp.Window.NewWithOptions(application.WebviewWindowOptions{
		Name:   "main",
		Title:  "mytgfs",
		Width:  1120,
		Height: 760,
		URL:    "/",
	})
	// 关窗只隐藏，托盘与后台同步继续运行；隐藏后推送只记脏标记不再 Emit，并回收空闲块缓存
	rt.win.RegisterHook(events.Common.WindowClosing, func(e *application.WindowEvent) {
		e.Cancel()
		rt.winVisible.Store(false)
		rt.win.Hide()
		rt.pruneIdleCaches()
	})
	// WebView 运行时就绪后才可安全 Emit：此前 Hub 发出的 status 事件没有接收者，
	// 首屏会永久停在挂载前的空状态。就绪时补推一次，让面板重取完整快照。
	rt.win.OnWindowEvent(events.Common.WindowRuntimeReady, func(*application.WindowEvent) {
		rt.pushHub.Publish(push.TopicStatus)
	})
	// Android 生命周期同步：退后台停每 400ms 跨 JNI 推送并回收缓存，回前台走 gateOnShow 补推一次并唤醒同步
	rt.wailsApp.Event.OnApplicationEvent(events.Android.ActivityPaused, func(*application.ApplicationEvent) {
		rt.onEnterBackground()
	})
	rt.wailsApp.Event.OnApplicationEvent(events.Android.ActivityStopped, func(*application.ApplicationEvent) {
		rt.onEnterBackground()
	})
	rt.wailsApp.Event.OnApplicationEvent(events.Android.ActivityResumed, func(*application.ApplicationEvent) {
		rt.onEnterForeground()
	})
	rt.wailsApp.Event.OnApplicationEvent(events.Android.ApplicationLowMemory, func(*application.ApplicationEvent) {
		rt.pruneIdleCaches()
	})

	// 调试用：设置 MYTGFS_DEBUG_SHOW=1 时启动直接显示主窗口
	if os.Getenv("MYTGFS_DEBUG_SHOW") != "" {
		rt.wg.Go(rt.scheduleDebugShow)
	}

	if runtime.GOOS != "android" {
		rt.sysTray = rt.wailsApp.SystemTray.New()
		if runtime.GOOS == "windows" {
			rt.sysTray.SetIcon(brand.ICO)
		} else {
			rt.sysTray.SetIcon(brand.PNG256)
		}
	}

	rt.reg = app.NewVolumeRegistry[*trayVolume]()
	rt.connKey = "tray.state.starting"
	rt.connText = i18n.T(rt.connKey)

	// pushHub 是面板推送的唯一入口：配置/状态变更立刻推给 WebView
	rt.pushHub = push.NewHub(rt.rootCtx)

	// 装配根复用：开卷与写频道头像都走同一套配置/会话
	rt.appRoot = app.New(cfg, app.Options{Push: rt.pushHub, ConfigPath: cfgPath})

	// 自动同步开关：优先读内存 appRoot.Config()，避免每 15 秒重复读盘
	rt.syncOn = SyncEnabledFrom(rt.appRoot.Config)

	// 传输通知调度器：两个开关均默认关闭，关闭状态下严格 0 次底层调用
	rt.notifyHub = notify.NewHub(notify.Options{
		Sender:                  notifySender,
		TransferCompleteEnabled: func() bool { return rt.appRoot.Config().TransferCompleteNotify() },
		ProgressEnabled:         func() bool { return rt.appRoot.Config().AndroidProgressNotify() },
	})

	// 封面服务在装配层创建：挂载循环要在频道资料变化时失效它的缓存
	rt.coverProvider = app.NewCoverProvider(rt.appRoot, func(name string) (*app.VolumeFS, bool) {
		v, ok := rt.reg.Get(name)
		if !ok || v.vf == nil {
			return nil, false
		}
		return v.vf, true
	}, datadir.Path("thumbs"))

	rt.client = tgclient.New(cfg.Telegram.APIID, rt.apiHash,
		&sessionstore.Encrypted{Path: app.DefaultSessionPath, Key: key},
		tgclient.Options{
			// 首次运行（手机、全新安装）只有 token 文件没有会话：
			// 让 Run 自己登录，否则拿到的 auth key 未登记，所有 RPC 都是 401
			BotToken: cfg.BotToken(),
			OnConnState: func(s tgclient.ConnState) {
				switch s {
				case tgclient.ConnReady:
					rt.setState("tray.state.connected")
				case tgclient.ConnConnecting:
					rt.setState("tray.state.connecting")
				default:
					rt.setState("tray.state.reconnecting")
				}
			},
			OnAuthLost: func(_ context.Context, err error) error {
				// 会话被吊销只能重新登录；停止 Run，别让连接循环空转
				rt.authLost.Store(true)
				rt.setState("tray.state.auth_lost")
				logging.Warn("log.session_invalid", err)
				return err
			},
		})

	// 断点断片超过一天就清：Telegram 服务端临时区约一天过期，续不上的断点只会堆积
	uploadcache.Sweep(datadir.Path("uploads"), 24*time.Hour)
	return rt
}

// onEnterBackground 在 Android 退后台时停掉跨 JNI 推送并回收空闲块缓存。
func (rt *trayRuntime) onEnterBackground() {
	rt.winVisible.Store(false)
	rt.pruneIdleCaches()
}

// onEnterForeground 在 Android 回前台时恢复推送（有积压则补推一次）并唤醒同步循环。
func (rt *trayRuntime) onEnterForeground() {
	if gateOnShow(&rt.winVisible, &rt.dirtyHidden) && rt.pushHub != nil {
		rt.pushHub.Publish(push.TopicStatus)
	}
	rt.wakeAllSync()
}

// pruneIdleCaches 在窗口隐藏、Android 退后台或空闲态触发各卷空闲块缓存回收。
func (rt *trayRuntime) pruneIdleCaches() {
	if rt.reg != nil {
		for _, tv := range rt.reg.Snapshot() {
			if tv.fsys != nil {
				pruneFSIdleCache(tv.fsys)
			}
		}
	}
	if rt.onIdlePrune != nil {
		rt.onIdlePrune()
	} else {
		defaultIdlePrune()
	}
}

// wakeAllSync 通知所有已挂载卷的自动同步协程立即复位退避并拉取一次差异。
func (rt *trayRuntime) wakeAllSync() {
	if rt.reg == nil {
		return
	}
	for _, tv := range rt.reg.Snapshot() {
		if tv.wake == nil {
			continue
		}
		select {
		case tv.wake <- struct{}{}:
		default:
		}
	}
}

// syncTransferNotifications 对比活跃传输快照并驱动通知调度器（默认关闭时 0 次底层调用）。
func (rt *trayRuntime) syncTransferNotifications() {
	if rt.notifyHub == nil || rt.reg == nil {
		return
	}
	curCfg := rt.appRoot.Config()
	completeOn := curCfg.TransferCompleteNotify()
	progressOn := curCfg.AndroidProgressNotify()
	if !completeOn && !progressOn {
		rt.notifyHub.UpdateProgress(0, "", "", 0)
		return
	}

	curUploads := make(map[int64]string)
	curDownloads := make(map[string]string)
	var totalDone, totalSize int64
	activeCount := 0

	for _, tv := range rt.reg.Snapshot() {
		if tv.fsys == nil {
			continue
		}
		for _, tr := range tv.fsys.Transfers() {
			if tr.Kind == vfs.TransferStream {
				continue
			}
			key := tv.name + ":" + tr.Path
			curDownloads[key] = tr.Path
			activeCount++
			if tr.Total > 0 {
				totalDone += tr.Done
				totalSize += tr.Total
			}
		}
		if q := tv.fsys.Queue(); q != nil {
			for _, it := range q.ActiveUploads() {
				curUploads[it.ID] = it.Name
				activeCount++
				if it.Size > 0 {
					totalDone += it.Done
					totalSize += it.Size
				}
			}
		}
	}

	var finishedUploads, finishedDownloads []string
	rt.xferMu.Lock()
	for id, name := range rt.prevUploads {
		if _, still := curUploads[id]; !still {
			finishedUploads = append(finishedUploads, name)
		}
	}
	for key, name := range rt.prevDownloads {
		if _, still := curDownloads[key]; !still {
			finishedDownloads = append(finishedDownloads, name)
		}
	}
	rt.prevUploads = curUploads
	rt.prevDownloads = curDownloads
	rt.xferMu.Unlock()

	if completeOn {
		for _, name := range finishedUploads {
			rt.notifyHub.NotifyUploadComplete(name)
		}
		for _, name := range finishedDownloads {
			rt.notifyHub.NotifyDownloadComplete(name)
		}
	}

	if activeCount == 0 {
		rt.notifyHub.UpdateProgress(0, "", "", 0)
		return
	}
	pct := 0
	if totalSize > 0 {
		pct = int((totalDone * 100) / totalSize)
	}
	body := fmt.Sprintf("进行中 %d 项 · %d%%", activeCount, pct)
	rt.notifyHub.UpdateProgress(activeCount, "mytgfs 传输中", body, pct)
}

// assetsHandler 返回面板路由的唯一出口。
//
// 输入：无
// 输出：http.Handler
// 预期：静态资源与安卓桥共用同一份可热替换的 handler
func (rt *trayRuntime) assetsHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rt.hmu.RLock()
		h := rt.inner
		rt.hmu.RUnlock()
		h.ServeHTTP(w, r)
	})
}

// setHandler 热替换面板 handler。
//
// 输入：h 新 handler
// 输出：无
// 预期：替换后后续请求走新 handler，不重启窗口
func (rt *trayRuntime) setHandler(h http.Handler) {
	rt.hmu.Lock()
	rt.inner = h
	rt.hmu.Unlock()
}

// scheduleDebugShow 调试模式下延迟显示主窗口。
//
// 输入：无（rt.rootCtx 取消时放弃）
// 输出：无
// 预期：等待可被退出打断，进程退出时不等满 3 秒
func (rt *trayRuntime) scheduleDebugShow() {
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	select {
	case <-timer.C:
		rt.showWindow()
	case <-rt.rootCtx.Done():
	}
}

// uiUpdate 在 Wails 主循环上执行 UI 更新。
//
// 输入：fn 更新闭包
// 输出：无
// 预期：ready 之前（主循环未起）直接跳过，避免 InvokeSync 阻塞
func (rt *trayRuntime) uiUpdate(fn func()) {
	if !rt.ready.Load() {
		return
	}
	application.InvokeSync(fn)
}

// showWindow 显示主窗口并在隐藏期有积压时补推状态，同时复位同步退避。
//
// 输入：无
// 输出：无
// 预期：所有唤起主窗口的入口统一走这里
func (rt *trayRuntime) showWindow() {
	rt.win.Show()
	rt.win.Focus()
	if gateOnShow(&rt.winVisible, &rt.dirtyHidden) {
		rt.pushHub.Publish(push.TopicStatus)
	}
	rt.wakeAllSync()
}

// rt.connKey 是状态对应的语言包键，state_code 由它映射；rt.connText 只用于展示
func (rt *trayRuntime) setState(key string) {
	text := i18n.T(key)
	rt.stateMu.Lock()
	rt.connKey, rt.connText = key, text
	rt.stateMu.Unlock()
	if rt.sysTray == nil {
		return
	}
	rt.uiUpdate(func() {
		// 状态行更新：改 label 后对同一个 menu 调 SetMenu（Wails 官方 mutate 模式），
		// 不新建菜单、不调用 rebuildMenu，避免打断右键弹菜单。
		if rt.statusItem != nil {
			rt.statusItem.SetLabel(text)
		}
		if rt.trayMenu != nil {
			rt.sysTray.SetMenu(rt.trayMenu)
		}
		rt.sysTray.SetTooltip("mytgfs · " + text)
	})
}
func (rt *trayRuntime) setLastMountErr(err error) {
	if err == nil {
		rt.lastMountErr.Store(nil)
		return
	}
	rt.lastMountErr.Store(&err)
}

func (rt *trayRuntime) getLastMountErr() error {
	p := rt.lastMountErr.Load()
	if p == nil {
		return nil
	}
	return *p
}

func (rt *trayRuntime) unmountAll() {
	rt.mu.Lock()
	cs := rt.cancels
	rt.cancels = map[string]context.CancelFunc{}
	rt.mu.Unlock()
	for _, c := range cs {
		c()
	}
}

// run 启动连接循环、菜单与周期任务并阻塞到 Wails 主循环退出。
//
// 输入：无
// 输出：Wails 主循环错误；正常退出返回 nil
// 预期：退出时先停卷协程再等在跑协程收尾，5 秒未收尾直接返回
func (rt *trayRuntime) run() error {
	defer rt.notifyHub.Close()
	defer rt.pushHub.Close()
	defer rt.closeSharedPool()

	// 连接循环：断网由 gotd 内部无限重连；Run 只在永久错误或 ctx 取消时返回
	rt.wg.Go(rt.runClientLoop)

	if rt.sysTray != nil {
		rt.sysTray.SetMenu(rt.buildMenu(rt.readVolumeUsages()))
		rt.sysTray.OnClick(func() {
			rt.showWindow()
		})
	}

	if runtime.GOOS != "android" {
		// 定期从配置文件对账：CLI 建卷、手编 config.toml 的外部改动自动被收编
		rt.wg.Go(rt.startPeriodicReconcile)

		// 托盘悬浮提示：自适应采样循环
		rt.wg.Go(rt.startTooltipLoop)
	}

	// 主循环起来之后才能安全操作窗口与托盘对象
	rt.wailsApp.Event.OnApplicationEvent(events.Common.ApplicationStarted, func(*application.ApplicationEvent) {
		rt.ready.Store(true)
		if rt.sysTray != nil {
			tip, _ := rt.tooltipText()
			rt.sysTray.SetTooltip(tip)
		}
	})

	// 先把配置里的卷按本地索引挂起来：面板首帧就有数据，不等 Telegram 建连
	rt.wg.Go(func() { rt.reconcileVolumes() })

	// 面板路由直接挂到 webview：不监听端口、不开浏览器
	rt.setHandler(rt.buildPanel())

	// 桌面传输通道：Hub 统一扇出，这里把主题翻成 Wails 原生事件名并同步通知状态
	unsubscribe := rt.pushHub.Subscribe(func(topic string) {
		rt.syncTransferNotifications()
		if topic == push.TopicProgress || topic == push.TopicConfig {
			rt.wakeAllSync()
		}
		// 窗口隐藏或 Android 退后台时不 Emit（只记脏标记），避免不断 eval / 跨 JNI 推送；
		// 重新显示或回前台时由 gateOnShow 补推一次状态即可对齐
		if gateEmit(&rt.winVisible, &rt.dirtyHidden) {
			rt.wailsApp.Event.Emit(push.DesktopEvent(topic))
		}
	})
	defer unsubscribe()

	defer func() {
		rt.ready.Store(false)
		rt.unmountAll()
		rt.rootCancel()
		done := make(chan struct{})
		go func() {
			rt.wg.Wait()
			close(done)
		}()
		timer := time.NewTimer(5 * time.Second)
		defer timer.Stop()
		select {
		case <-done:
		case <-timer.C:
		}
	}()
	return rt.wailsApp.Run()
}
