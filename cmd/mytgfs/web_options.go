//go:build !noweb

package main

// mytgfs web 模式的 HTTP 面板回调装配：把 webRuntime 的卷、队列、封面与重建能力
// 接到 web.Options。

import (
	"context"
	"os"

	"mytgfs/internal/app"
	"mytgfs/internal/authsvc"
	"mytgfs/internal/autostart"
	"mytgfs/internal/channel"
	"mytgfs/internal/config"
	"mytgfs/internal/datadir"
	"mytgfs/internal/fm"
	"mytgfs/internal/logging"
	"mytgfs/internal/push"
	"mytgfs/internal/queue"
	"mytgfs/internal/volume"
	"mytgfs/internal/web"
)

// webOptions 构造供 web.ServeListener / web.ServeWith 使用的完整回调集。
func (rt *webRuntime) webOptions(downloadsDir string) web.Options {
	return web.Options{
		Auth: authsvc.New(authsvc.Paths{ConfigPath: rt.cfgPath}),
		// 开机自启与命令行共用同一套系统注册项
		Autostart: autostart.Control{},
		Files: func(name string) (fm.Files, bool) {
			v, ok := rt.reg.Get(name)
			if !ok {
				return nil, false
			}
			return v.mgr, true
		},
		Volumes: func() []string {
			return rt.reg.Names()
		},
		// 设置保存后立即应用到运行中的卷：并发数、读块、日志级别即时生效
		OnSettingsChanged: func(cur config.Config) {
			for _, wv := range rt.reg.Snapshot() {
				wv.vf.Store.SetParallel(cur.Mount.DownloadConnections())
				wv.vf.Store.SetUploadParallel(cur.Mount.UploadParallelism())
				wv.vf.FS.SetChunk(cur.Mount.ReadChunk())
			}
			logging.SetLevel(cur.Log.Level)
			rt.pushHub.Publish(push.TopicStatus)
		},
		// 建卷：重名检查、读 bot 用户名、开 user 连接、写配置都在 app 装配根
		CreateVolume: func(ctx context.Context, name, title string) (any, error) {
			res, err := rt.appRoot.CreateVolume(ctx, name, title, "")
			if err != nil {
				return nil, err
			}
			rt.reconcile(true)
			return res, nil
		},
		// 删卷：删频道 → 移出配置 → 清缓存与索引（实现在 app 装配根）
		DeleteVolume: func(ctx context.Context, name string) error {
			res, err := rt.appRoot.DeleteVolume(ctx, name)
			if err != nil {
				return err
			}
			// 运行时账本对齐配置：停同步、关队列与索引、从注册表摘除，一次完成
			rt.reconcile(true)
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
			rt.reconcile(true)
			return res, nil
		},
		// 列频道：getDialogs 只有 user 会话能做，走装配根开临时连接
		Channels: func(ctx context.Context) ([]channel.Item, error) {
			return app.New(rt.appRoot.Config(), app.Options{ConfigPath: rt.cfgPath}).Channels(ctx)
		},
		// 卷用量：面板卷标签直接显示文件数与占用
		Stats: func(name string) (int64, int64, bool) {
			v, ok := rt.reg.Get(name)
			if !ok {
				return 0, 0, false
			}
			st, serr := v.idx.Stats(rt.ctx)
			if serr != nil {
				logging.Warn("log.volume_warn", serr, name)
				return 0, 0, false
			}
			return int64(st.Files), st.Used, true
		},
		Push: rt.pushHub,
		// 分片上传的临时文件统一按时间清扫
		TempDir: datadir.Path("tmp"),
		// 下载目录：留空时由面板按 data/downloads 解析
		DownloadsDir: downloadsDir,
		// 清空已结束的队列记录：面板按钮直接落到各卷的持久化表
		ClearQueue: func(ctx context.Context) (int64, error) {
			var total int64
			for _, wv := range rt.reg.Snapshot() {
				n, cerr := wv.vf.ClearQueue(ctx)
				if cerr != nil {
					return total, cerr
				}
				total += n
			}
			return total, nil
		},
		// 取消单条任务：按卷名找到队列；卷已不在时按「记录不存在」处理
		CancelQueue: func(ctx context.Context, volume string, id int64) error {
			wv, ok := rt.reg.Get(volume)
			if !ok {
				return queue.ErrJobNotFound
			}
			return wv.vf.CancelQueue(ctx, id)
		},
		// 封面就是频道头像：复用装配层的封面服务
		Cover: rt.coverProvider,
		// 重建索引：用 user 会话全量拉频道历史后覆盖本地节点
		Rebuild: func(ctx context.Context, name string) (any, error) {
			wv, ok := rt.reg.Get(name)
			if !ok {
				return nil, app.ErrVolumeNotFound{Name: name}
			}
			wv.mu.Lock()
			n, rerr := rt.appRoot.RebuildIndex(ctx, wv.idx, volume.NormalizeChatID(wv.vf.Volume.ChatID))
			wv.mu.Unlock()
			if rerr != nil {
				return nil, rerr
			}
			return map[string]any{"files": n}, nil
		},
		// 视频缩略图：Telegram 已生成的缩略图，按卷转发
		VideoThumb: func(ctx context.Context, vol, path string) ([]byte, string, error) {
			wv, ok := rt.reg.Get(vol)
			if !ok {
				return nil, "", os.ErrNotExist
			}
			return wv.vf.VideoThumb(ctx, path)
		},
		// 面板自报状态：卷统计与上传队列都来自已打开的索引
		Status: func(ctx context.Context) (any, error) {
			return webStatus(ctx, rt.reg.Snapshot(), rt.connState()), nil
		},
	}
}
