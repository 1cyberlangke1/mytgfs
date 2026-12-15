//go:build !noweb

package main

// mytgfs web 模式的卷运行时：维护已挂载卷注册表、频道差异同步、
// 配置周期对账与 Telegram 连接接线/断线生命周期。

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"mytgfs/internal/app"
	"mytgfs/internal/config"
	"mytgfs/internal/datadir"
	"mytgfs/internal/fm"
	"mytgfs/internal/index"
	"mytgfs/internal/logging"
	"mytgfs/internal/push"
	"mytgfs/internal/telegramstore"
	"mytgfs/internal/tgclient"
	"mytgfs/internal/trayapp"
)

// webVolume 是一个卷在面板里用到的后端。
type webVolume struct {
	vf    *app.VolumeFS
	mgr   *fm.Manager
	idx   *index.Index
	store *telegramstore.Store
	// proxy 让卷在联网前就能用本地索引：Store 持它，接线后立即走网络
	proxy  *telegramstore.APIProxy
	chatID int64
	// attached 表示该卷已接线；由连接循环与对账在锁内写
	attached bool
	// mu 保护 stop 字段并串行化 AutoSyncWhile 与 Rebuild。
	mu sync.Mutex
	// stop 停掉该卷的自动同步协程并等它退出；删卷时先调它再关索引，
	// 避免同步协程并发使用已关闭的库。未启动同步的卷为 nil。
	stop func()
}

// closeWebVolumes 先停每个卷的队列，再关索引。
func closeWebVolumes(vols []*webVolume) {
	for _, v := range vols {
		if v.vf != nil {
			_ = v.vf.Close()
			continue
		}
		if v.idx != nil {
			_ = v.idx.Close()
		}
	}
}

// webRuntime 封装 `mytgfs web` 模式下的运行时状态与生命周期方法。
type webRuntime struct {
	ctx           context.Context
	cfgPath       string
	appRoot       *app.App
	client        *tgclient.Client
	pushHub       *push.Hub
	reg           *app.VolumeRegistry[*webVolume]
	coverProvider *app.CoverProvider

	vsync context.Context
	vstop context.CancelFunc
	vwg   sync.WaitGroup

	// liveAPI/closeAPI 由连接循环接线：nil 表示还没连上或已经断开
	netMu    sync.Mutex
	liveAPI  telegramstore.API
	closeAPI func()
	// connCode 是给面板看的 TG 连接状态码，本地索引可用不代表已经连上
	connCode string

	// gone 记录已确认不可用的卷：配置删不掉（旧单卷形态）时也不能再挂回来
	goneMu sync.Mutex
	gone   map[string]bool

	// attachMu 串行化接线：对账与连接循环都会补 attach，重复接线会起两份同步
	attachMu sync.Mutex
	// reconcileMu 串行化对账：面板建卷/删卷与周期对账可能同时进来，
	// 并发挂载会把同一个卷挂两次（两份队列抢同一个索引库）
	reconcileMu sync.Mutex
}

// newWebRuntime 构建本地优先的面板运行时，不等待 Telegram 建连。
func newWebRuntime(ctx context.Context, cfg config.Config, cfgPath string, pushHub *push.Hub, client *tgclient.Client) *webRuntime {
	appRoot := app.New(cfg, app.Options{Push: pushHub, ConfigPath: cfgPath})
	reg := app.NewVolumeRegistry[*webVolume]()
	vsync, vstop := context.WithCancel(ctx)

	// 封面服务在装配层创建：挂载循环要在 pts 变化时失效它的缓存
	coverProvider := app.NewCoverProvider(appRoot, func(name string) (*app.VolumeFS, bool) {
		wv, ok := reg.Get(name)
		if !ok || wv.vf == nil {
			return nil, false
		}
		return wv.vf, true
	}, datadir.Path("thumbs"))

	return &webRuntime{
		ctx:           ctx,
		cfgPath:       cfgPath,
		appRoot:       appRoot,
		client:        client,
		pushHub:       pushHub,
		reg:           reg,
		coverProvider: coverProvider,
		vsync:         vsync,
		vstop:         vstop,
		connCode:      "connecting",
		gone:          map[string]bool{},
	}
}

func (rt *webRuntime) connState() string {
	rt.netMu.Lock()
	defer rt.netMu.Unlock()
	return rt.connCode
}

func (rt *webRuntime) setConnCode(code string) {
	rt.netMu.Lock()
	rt.connCode = code
	rt.netMu.Unlock()
}

func (rt *webRuntime) isGone(name string) bool {
	rt.goneMu.Lock()
	defer rt.goneMu.Unlock()
	return rt.gone[name]
}

// attachVolume 给已本地挂载的卷接线，并起差异同步。
//
// 输入：卷名
// 输出：无
// 预期：未联网或已经接过的卷直接返回；proxy.Set 之后 Store 与 downloader 走网络
func (rt *webRuntime) attachVolume(name string) {
	rt.attachMu.Lock()
	defer rt.attachMu.Unlock()
	wv, ok := rt.reg.Get(name)
	if !ok || wv.proxy == nil || wv.attached || rt.isGone(name) {
		return
	}
	rt.netMu.Lock()
	api := rt.liveAPI
	rt.netMu.Unlock()
	if api == nil {
		return
	}
	wv.proxy.Set(api)
	wv.attached = true
	cur := rt.appRoot.Config()
	// 别的端写入/删除后按频道差异自动跟上：面板读的是本地索引，不同步就一直是旧内容
	if !cur.Mount.SyncOn() {
		return
	}
	syncInterval := trayapp.SyncInterval(cur.Mount.SyncSeconds)
	syncOn := trayapp.SyncEnabledFrom(rt.appRoot.Config)
	differ := newChannelDiffer(rt.client.API(), wv.chatID, wv.idx)
	vctx, vcancel := context.WithCancel(rt.vsync)
	done := make(chan struct{})
	wv.mu.Lock()
	wv.stop = func() { vcancel(); <-done }
	wv.mu.Unlock()
	rt.vwg.Go(func() {
		defer close(done)
		trayapp.AutoSyncWhile(vctx, trayapp.StatusNotifier(rt.pushHub), wv.idx, differ, wv.store, syncInterval, &wv.mu, syncOn, func() {
			// pts 推进＝频道有更新：头像缓存失效重建，事件驱动不轮询
			rt.coverProvider.InvalidateVolume(name)
		}, func(err error) {
			// 频道不可用：另起协程摘卷，别在同步协程里等自己退出
			rt.vwg.Go(func() {
				rt.dropGoneVolume(name, err)
			})
		})
	})
}

// mountRuntime 打开一个卷并挂进运行时注册表；已联网则顺手接线。
//
// 输入：卷名；频道 id
// 输出：无
// 预期：启动与面板建卷/attach 共用这一条路径，同步参数挂载时现读
func (rt *webRuntime) mountRuntime(name string, chatID int64) {
	if rt.isGone(name) {
		// 已确认失效的卷不再重挂
		return
	}
	proxy := telegramstore.NewAPIProxy()
	vf, err := rt.appRoot.OpenVolume(rt.vsync, name, proxy)
	if err != nil {
		logging.Warn("tray.volume.open_failed", err, name)
		return
	}
	wv := &webVolume{vf: vf, mgr: vf.Files, idx: vf.Index, store: vf.Store, proxy: proxy, chatID: chatID}
	rt.reg.Put(name, wv)
	rt.attachVolume(name)
}

// reconcile 让运行时卷表与配置文件强制一致：
// 每次都从磁盘现读（外部编辑/CLI 建卷也会被收编），再对齐注册表。
// 建卷/attach/删卷等一切配置变更都以调用它收尾，用户永远不需要重启。
func (rt *webRuntime) reconcile(force bool) {
	rt.reconcileMu.Lock()
	defer rt.reconcileMu.Unlock()
	before := rt.reg.Names()
	cur, err := config.Load(rt.cfgPath)
	if err != nil {
		logging.Warn("log.volume_warn", err)
		return
	}
	rt.appRoot.SetConfig(cur)
	mount, unmount := app.VolumeSync(cur.Volumes, rt.reg.Names())
	for _, v := range mount {
		rt.mountRuntime(v.Name, v.ChatID)
	}
	for _, name := range unmount {
		wv, ok := rt.reg.Get(name)
		if !ok {
			continue
		}
		wv.mu.Lock()
		stop := wv.stop
		wv.stop = nil
		wv.mu.Unlock()
		if stop != nil {
			stop() // 先停自动同步，避免并发使用已关闭的索引
		}
		_ = wv.vf.Close() // 关队列与索引
		rt.reg.Delete(name)
	}
	// 卷集合没变就不推：周期对账每 15 秒一次，无条件推等于定时全量刷新
	if !force && slices.Equal(before, rt.reg.Names()) {
		return
	}
	// 全部对齐完再推：面板一次刷新就能看到最终卷列表
	rt.pushHub.Publish(push.TopicStatus)
}

// dropGoneVolume 把频道已失效的卷从配置与运行时摘掉。
//
// 输入：卷名；触发错误
// 输出：无
// 预期：只处理一次；配置删不掉（旧单卷形态）时只在本进程内隐藏
func (rt *webRuntime) dropGoneVolume(name string, cause error) {
	rt.goneMu.Lock()
	if rt.gone[name] {
		rt.goneMu.Unlock()
		return
	}
	rt.gone[name] = true
	rt.goneMu.Unlock()
	logging.Warn("log.volume_gone", cause, name)
	if merr := rt.appRoot.MutateConfig(func(path string) error {
		rerr := config.RemoveVolume(path, name)
		if errors.Is(rerr, config.ErrVolumeNotFound) {
			return nil
		}
		return rerr
	}); merr != nil {
		logging.Warn("log.volume_gone_config", merr, name)
	}
	// 配置里已没有这个卷：对账会停同步、关索引并从注册表摘除
	rt.reconcile(true)
}

// startReconcileLoop 定期从配置文件对账：CLI 建卷、手编 config.toml 的外部改动自动被收编。
// 只有卷集合真的变了才推状态，否则等于每 15 秒给前端一次全量刷新。
func (rt *webRuntime) startReconcileLoop(syncSeconds int) {
	go func() {
		interval := trayapp.SyncInterval(syncSeconds)
		if interval <= 0 {
			interval = trayapp.SyncInterval(0)
		}
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-rt.ctx.Done():
				return
			case <-ticker.C:
				rt.reconcile(false)
			}
		}
	}()
}

// runClientLoop 维持 Telegram 连接并在就绪后给已挂载卷接线。
func (rt *webRuntime) runClientLoop(downloadConns int) error {
	return rt.client.Run(rt.ctx, func(ctx context.Context) error {
		api, closePool, perr := rt.client.PooledAPI(downloadConns)
		if perr != nil {
			return perr
		}
		rt.netMu.Lock()
		rt.liveAPI = api
		rt.closeAPI = closePool
		rt.connCode = "online"
		rt.netMu.Unlock()
		// 接线本地已挂载的卷；之后新增/删除的卷由对账与面板操作收编
		for _, name := range rt.reg.Names() {
			rt.attachVolume(name)
		}
		rt.pushHub.Publish(push.TopicStatus)
		<-ctx.Done()
		return nil
	})
}

// disconnect 先断线再停同步，避免在飞请求继续打失效的客户端。
func (rt *webRuntime) disconnect() {
	rt.netMu.Lock()
	rt.liveAPI = nil
	pool := rt.closeAPI
	rt.closeAPI = nil
	rt.connCode = "reconnecting"
	rt.netMu.Unlock()
	for _, wv := range rt.reg.Snapshot() {
		if wv.proxy != nil {
			wv.proxy.Set(nil)
		}
	}
	if pool != nil {
		pool()
	}
	for _, wv := range rt.reg.Snapshot() {
		wv.mu.Lock()
		stop := wv.stop
		wv.stop = nil
		wv.mu.Unlock()
		if stop != nil {
			stop()
		}
	}
}

func (rt *webRuntime) stopSync() {
	rt.vstop()
	rt.vwg.Wait()
}

func (rt *webRuntime) closeVolumes() {
	closeWebVolumes(rt.reg.Snapshot())
}
