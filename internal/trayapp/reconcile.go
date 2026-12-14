package trayapp

// 卷与客户端协调：配置热重载对账、卷挂载/接线、连接重试循环。

import (
	"context"
	"errors"
	"time"

	"github.com/gotd/td/tg"

	"mytgfs/internal/app"
	"mytgfs/internal/config"
	"mytgfs/internal/index"
	"mytgfs/internal/logging"
	"mytgfs/internal/push"
	tgsync "mytgfs/internal/sync"
	"mytgfs/internal/telegramstore"
	"mytgfs/internal/tgclient"
)

// rt.gone 记录已确认不可用的卷：配置删不掉（旧单卷形态）时也不能再挂回来
// isGone 判断卷是否已确认失效。
func (rt *trayRuntime) isGone(name string) bool {
	rt.goneMu.Lock()
	defer rt.goneMu.Unlock()
	return rt.gone[name]
}

// dropGoneVolume 把频道已失效的卷从配置与运行时摘掉。
//
// 输入：卷名；触发错误
// 输出：无
// 预期：只处理一次；旧单卷形态没有 [[volumes]] 段，只在本进程内隐藏
func (rt *trayRuntime) dropGoneVolume(name string, cause error) {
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
	// 摘运行时：cancel 后由生命周期协程关索引并从账本摘除
	if tv, ok := rt.reg.Get(name); ok {
		tv.cancel()
		<-tv.done
	}
	rt.pushHub.Publish(push.TopicStatus)
	rt.rebuildMenu()
}

// mountLocal 只依赖本地索引把卷挂起来。
//
// 输入：卷名；配置里的频道 id
// 输出：true 表示本地挂载成功
// 预期：索引、队列、目录立即可用；不建 differ、不起同步，
// 真正读写频道内容前的网络部分由 attach 补上
func (rt *trayRuntime) mountLocal(name string, channelID int64) bool {
	proxy := telegramstore.NewAPIProxy()
	vctx, vcancel := context.WithCancel(rt.rootCtx)
	// 索引、存储、文件系统语义与文件管理统一由装配根给出
	vf, oerr := rt.appRoot.OpenVolume(vctx, name, proxy)
	if oerr != nil {
		rt.setLastMountErr(oerr)
		logging.Warn("log.index_open_failed", oerr)
		vcancel()
		rt.pushHub.Publish(push.TopicStatus)
		return false
	}
	tv := &trayVolume{
		vf: vf, name: name, idx: vf.Index, fsys: vf.FS, fmgr: vf.Files,
		store: vf.Store, proxy: proxy, chatID: channelID,
		ctx: vctx, wake: make(chan struct{}, 1), cancel: vcancel, done: make(chan struct{}),
	}

	rt.reg.Put(name, tv)
	// 卷已就绪：推一条 status，面板连上后立即拿到真实卷列表，无需定时重试
	rt.pushHub.Publish(push.TopicStatus)
	rt.rebuildMenu()

	rt.mu.Lock()
	rt.cancels[name] = vcancel
	rt.mu.Unlock()

	// 卷常驻到退出或被删卷：vctx 取消后清理资源并把自己从账本摘除
	rt.wg.Go(func() {
		<-vctx.Done()
		// attach 起的同步协程可能还在跑，先等它们放手再关索引
		tv.syncWG.Wait()
		_ = vf.Close()
		rt.reg.Delete(name)
		rt.mu.Lock()
		delete(rt.cancels, name)
		rt.mu.Unlock()
		close(tv.done)
		rt.rebuildMenu()
	})
	return true
}

// 全进程共享一个 MTProto 连接池：惰性创建（首卷接线时），
// 各卷复用同一份 API，单卷卸载不关闭，进程退出时统一关
func (rt *trayRuntime) getSharedAPI() (*tg.Client, error) {
	rt.sharedPoolMu.Lock()
	defer rt.sharedPoolMu.Unlock()
	if rt.sharedAPI != nil {
		return rt.sharedAPI, nil
	}
	api, closePool, perr := rt.client.PooledAPI(rt.appRoot.Config().Mount.DownloadConnections())
	if perr != nil {
		return nil, perr
	}
	rt.sharedAPI, rt.sharedClose = api, closePool
	return api, nil
}
func (rt *trayRuntime) closeSharedPool() {
	rt.sharedPoolMu.Lock()
	defer rt.sharedPoolMu.Unlock()
	if rt.sharedClose != nil {
		rt.sharedClose()
		rt.sharedClose = nil
		rt.sharedAPI = nil
	}
}

// newChannelDiffer 构造频道增量差异拉取器，并注入基于卷索引的 access_hash 本地缓存。
func newChannelDiffer(api tgsync.ChannelDiffAPI, chatID int64, idx *index.Index) *tgsync.TelegramChannelDiffer {
	return &tgsync.TelegramChannelDiffer{
		API:       api,
		ChannelID: chatID,
		Cache:     app.NewChannelCache(idx),
	}
}

// attach 把已本地挂载的卷接到真实客户端，并起自动同步。
//
// 输入：tv 已挂载的卷
// 输出：true 表示接线成功
// 预期：proxy.Set 之后 Store 与 downloader 立即走网络；
// 连接池全卷共享，删卷不关池，进程退出时统一关闭
func (rt *trayRuntime) attach(tv *trayVolume) bool {
	rt.attachMu.Lock()
	defer rt.attachMu.Unlock()
	if tv.attached.Load() {
		return true
	}
	api, perr := rt.getSharedAPI()
	if perr != nil {
		rt.setLastMountErr(perr)
		logging.Warn("tray.volume.open_failed", perr, tv.name)
		rt.pushHub.Publish(push.TopicStatus)
		return false
	}
	tv.proxy.Set(api)
	tv.mu.Lock()
	tv.differ = newChannelDiffer(rt.client.API(), tv.chatID, tv.idx)
	tv.mu.Unlock()

	// 负数表示默认关闭；协程仍然常驻，托盘菜单打开后下一轮即可同步
	// 挂载时现读配置：设置里改过间隔的新卷立即用新值
	interval := SyncInterval(rt.appRoot.Config().Mount.SyncSeconds)
	if interval <= 0 {
		interval = SyncInterval(0)
	}
	tv.syncWG.Go(func() {
		AutoSyncWithOptions(tv.ctx, StatusNotifier(rt.pushHub), tv.idx, tv.differ, tv.store, interval, &tv.mu, rt.syncOn, func() {
			// 频道资料变化或 TooLong：头像缓存失效重建，事件驱动不轮询
			rt.coverProvider.InvalidateVolume(tv.name)
		}, func(err error) {
			// 频道不可用：不能在这里直接卸载（会等自己退出），另起协程收尾
			rt.wg.Go(func() { rt.dropGoneVolume(tv.name, err) })
		}, AutoSyncOptions{
			IsHidden: func() bool { return !rt.winVisible.Load() },
			Wake:     tv.wake,
		})
	})
	tv.attached.Store(true)
	// 接线完成：标题/封面现在才读得到，推一次让面板补齐
	rt.pushHub.Publish(push.TopicStatus)
	return true
}

// mountOne 把一个卷接进托盘：本地索引先起，已联网则顺手接线。
//
// 输入：卷名；频道 id
// 输出：true 表示本地挂载成功；联网后接线失败仍算成功，交给重试循环补齐
// 预期：建卷/attach/周期对账都走这一条路径
func (rt *trayRuntime) mountOne(name string, channelID int64) bool {
	if rt.isGone(name) {
		// 已确认失效的卷不再重挂：配置可能删不掉（旧单卷形态）
		return true
	}
	tv, ok := rt.reg.Get(name)
	if !ok {
		if !rt.mountLocal(name, channelID) {
			return false
		}
		tv, ok = rt.reg.Get(name)
		if !ok {
			return false
		}
	}
	if !rt.networkReady.Load() || tv.attached.Load() {
		return true
	}
	return rt.attach(tv)
}

// isMounted 判断卷是否已经在托盘里。
func (rt *trayRuntime) isMounted(name string) bool {
	_, ok := rt.reg.Get(name)
	return ok
}

// reconcileVolumes 让运行时卷表对齐到**配置文件**（不是内存快照）：
// 配置里启用而未挂载的 → mountOne 挂载；挂载了而配置里没有/停用的 → 停掉。
// 建卷/attach/删卷等一切配置变更都以调用它收尾；周期对账也让
// CLI 建卷、手编 config.toml 等外部改动自动被收编，不需要重启
// allMounted 判断配置里所有启用的卷是否都已挂载。
func (rt *trayRuntime) allMounted() bool {
	cur := rt.appRoot.Config()
	if len(cur.Volumes) == 0 {
		return rt.isMounted(app.DefaultVolumeName) || rt.isGone(app.DefaultVolumeName)
	}
	for _, v := range cur.Volumes {
		if v.Enabled && !rt.isMounted(v.Name) && !rt.isGone(v.Name) {
			return false
		}
	}
	return true
}

// 并发 mountOne 会把同一个卷挂两次（两份队列抢同一个索引库）
// rt.lastCfgSig/rt.lastCfgLoaded 记录上次成功加载配置时的文件指纹（只在 rt.reconcileMu 内读写）；
func (rt *trayRuntime) reconcileCore(force bool) {
	rt.reconcileMu.Lock()
	defer rt.reconcileMu.Unlock()
	sig, sigErr := statFileSig(rt.cfgPath)
	if !force && shouldSkipTimedReconcile(rt.lastCfgLoaded, sigErr == nil, rt.lastCfgSig, sig, rt.allMounted()) {
		return
	}
	rt.setLastMountErr(nil)
	cur, err := config.Load(rt.cfgPath)
	if err != nil {
		logging.Warn("log.volume_warn", err)
		return
	}
	// 加载后再取一次指纹并落账：记录的应是刚加载到的那份文件状态
	if after, aerr := statFileSig(rt.cfgPath); aerr == nil {
		sig = after
	}
	rt.appRoot.SetConfig(cur)
	rt.lastCfgSig, rt.lastCfgLoaded = sig, true
	mount, unmount := app.VolumeSync(cur.Volumes, rt.reg.Names())
	changed := false
	for _, v := range mount {
		rt.mountOne(v.Name, v.ChatID)
		if rt.isMounted(v.Name) {
			changed = true
		}
	}
	for _, name := range unmount {
		tv, ok := rt.reg.Get(name)
		if !ok {
			continue
		}
		tv.cancel() // 生命周期协程负责关索引、摘注册表、close(done)
		<-tv.done
		changed = true
	}
	// 旧单卷形态：配置里没有 [[volumes]] 时用 telegram.channel_id 兜底
	if len(cur.Volumes) == 0 && cur.Telegram.ChannelID != 0 && !rt.isMounted(app.DefaultVolumeName) {
		rt.mountOne(app.DefaultVolumeName, cur.Telegram.ChannelID)
		changed = changed || rt.isMounted(app.DefaultVolumeName)
	}
	// 本轮实际发生了挂载或卸载才推状态；定时期空转对账不再每轮空推
	if changed {
		rt.pushHub.Publish(push.TopicStatus)
	}
}

// reconcileVolumes 强制按配置文件对账。
//
// 输入：无
// 输出：无
// 预期：建卷/删卷/挂载等显式配置变更后调用
func (rt *trayRuntime) reconcileVolumes() { rt.reconcileCore(true) }

// reconcileTimed 定时对账；文件未变时跳过。
//
// 输入：无
// 输出：无
// 预期：周期协程调用，不读盘不空推
func (rt *trayRuntime) reconcileTimed() { rt.reconcileCore(false) }

// mountAll 对齐到最新配置（面板建卷/删卷、外部编辑都会被收编）。
func (rt *trayRuntime) mountAll() {
	rt.reconcileVolumes()
}

// allAttached 判断运行时账本里的卷是否都已接线。
//
// 输入：无
// 输出：未联网时恒 true；否则所有已挂载卷都已接线才 true
// 预期：本地挂载成功但接线失败的卷不会被当成「已完成」而停止重试
func (rt *trayRuntime) allAttached() bool {
	if !rt.networkReady.Load() {
		return true
	}
	for _, name := range rt.reg.Names() {
		if tv, ok := rt.reg.Get(name); ok && !tv.attached.Load() {
			return false
		}
	}
	return true
}

// pendingVolumes 返回配置里启用但还没挂上的卷名，供重试日志说明原因。
func (rt *trayRuntime) pendingVolumes() []string {
	cur := rt.appRoot.Config()
	var names []string
	if len(cur.Volumes) == 0 {
		if !rt.isMounted(app.DefaultVolumeName) && !rt.isGone(app.DefaultVolumeName) && cur.Telegram.ChannelID != 0 {
			names = append(names, app.DefaultVolumeName)
		}
		return names
	}
	for _, v := range cur.Volumes {
		if v.Enabled && !rt.isMounted(v.Name) && !rt.isGone(v.Name) {
			names = append(names, v.Name)
		}
	}
	return names
}

// mountUntilAll 反复重试直到全部卷挂载成功或进程退出。
func (rt *trayRuntime) mountUntilAll(ctx context.Context) {
	wait := 2 * time.Second
	for {
		rt.mountAll()
		// 本地已挂载但还没接线的卷：连接已就绪，这里补 attach
		for _, name := range rt.reg.Names() {
			if tv, ok := rt.reg.Get(name); ok && !tv.attached.Load() {
				rt.attach(tv)
			}
		}
		if (rt.allMounted() && rt.allAttached()) || ctx.Err() != nil {
			return
		}
		// 卷名 + 最近一次失败原因：只说「还在重试谁」会丢掉为什么
		cause := rt.getLastMountErr()
		logging.Warn("log.mount_retry", cause, rt.pendingVolumes())
		timer := time.NewTimer(wait)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return
		}
		wait = min(wait*2, 30*time.Second)
	}
}

// runClientLoop 运行客户端连接；连接就绪后补齐本地已挂卷的接线。
//
// 输入：无（生命周期由 rt.rootCtx 控制）
// 输出：无
// 预期：永久错误只更新状态行，不退出托盘进程
func (rt *trayRuntime) runClientLoop() {
	rerr := rt.client.Run(rt.rootCtx, func(ctx context.Context) error {
		// 连接就绪：先置位，再由 mountUntilAll 把本地已挂的卷接线、
		// 并收编对账期间新增的卷
		rt.networkReady.Store(true)
		rt.mountUntilAll(ctx)
		<-ctx.Done()
		return nil
	})
	if rt.rootCtx.Err() != nil {
		return
	}
	if tgclient.IsAuthLost(rerr) {
		rt.authLost.Store(true)
		rt.setState("tray.state.auth_lost")
		logging.Warn("log.auth_lost", rerr)
		return
	}
	// 其它永久错误（app id 无效等）无法自愈，保持托盘可退出
	rt.setState("tray.state.reconnecting")
	logging.Warn("log.conn_closed", rerr)
}

// startPeriodicReconcile 周期性按配置文件对账卷表。
//
// 输入：无（生命周期由 rt.rootCtx 控制）
// 输出：无
// 预期：ticker 只在循环外建一次；文件没变时由指纹判定跳过读盘
func (rt *trayRuntime) startPeriodicReconcile() {
	interval := SyncInterval(rt.appRoot.Config().Mount.SyncSeconds)
	if interval <= 0 {
		interval = SyncInterval(0)
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-rt.rootCtx.Done():
			return
		case <-ticker.C:
			rt.reconcileTimed()
		}
	}
}
