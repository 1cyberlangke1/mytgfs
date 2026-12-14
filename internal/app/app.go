// Package app 是唯一的装配根：读配置、解析卷、开索引、连 Telegram、造 store。
//
// 输入：Options（配置/会话/密钥路径，零值即默认）、卷名
// 输出：Run 回调内可用的 Session（索引 + 连接 + store 都已就绪）
// 预期：
//   - 索引与连接池的关闭由 Run 统一收口，调用方不再自己拼对象图
//   - 同一进程内同一个卷只打开一次索引、只建一次连接池
package app

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gotd/td/tg"
	"golang.org/x/sync/singleflight"

	"mytgfs/internal/channel"
	"mytgfs/internal/config"
	"mytgfs/internal/crypto"
	"mytgfs/internal/datadir"
	"mytgfs/internal/i18n"
	"mytgfs/internal/index"
	"mytgfs/internal/push"
	"mytgfs/internal/sessionstore"
	"mytgfs/internal/telegramstore"
	"mytgfs/internal/tgclient"
	"mytgfs/internal/uploadcache"
)

// 默认路径与命令行既有约定一致；Options 零值直接可用。
const (
	DefaultConfigPath = config.DefaultConfigPath
	// DefaultSessionPath 是 bot 会话文件。
	DefaultSessionPath = config.DefaultBotSession
	// DefaultUserSessionPath 是 user 会话（建频道、列频道这类 bot 做不到的操作）。
	DefaultUserSessionPath = config.DefaultUserSession
	DefaultKeyPath         = config.DefaultKeyPath
	// DefaultVolumeName 是无 [[volumes]] 段时的隐式卷名。
	DefaultVolumeName = "mytgfs"

	// channelsCacheTTL 是 App.Channels() 的短缓存有效期，减少反复开弹窗重复拉 MessagesGetDialogs。
	channelsCacheTTL = 30 * time.Second
)

// channelsSingleflightTimeout 限制频道列表 singleflight 回源的最长运行时间。
var channelsSingleflightTimeout = 30 * time.Second

// Options 是装配参数。
type Options struct {
	ConfigPath  string // 默认 config.toml
	SessionPath string // 默认 secrets/bot.session
	// UserSessionPath 是 user 会话路径，默认 secrets/user.session
	UserSessionPath string
	KeyPath         string // 默认 secrets/session.key
	// Push 可选：非空时卷的可见变化会以 status 事件推给面板
	Push *push.Hub
}

// ErrVolumeNotFound 表示配置里没有这个卷。
type ErrVolumeNotFound struct{ Name string }

func (e ErrVolumeNotFound) Error() string { return "volume not found: " + e.Name }

// ErrMissingAPIHash 表示配置里没写 api_hash。
// 用类型而不是包级变量：文案要按当前语言惰性求值。
type errMissingAPIHash struct{}

func (errMissingAPIHash) Error() string { return i18n.T("err.missing_api_hash") }

var ErrMissingAPIHash error = errMissingAPIHash{}

// ErrUserSessionMissing 表示本机还没有 user 会话。
//
// 列表/建频道这类操作 bot 会话做不到，必须先 `mytgfs auth login --user` 登录一次。
type errUserSessionMissing struct{}

func (errUserSessionMissing) Error() string { return i18n.T("err.user_session_missing") }

var ErrUserSessionMissing error = errUserSessionMissing{}

// App 持有配置，后续所有装配都基于它。
//
// cfg 是配置文件的内存副本；写入口只有 MutateConfig（改盘+换内存一步完成），
// 读出口只有 Config/Volume——任何其它代码不得绕过这两个门直改直读，
// 否则就会回到「文件与内存各说各话」的脱节状态
type App struct {
	mu   sync.RWMutex
	cfg  config.Config
	opts Options

	// channelsMu 保护 30s 短 TTL 频道列表缓存，channelsSF 合并并发回源。
	channelsMu    sync.Mutex
	channelsCache []channel.Item
	channelsAt    time.Time
	channelsSF    singleflight.Group
	// fetchChannels / now 为同包单测注入点；生产路径为 nil
	fetchChannels func(ctx context.Context) ([]channel.Item, error)
	now           func() time.Time

	// botUserMu 缓存已读取过的 bot 用户名，建卷/补权时优先复用，避免反复起 withBotAPI。
	botUserMu    sync.Mutex
	botUser      string
	fetchBotUser func(ctx context.Context) (string, error)
}

// Load 读取配置。
//
// 输入：opts 路径参数，空字段回落默认值
// 输出：已加载的 App；配置文件读取失败时返回错误
func Load(opts Options) (*App, error) {
	opts.ConfigPath = cmp.Or(opts.ConfigPath, DefaultConfigPath)
	cfg, err := config.Load(opts.ConfigPath)
	if err != nil {
		return nil, err
	}
	return &App{cfg: cfg, opts: opts}, nil
}

// clock 返回当前时刻（测试可注入假时钟）。
func (a *App) clock() time.Time {
	if a.now != nil {
		return a.now()
	}
	return time.Now()
}

// CachedBotUsername 返回已缓存的 bot 用户名（不含 @）；未缓存时返回空串。
func (a *App) CachedBotUsername() string {
	a.botUserMu.Lock()
	defer a.botUserMu.Unlock()
	return a.botUser
}

// RememberBotUsername 记录已解析的 bot 用户名（自动去除空白与前缀 @）。
func (a *App) RememberBotUsername(name string) {
	clean := strings.TrimPrefix(strings.TrimSpace(name), "@")
	if clean == "" {
		return
	}
	a.botUserMu.Lock()
	a.botUser = clean
	a.botUserMu.Unlock()
}

// Config 返回底层配置快照，供调用方读取并发数、端口等只读字段。
func (a *App) Config() config.Config {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.cfg
}

// SetConfig 用新配置替换内存副本；一般不直接调，走 MutateConfig 自动同步文件与内存。
func (a *App) SetConfig(cfg config.Config) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.cfg = cfg
}

// MutateConfig 在配置文件上执行一次变更，并把结果同步进内存副本。
//
// 输入：mutate 收到配置文件路径，在其上做任意写操作（加卷/删卷/改键）
// 输出：写盘或重新加载失败时返回错误；此时内存副本保持原样
// 预期：建卷/attach/删卷/设置变更全部经由本方法收尾，文件与内存永远一致
func (a *App) MutateConfig(mutate func(path string) error) error {
	path := cmp.Or(a.opts.ConfigPath, DefaultConfigPath)
	if err := mutate(path); err != nil {
		return err
	}
	cur, err := config.Load(path)
	if err != nil {
		return err
	}
	a.SetConfig(cur)
	return nil
}

// Bus 返回推送分发点；未注入时为 nil。
//
// 输入：无
// 输出：装配时传入的 *push.Hub
// 预期：卷打开完成这类「状态变了」的时点由调用方 Publish(push.TopicStatus) 通知面板，
// 前端因此不需要定时轮询
func (a *App) Bus() *push.Hub { return a.opts.Push }

// Volume 解析卷名与卷定义。
//
// 输入：name 卷名；空字符串表示取第一个卷
// 输出：卷定义、解析后的卷名；ok=false 表示配置里没有这个卷
// 预期：无 [[volumes]] 段时退化为单卷 mytgfs（chat_id 取 [telegram].channel_id）
func (a *App) Volume(name string) (config.Volume, string, bool) {
	cfg := a.Config()
	resolved := name
	if resolved == "" {
		if len(cfg.Volumes) > 0 {
			resolved = cfg.Volumes[0].Name
		} else {
			resolved = DefaultVolumeName
		}
	}
	if len(cfg.Volumes) == 0 {
		if resolved != DefaultVolumeName {
			return config.Volume{}, resolved, false
		}
		return config.Volume{Name: resolved, ChatID: cfg.Telegram.ChannelID}, resolved, true
	}
	for _, v := range cfg.Volumes {
		if v.Name == resolved {
			return v, resolved, true
		}
	}
	return config.Volume{}, resolved, false
}

// Index 打开卷的本地索引；调用方负责 Close。
func (a *App) Index(volumeName string) (*index.Index, error) {
	return index.Open(datadir.Path("index-" + volumeName + ".db"))
}

// Channels 用 user 会话列出当前账号可管理的频道，带 30s 短 TTL 缓存与 singleflight 去重。
//
// 输入：ctx（整体超时由调用方决定）
// 输出：频道列表，含原始 id 与 -100... 形式的 chat_id
// 预期：
//   - 30s 内重复调用直接返回缓存副本，避免反复开 user 短连接拉 MessagesGetDialogs
//   - 并发未命中经 singleflight 合并为一次回源，首个调用方取消不连累搭便车请求
//   - user 会话文件不存在时返回 ErrUserSessionMissing
func (a *App) Channels(ctx context.Context) ([]channel.Item, error) {
	return a.channels(ctx, false)
}

// ChannelsFresh 绕过 30s 缓存强制回源刷新可管理频道列表。
func (a *App) ChannelsFresh(ctx context.Context) ([]channel.Item, error) {
	return a.channels(ctx, true)
}

// InvalidateChannels 立即清空频道列表短缓存。
func (a *App) InvalidateChannels() {
	a.channelsMu.Lock()
	a.channelsCache = nil
	a.channelsAt = time.Time{}
	a.channelsMu.Unlock()
}

func (a *App) channels(ctx context.Context, force bool) ([]channel.Item, error) {
	if !force {
		a.channelsMu.Lock()
		if !a.channelsAt.IsZero() && a.clock().Sub(a.channelsAt) < channelsCacheTTL {
			items := slices.Clone(a.channelsCache)
			a.channelsMu.Unlock()
			return items, nil
		}
		a.channelsMu.Unlock()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	sfKey := "list"
	if force {
		sfKey = "list:force"
	}
	chRes := a.channelsSF.DoChan(sfKey, func() (any, error) {
		if !force {
			a.channelsMu.Lock()
			if !a.channelsAt.IsZero() && a.clock().Sub(a.channelsAt) < channelsCacheTTL {
				items := slices.Clone(a.channelsCache)
				a.channelsMu.Unlock()
				return items, nil
			}
			a.channelsMu.Unlock()
		}
		sfCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), channelsSingleflightTimeout)
		defer cancel()

		var (
			items []channel.Item
			err   error
		)
		if a.fetchChannels != nil {
			items, err = a.fetchChannels(sfCtx)
		} else {
			err = a.withUserAPI(sfCtx, func(ctx context.Context, api *tg.Client) error {
				list, lerr := channel.List(ctx, api)
				if lerr != nil {
					return lerr
				}
				items = list
				return nil
			})
		}
		if err != nil {
			return nil, err
		}
		a.channelsMu.Lock()
		a.channelsCache = slices.Clone(items)
		a.channelsAt = a.clock()
		a.channelsMu.Unlock()
		return items, nil
	})

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case res := <-chRes:
		if res.Err != nil {
			return nil, res.Err
		}
		return slices.Clone(res.Val.([]channel.Item)), nil
	}
}

// Session 是 Run 回调内可用的已连接卷。
type Session struct {
	Volume config.Volume // 卷定义
	Name   string        // 解析后的卷名
	Index  *index.Index  // 本地索引
	Client *tgclient.Client
	API    telegramstore.API

	app *App
	// mu 保护 own/extra 的惰性初始化：Session 会被队列 worker 与 HTTP handler 同时使用
	mu    sync.Mutex
	own   *telegramstore.Store
	extra map[int64]*telegramstore.Store
}

// Store 返回本卷的 store（已配好并发、断点续传）。
func (s *Session) Store() *telegramstore.Store {
	return s.storeFor(s.Volume.ChatID)
}

// StoreFor 返回任意频道的 store；与卷同频道时复用同一个实例。
//
// 输入：chatID 目标频道
// 输出：可直接读写的 store
func (s *Session) StoreFor(chatID int64) *telegramstore.Store {
	return s.storeFor(chatID)
}

// storeFor 在持锁状态下取/建 store。
//
// 输入：chatID 目标频道
// 输出：store
// 预期：同一频道只建一次；同卷走 own，跨卷走 extra
func (s *Session) storeFor(chatID int64) *telegramstore.Store {
	s.mu.Lock()
	defer s.mu.Unlock()
	if chatID == s.Volume.ChatID {
		if s.own == nil {
			s.own = s.app.newStore(s.API, chatID, s.Index)
		}
		return s.own
	}
	if st, ok := s.extra[chatID]; ok {
		return st
	}
	st := s.app.newStore(s.API, chatID, nil)
	if s.extra == nil {
		s.extra = make(map[int64]*telegramstore.Store)
	}
	s.extra[chatID] = st
	return st
}

// Run 装配一个卷的完整依赖并在回调内执行。
//
// 输入：ctx；name 卷名（空取第一个）；fn 业务回调
// 输出：fn 的错误原样返回；配置/密钥/索引/连接失败时返回相应错误
// 预期：返回前已关闭索引与连接池；fn 内不得持有 Index 到回调之外
func (a *App) Run(ctx context.Context, name string, fn func(context.Context, *Session) error) error {
	vol, volName, ok := a.Volume(name)
	if !ok {
		return ErrVolumeNotFound{Name: volName}
	}
	cfg := a.Config()
	apiHash := cfg.APIHash()
	if apiHash == "" {
		return ErrMissingAPIHash
	}
	key, err := crypto.LoadOrCreateKey(cmp.Or(a.opts.KeyPath, DefaultKeyPath))
	if err != nil {
		return fmt.Errorf("%s: %w", i18n.T("err.session_key_prefix"), err)
	}
	idx, err := a.Index(volName)
	if err != nil {
		return err
	}
	defer idx.Close()

	// 命令行也会读写索引：换过频道时同样先丢掉旧数据
	if aerr := a.adoptChannel(ctx, idx, vol.ChatID); aerr != nil {
		return aerr
	}

	client := tgclient.New(cfg.Telegram.APIID, apiHash,
		&sessionstore.Encrypted{Path: cmp.Or(a.opts.SessionPath, DefaultSessionPath), Key: key},
		tgclient.Options{BotToken: cfg.BotToken()})

	return client.Run(ctx, func(ctx context.Context) error {
		api, closePool, perr := client.PooledAPI(cfg.Mount.DownloadConnections())
		if perr != nil {
			return perr
		}
		defer closePool()
		return fn(ctx, &Session{
			Volume: vol, Name: volName, Index: idx,
			Client: client, API: api, app: a,
		})
	})
}

// newStore 按配置造一个已就绪的 store。
//
// 输入：api 会话；chatID 频道号；idx 该卷的本地索引（可为 nil，不做缓存）
// 输出：已接好并发参数、断点与 access_hash 缓存的 Store
// 预期：idx 非空时，进程重启后第一次用到频道可直接读缓存的 access_hash
func (a *App) newStore(api telegramstore.API, chatID int64, idx *index.Index) *telegramstore.Store {
	cfg := a.Config()
	st := telegramstore.New(api, chatID)
	st.SetParallel(cfg.Mount.DownloadConnections())
	st.SetUploadParallel(cfg.Mount.UploadParallelism())
	st.SetResumeStore(uploadcache.New(datadir.Path("uploads")))
	st.SetChannelCache(channelCache{idx: idx})
	return st
}
