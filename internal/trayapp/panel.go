package trayapp

// 桌面面板 HTTP 路由装配：把运行时状态、卷列表、队列与登录回调接到 web.NewHandler。

import (
	"context"
	"net/http"
	"os"

	"mytgfs/internal/app"
	"mytgfs/internal/authsvc"
	"mytgfs/internal/autostart"
	"mytgfs/internal/channel"
	"mytgfs/internal/config"
	"mytgfs/internal/datadir"
	"mytgfs/internal/fm"
	"mytgfs/internal/i18n"
	"mytgfs/internal/logging"
	"mytgfs/internal/push"
	"mytgfs/internal/queue"
	tgsync "mytgfs/internal/sync"
	"mytgfs/internal/vfs"
	"mytgfs/internal/volume"
	"mytgfs/internal/web"
)

// 面板路由：桌面壳直接挂在 webview 上，不监听端口
// reconcileVolumes 让运行时卷表对齐到配置文件（建卷/attach/删卷共用收尾），
// 定义在 mountOne 之后；面板请求发生时已赋值
func (rt *trayRuntime) buildPanel() http.Handler {
	webOpts := web.Options{
		Auth: authsvc.New(authsvc.Paths{ConfigPath: rt.cfgPath}),
		// 桌面壳里的自启开关与托盘菜单写同一处注册项
		Autostart: autostart.Control{},
		// 下载目录：留空时由面板按 data/downloads 解析
		DownloadsDir: rt.cfg.Downloads.EffectiveDir(),
		Status: func(ctx context.Context) (any, error) {
			rt.stateMu.Lock()
			st := rt.connText
			code := stateCode(rt.connKey)
			rt.stateMu.Unlock()
			vs := rt.reg.Snapshot()
			list := make([]map[string]any, 0, len(vs))
			var xfers []vfs.Transfer
			var queued []queue.Item
			for _, v := range vs {
				if v.vf == nil {
					continue
				}
				snap, err := v.vf.Snapshot(ctx)
				if err != nil {
					list = append(list, map[string]any{"name": v.name, "error": err.Error()})
					continue
				}
				list = append(list, map[string]any{
					"name": snap.Name, "entries": snap.Entries, "used": snap.Used,
				})
				xfers = append(xfers, snap.Transfers...)
				queued = append(queued, snap.Queue...)
			}
			auth := "ok"
			if rt.authLost.Load() {
				auth = "lost"
			}
			return map[string]any{
				"state": st, "state_code": code, "auth": auth, "volumes": list,
				"transfers": xfers, "queue": queued,
			}, nil
		},
		Sync: func(ctx context.Context) (any, error) {
			vs := rt.reg.Snapshot()
			out := make([]map[string]any, 0, len(vs))
			for _, v := range vs {
				v.mu.Lock()
				differ := v.differ
				if differ == nil {
					v.mu.Unlock()
					out = append(out, map[string]any{"name": v.name, "error": i18n.T("tray.state.reconnecting")})
					continue
				}
				res, err := tgsync.SyncChannel(ctx, v.idx, differ, v.store, 100)
				v.mu.Unlock()
				if err != nil {
					out = append(out, map[string]any{"name": v.name, "error": err.Error()})
					continue
				}
				out = append(out, map[string]any{
					"name": v.name, "pulled": res.Pulled, "deleted": res.Deleted, "pts": res.Pts,
				})
			}
			return map[string]any{"results": out}, nil
		},
		// 配置变更唯一入口：写盘与内存副本一步完成
		MutateConfig: rt.appRoot.MutateConfig,
		// 设置保存后立即应用到运行中的卷：并发数、读块、日志级别即时生效
		OnSettingsChanged: func(cur config.Config) {
			for _, tv := range rt.reg.Snapshot() {
				tv.vf.Store.SetParallel(cur.Mount.DownloadConnections())
				tv.vf.Store.SetUploadParallel(cur.Mount.UploadParallelism())
				tv.vf.FS.SetChunk(cur.Mount.ReadChunk())
			}
			logging.SetLevel(cur.Log.Level)
			if rt.lightweight != nil {
				rt.lightweight.OnSettingChanged(cur.LightweightMode())
			}
			rt.pushHub.Publish(push.TopicStatus)
		},
		// 建卷：重名检查、读 bot 用户名、开 user 连接、写配置都在 app 装配根
		CreateVolume: func(ctx context.Context, name, title string) (any, error) {
			res, err := rt.appRoot.CreateVolume(ctx, name, title, "")
			if err != nil {
				return nil, err
			}
			// 建完立即挂载并推送：新卷不出现在面板就是这类前后端脱节
			rt.reconcileVolumes()
			return res, nil
		},
		// 删卷：删频道 → 移出配置 → 清缓存与索引（实现在 app 装配根）
		DeleteVolume: func(ctx context.Context, name string) error {
			res, derr := rt.appRoot.DeleteVolume(ctx, name)
			if derr != nil {
				return derr
			}
			// 运行时对齐配置：停同步、关索引、摘注册表，一次完成（内部会等卸载完再推送）
			rt.reconcileVolumes()
			// 磁盘缓存已由删卷流程清掉，这里只清进程内的头像缓存
			rt.coverProvider.Forget(volume.NormalizeChatID(res.ChannelID))
			return nil
		},
		// 挂载已有频道：只读校验与写配置都在 app 装配根
		AttachVolume: func(ctx context.Context, name string, chatID int64) (any, error) {
			res, err := rt.appRoot.AttachVolume(ctx, name, chatID)
			if err != nil {
				return nil, err
			}
			rt.reconcileVolumes()
			return res, nil
		},
		// 列频道：getDialogs 只有 user 会话能做，复用装配根开临时连接
		Channels: func(ctx context.Context) ([]channel.Item, error) {
			return app.New(rt.cfg, app.Options{}).Channels(ctx)
		},
		// 文件管理：复用打开卷时创建的文件系统后端，不加额外连接
		Files: func(name string) (fm.Files, bool) {
			v, ok := rt.reg.Get(name)
			if !ok || v.fmgr == nil {
				return nil, false
			}
			return v.fmgr, true
		},
		Volumes: func() []string {
			names := make([]string, 0, 4)
			for _, v := range rt.reg.Snapshot() {
				if v.fmgr != nil {
					names = append(names, v.name)
				}
			}
			return names
		},
		// 卷用量：面板卷标签直接显示文件数与占用
		Stats: func(name string) (int64, int64, bool) {
			v, ok := rt.reg.Get(name)
			if !ok || v.idx == nil {
				return 0, 0, false
			}
			st, serr := v.idx.Stats(context.Background())
			if serr != nil {
				return 0, 0, false
			}
			return int64(st.Files), st.Used, true
		},
		// 分片上传的临时文件统一按时间清扫
		TempDir: datadir.Path("tmp"),
		// 事件推送：面板保存配置/文件变化后，托盘立刻同步
		Push: rt.pushHub,
		// 清空已结束的队列记录：面板按钮直接落到各卷的持久化表
		ClearQueue: func(ctx context.Context) (int64, error) {
			var total int64
			for _, v := range rt.reg.Snapshot() {
				n, cerr := v.vf.ClearQueue(ctx)
				if cerr != nil {
					return total, cerr
				}
				total += n
			}
			return total, nil
		},
		// 取消单条任务：按卷名找到队列；卷已不在时按「记录不存在」处理
		CancelQueue: func(ctx context.Context, volume string, id int64) error {
			v, ok := rt.reg.Get(volume)
			if !ok {
				return queue.ErrJobNotFound
			}
			return v.vf.CancelQueue(ctx, id)
		},
		// 封面就是频道头像：按卷名找到对应 Store；字节缓存落 thumbs 目录
		// 封面就是频道头像：复用装配层的封面服务
		Cover: rt.coverProvider,
		// 重建索引：user 会话全量拉历史后覆盖本地节点
		Rebuild: func(ctx context.Context, name string) (any, error) {
			v, ok := rt.reg.Get(name)
			if !ok || v.vf == nil {
				return nil, app.ErrVolumeNotFound{Name: name}
			}
			v.mu.Lock()
			n, rerr := rt.appRoot.RebuildIndex(ctx, v.idx, volume.NormalizeChatID(v.vf.Volume.ChatID))
			v.mu.Unlock()
			if rerr != nil {
				return nil, rerr
			}
			return map[string]any{"files": n}, nil
		},
		// 视频缩略图：Telegram 已生成的缩略图，按卷转发
		VideoThumb: func(ctx context.Context, vol, path string) ([]byte, string, error) {
			v, ok := rt.reg.Get(vol)
			if !ok || v.vf == nil {
				return nil, "", os.ErrNotExist
			}
			return v.vf.VideoThumb(ctx, path)
		},
	}
	return web.NewHandler(rt.cfgPath, webOpts)
}
