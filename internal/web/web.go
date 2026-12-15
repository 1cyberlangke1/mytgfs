package web

// 面板服务：桌面壳与 `mytgfs web` 共用同一套 JSON API 与内嵌前端。
//
// 桌面壳把 NewHandler 的结果挂到 webview 上，不监听端口；
// `mytgfs web` 用 ServeWith 监听回环地址。

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"time"

	"mytgfs/internal/authsvc"
	"mytgfs/internal/channel"
	"mytgfs/internal/config"
	"mytgfs/internal/fm"
	"mytgfs/internal/i18n"
	"mytgfs/internal/push"
)

// StatusFunc 返回面板需要的状态快照。
type StatusFunc func(ctx context.Context) (any, error)

// SyncFunc 立即触发一次增量同步并返回结果。
type SyncFunc func(ctx context.Context) (any, error)

// CreateVolumeFunc 创建新卷并返回可序列化的结果。
//
// 输入：ctx；name 卷名；title 频道标题
// 输出：结果对象；error
// 预期：重名返回 config.ErrVolumeExists，供 handler 映射成 409
type CreateVolumeFunc func(ctx context.Context, name, title string) (any, error)

// DeleteVolumeFunc 删除一个卷（频道 + 配置 + 本地索引）。
type DeleteVolumeFunc func(ctx context.Context, name string) error

// AttachVolumeFunc 把已有频道挂成卷。
//
// 输入：ctx；name 卷名；chatID Bot API 形式或裸频道 id
// 输出：卷信息；error
// 预期：频道不可见或 bot 无发言权时报错，不写配置
type AttachVolumeFunc func(ctx context.Context, name string, chatID int64) (any, error)

// ChannelsFunc 列出 user 会话可管理的频道。
//
// 输入：ctx
// 输出：频道摘要（含 -100... 形式的 chat_id）
// 预期：只读；user 会话缺失时报错，由 handler 转成人话
type ChannelsFunc func(ctx context.Context) ([]channel.Item, error)

// Options 是面板的可选能力，零值表示只提供只读状态。
type Options struct {
	Status StatusFunc
	Sync   SyncFunc
	// CreateVolume 为 nil 时建卷接口返回 501
	CreateVolume CreateVolumeFunc
	// DeleteVolume 为 nil 时删卷接口返回 501
	DeleteVolume DeleteVolumeFunc
	// AttachVolume 为 nil 时「添加已有频道」返回 501
	AttachVolume AttachVolumeFunc
	// Channels 为 nil 时频道下拉为空，只能手填 chat_id
	Channels ChannelsFunc
	// Auth 提供凭证填写与登录；nil 时面板不显示账号卡
	Auth *authsvc.Service
	// Files 返回指定卷的文件管理后端；nil 表示不提供文件管理
	Files func(volume string) (fm.Files, bool)
	// Volumes 返回可管理卷名，按配置顺序
	Volumes func() []string
	// Stats 返回卷内文件数与已用字节；nil 时用量显示 0
	Stats func(volume string) (files, used int64, ok bool)
	// TempDir 是分片上传的临时目录；空则 data/tmp
	TempDir string
	// DownloadsDir 是下载目录；空则 data/downloads
	DownloadsDir string
	// Push 是推送分发点：写操作成功后自动通知面板；nil 时不实时刷新
	Push *push.Hub
	// ThumbDir 是缩略图缓存目录；空则 data/thumbs
	ThumbDir string
	// Autostart 控制开机自启；nil 时接口返回 501、面板不显示开关
	Autostart AutostartControl
	// ClearQueue 删除所有已结束（成功/失败/已取消）的任务记录；nil 时接口返回 501
	ClearQueue func(ctx context.Context) (int64, error)
	// CancelQueue 取消某个卷的一条排队中/执行中任务；nil 时接口返回 501
	CancelQueue func(ctx context.Context, volume string, id int64) error
	// Cover 读写频道头像；nil 时封面接口返回 501、面板不显示封面设置
	Cover CoverSource
	// Rebuild 按卷重建本地索引；nil 时接口返回 501
	Rebuild RebuildFunc
	// VideoThumb 取视频缩略图；nil 时 /api/vthumb 返回 501
	VideoThumb VideoThumbFunc
	// MutateConfig 是配置变更的唯一入口（写盘 + 同步内存副本）；
	// nil 时设置保存退化为直接写盘
	MutateConfig func(mutate func(path string) error) error
	// OnSettingsChanged 设置保存成功后回调，参数为现读的最新配置；
	// 装配根用它把并发数、日志级别等立即应用到运行中的卷；nil 时跳过
	OnSettingsChanged func(config.Config)
}

// NewHandler 返回面板的完整路由，供桌面壳直接挂在 webview 上。
//
// 输入：configPath 配置文件路径；opts 面板能力
// 输出：http.Handler
// 预期：与 ServeWith 使用同一套路由，不监听任何端口
func NewHandler(configPath string, opts Options) http.Handler {
	return wrapE2E(newMux(configPath, opts, true))
}

// ServeWith 在 addr 上提供面板，ctx 取消时优雅关闭。
//
// 输入：ctx；addr 监听地址；configPath 配置文件；opts 面板能力
// 输出：error
// 预期：ctx 取消时优雅关闭；未就绪的 handler 返回空状态而不是报错
func ServeWith(ctx context.Context, addr, configPath string, opts Options) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	return ServeListener(ctx, ln, configPath, opts)
}

// newHTTPServer 构造面板使用的 HTTP 服务器，统一超时与请求头上限。
func newHTTPServer(ctx context.Context, h http.Handler) *http.Server {
	return &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 20,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
}

// ServeListener 在已绑定的监听器上提供面板服务。
//
// 输入：ctx；ln 已 Listen 的套接字；configPath；opts 面板能力
// 输出：error
// 预期：--port 0 由调用方先绑定再报地址，避免「探测后关闭再重绑」被抢端口；
// ctx 取消时优雅关闭
func ServeListener(ctx context.Context, ln net.Listener, configPath string, opts Options) error {
	rt := newMux(configPath, opts, false)
	defer rt.Close()
	cop := http.NewCrossOriginProtection()
	srv := newHTTPServer(ctx, cop.Handler(wrapE2E(rt)))
	context.AfterFunc(ctx, func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutCtx); err != nil {
			slog.Warn(i18n.T("log.web_shutdown_failed"), "err", err)
		}
	})
	err := srv.Serve(ln)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// newMux 组装 JSON API 与内嵌前端。
//
// 输入：configPath 配置文件路径；opts 面板能力
// 输出：*router（写操作在注册点统一包上「成功即推送」）
// 预期：所有 /api/* 路由先于 "/" 注册，前端路由不会吞掉接口
func newMux(configPath string, opts Options, embedded bool) *router {
	rt := newRouter(opts.Push)
	api := newFilesAPI(opts.Files, opts.Volumes, opts.Stats, opts.ThumbDir)
	if api != nil {
		api.remoteThumb = opts.VideoThumb
	}
	// 旧版 flat 布局的缩略图残留按天清扫：新布局按卷分目录，旧文件自然衰减。
	// NewHandler 可能被多次调用（测试 / 重建 handler），清扫只对同一目录跑一次
	sweepThumbsOnce(thumbRootDir(opts.ThumbDir))

	rt.route("/api/state", handleAPIState(api, opts))
	rt.route("/api/files", handleAPIFiles(api))
	rt.route("/api/files/mkdir", handleAPIMkdir(api))
	rt.route("/api/files/move", handleAPIMove(api))
	rt.route("/api/files/remove", handleAPIRemove(api))
	rt.route("/api/file", handleAPIFile(api))
	rt.route("/api/file/window", handleAPIFileWindow(api))
	rt.route("/api/file/size", handleAPIFileSize(api))
	cfgCache := newConfigCache(configPath)
	dl := newDownloadStore(func() string {
		// 下载目录按 config.toml 状态缓存：稳态仅 stat，改 downloads.dir 立即生效无需重启
		cur, err := cfgCache.Load()
		if err == nil && cur.Downloads.Dir != "" {
			return resolveDownloadsDir(configPath, cur.Downloads.Dir)
		}
		return resolveDownloadsDir(configPath, opts.DownloadsDir)
	}, func(v string) (fm.Files, bool) {
		if api == nil {
			return nil, false
		}
		return api.lookup(v)
	}, opts.Push)
	if api != nil {
		dl.thumbs = api.thumbs
	}
	dl.backfillEnabled = func() bool {
		cur, err := cfgCache.Load()
		if err != nil {
			return true
		}
		return cur.BackfillThumbEnabled()
	}
	rt.route("/api/progress", handleAPIProgress(api, dl))
	rt.route("/api/downloads", handleAPIDownloads(dl))
	rt.addCloser(dl.Close)
	rt.route("/api/downloads/task", handleAPIDownloadTask(dl))
	rt.route("/api/downloads/open", handleAPIDownloadsOpen(dl))
	rt.route("/api/downloads/file", handleAPIDownloadFile(dl))
	rt.route("/api/downloads/open-file", handleAPIDownloadOpenFile(dl))
	rt.route("/api/thumb", handleFileThumb(api))
	rt.route("/api/vthumb", handleFileVideoThumb(opts.ThumbDir, opts.VideoThumb))
	rt.route("/api/poster", handleAPIPosterWithFiles(opts.ThumbDir, opts.Files, embedded))
	rt.route("/api/cover", handleVolumeCover(opts.Cover, embedded))
	rt.route("/api/rebuild", handleAPIRebuild(opts))
	rt.route("/api/volumes", handleAPIVolumes(opts))
	rt.route("/api/volumes/attach", handleAPIAttachVolume(opts))
	rt.route("/api/channels", handleAPIChannels(opts))
	rt.route("/api/credentials", handleAPICredentials(opts))
	rt.route("/api/login/bot", handleAPILoginBot(opts))
	rt.route("/api/login/user/start", handleAPIUserStart(opts))
	rt.route("/api/login/user/code", handleAPIUserFinish(opts))
	rt.route("/api/identity", handleAPIIdentity(opts))
	settingsHandler := handleAPISettings(configPath, opts)
	rt.routeFunc("/api/settings", func(w http.ResponseWriter, r *http.Request) {
		settingsHandler(w, r)
		if r.Method == http.MethodPut || r.Method == http.MethodPost {
			cfgCache.Invalidate()
		}
	})
	rt.route("/api/autostart", handleAPIAutostart(opts))
	rt.route("/api/sync", handleAPISync(opts))
	rt.route("/api/queue", handleAPIQueue(opts))
	rt.route("/api/queue/{vol}/{id}", handleAPIQueueCancel(opts))
	rt.route("/api/events", handleAPIEvents(opts.Push))
	// 网页版没有 Wails 框架默认链：给空运行时脚本，避免 index.html 里 script 报错；
	// 桌面壳该路径由框架在进入 mux 之前处理，不会到这里。
	rt.routeFunc("/wails/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		w.WriteHeader(http.StatusOK)
	})

	// 分片上传会话（大文件续传）
	up := newUploadAPIWithMode(opts.Files, opts.TempDir, embedded)
	if up != nil {
		if api != nil {
			up.thumbs = api.thumbs
		}
		rt.routeFunc("/api/upload/init", up.handleInit)
		rt.routeFunc("/api/upload/chunk", up.handleChunk)
		rt.routeFunc("/api/upload/thumb", up.handleThumb)
		rt.routeFunc("/api/upload/commit", up.handleCommit)
		// 按路径接管：选择器已把文件落盘，面板只传路径，字节不过桥
		rt.routeFunc("/api/upload/adopt", up.handleAdopt)
		rt.routeFunc("/api/upload", func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case http.MethodGet:
				up.handleStatus(w, r)
			case http.MethodDelete:
				up.handleAbort(w, r)
			default:
				replyJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			}
		})
	} else {
		noUpload := func(w http.ResponseWriter, _ *http.Request) {
			replyJSONError(w, http.StatusServiceUnavailable, i18n.T("err.http_no_files"))
		}
		for _, pat := range []string{
			"/api/upload/init", "/api/upload/chunk", "/api/upload/thumb",
			"/api/upload/commit", "/api/upload/adopt", "/api/upload",
		} {
			rt.routeFunc(pat, noUpload)
		}
	}

	rt.route("/", spaHandler())
	return rt
}
