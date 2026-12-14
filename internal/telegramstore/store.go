package telegramstore

// 把文件读写到指定 Telegram 频道。
//
// 崩溃边界：
//   - 上传在 sendMedia 之前中断：服务端丢弃临时文件，无副作用
//   - 上传在 sendMedia 之后中断：可能留下孤儿消息，需对账清理
//   - 下载/删除本身无状态，重试即可

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gotd/td/telegram/downloader"
	"github.com/gotd/td/telegram/thumbnail"
	"github.com/gotd/td/tg"
	"golang.org/x/sync/singleflight"
	"golang.org/x/time/rate"

	"mytgfs/internal/channel"
	"mytgfs/internal/i18n"
)

// MaxFileSize 是 Telegram 单条 document 消息的字节上限。
// 4000 parts × 512 KiB，实测 upload_max_fileparts_default=4000。
const MaxFileSize int64 = 2_097_152_000

// singleflightTimeout 限制元数据回源 singleflight 闭包的最长运行时间，
// 配合 context.WithoutCancel 避免首个调用方取消连累搭便车请求，同时防止协程永久挂起。
var singleflightTimeout = 30 * time.Second

// Part 描述一条已存储的 document 消息。
type Part struct {
	MessageID     int
	DocumentID    int64
	AccessHash    int64
	FileReference []byte
	Size          int64
	// Thumb 是消息自带的 stripped 缩略图展开后的 JPEG 字节，可能为 nil。
	Thumb []byte
}

// strippedOf 取 document 自带的 stripped 缩略图并展开成 JPEG。
//
// 输入：doc document（可含 Thumbs）
// 输出：展开后的 JPEG 字节；没有 stripped 档时返回 nil
// 预期：与消息一起免费到达，零网络请求；展开失败不致命，走下载兜底
func strippedOf(doc *tg.Document) []byte {
	for _, t := range doc.Thumbs {
		stripped, ok := t.(*tg.PhotoStrippedSize)
		if !ok || len(stripped.Bytes) == 0 {
			continue
		}
		jpeg, err := thumbnail.Expand(stripped.Bytes)
		if err != nil || len(jpeg) == 0 {
			return nil
		}
		return jpeg
	}
	return nil
}

// API 是 Store 用到的 Telegram RPC 子集。
//
// 输入：各 RPC 参数；输出：Telegram 原始返回
// 预期：只声明实际使用的方法，测试可注入假实现，不需要真实网络
type API interface {
	ChannelsGetChannels(ctx context.Context, id []tg.InputChannelClass) (tg.MessagesChatsClass, error)
	ChannelsGetMessages(ctx context.Context, request *tg.ChannelsGetMessagesRequest) (tg.MessagesMessagesClass, error)
	ChannelsEditTitle(ctx context.Context, request *tg.ChannelsEditTitleRequest) (tg.UpdatesClass, error)
	// UsersGetUsers 用于读 bot 自身的 user id / access_hash（补频道授权时用）
	UsersGetUsers(ctx context.Context, request []tg.InputUserClass) ([]tg.UserClass, error)
	MessagesSendMedia(ctx context.Context, request *tg.MessagesSendMediaRequest) (tg.UpdatesClass, error)
	MessagesSendMessage(ctx context.Context, request *tg.MessagesSendMessageRequest) (tg.UpdatesClass, error)
	MessagesEditMessage(ctx context.Context, request *tg.MessagesEditMessageRequest) (tg.UpdatesClass, error)

	// 频道头像：channels.getFullChannel 取 chatPhoto
	ChannelsGetFullChannel(ctx context.Context, channel tg.InputChannelClass) (*tg.MessagesChatFull, error)

	// 以下由 gotd 的 downloader/uploader 直接调用，Store 自己不手写分块与并发
	UploadGetFile(ctx context.Context, request *tg.UploadGetFileRequest) (tg.UploadFileClass, error)
	UploadGetFileHashes(ctx context.Context, request *tg.UploadGetFileHashesRequest) ([]tg.FileHash, error)
	UploadReuploadCDNFile(ctx context.Context, request *tg.UploadReuploadCDNFileRequest) ([]tg.FileHash, error)
	UploadGetCDNFileHashes(ctx context.Context, request *tg.UploadGetCDNFileHashesRequest) ([]tg.FileHash, error)
	UploadGetWebFile(ctx context.Context, request *tg.UploadGetWebFileRequest) (*tg.UploadWebFile, error)
	UploadSaveFilePart(ctx context.Context, request *tg.UploadSaveFilePartRequest) (bool, error)
	UploadSaveBigFilePart(ctx context.Context, request *tg.UploadSaveBigFilePartRequest) (bool, error)
}

// ChannelCache 是频道 access_hash 的跨进程缓存。
//
// 输入：chatID 频道号
// 输出：access_hash 与是否命中；保存/删除返回 error
// 预期：只缓存 access_hash，不缓存标题（标题随频道更新变化）；
// 频道不可见时由 dropChannel 一并清掉，下次重新解析
type ChannelCache interface {
	LoadAccessHash(ctx context.Context, chatID int64) (int64, bool, error)
	SaveAccessHash(ctx context.Context, chatID, accessHash int64) error
	DropAccessHash(ctx context.Context, chatID int64) error
}

// Store 把文件读写到指定频道。
type Store struct {
	api       API
	channelID int64

	mu      sync.Mutex
	channel *tg.Channel
	// cache 把频道 access_hash 存到本地索引，进程重启后省一次 channels.getChannels
	cache ChannelCache

	// metaSF 合并 loadChannel / coverPhoto / Refresh 的并发回源，避免并发击穿
	metaSF singleflight.Group

	// botUserMu 缓存当前 bot 会话的用户名，避免反复调 users.getUsers
	botUserMu sync.Mutex
	botUser   string

	sendMu sync.Mutex
	// limiter 是发消息节流器，x/time/rate 实现，默认每秒 1 条
	limiter *rate.Limiter

	dl *downloader.Downloader // 由 gotd 负责分块、并发、CDN、file_reference
	// threadCount 是下载工作协程上限；运行期改设置时用原子量，避免与在飞下载竞态
	threadCount atomic.Int64

	// photoMu 保护频道头像元数据缓存；Cover* 方法不额外走网络。
	// 缓存没有过期时间：频道资料变更时由同步循环 InvalidateCover 失效
	photoMu sync.Mutex
	photo   *tg.Photo
	photoAt time.Time
	photoOK bool

	// resumeStore 保存上传断点，nil 表示不做断点续传
	resumeStore ResumeStore
	// saveMu 串行断点落盘并保护 saveSizes，落盘慢时只阻塞落盘协程不阻塞进度锁
	saveMu sync.Mutex
	// saveSizes 记录每个断点已落盘的最大已完成分片数，防止旧快照乱序覆盖新进度
	saveSizes map[resumeSaveKey]int
	// uploadWorkers 是上传并发分片数；运行期可改，用原子量避免与在飞上传竞态
	uploadWorkers atomic.Int64
}

// New 创建存储。
func New(api API, channelID int64) *Store {
	return &Store{
		api:       api,
		channelID: channelID,
		limiter:   rate.NewLimiter(rate.Every(time.Second), 1),
		dl:        newDownloader(),
	}
}

// SetInterval 调整发送间隔，仅供测试使用。
//
// 输入：d 最小间隔；<=0 表示不限制
// 输出：无
// 预期：替换内部限流器，已有的调用不受影响
func (s *Store) SetInterval(d time.Duration) {
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	if d <= 0 {
		s.limiter = rate.NewLimiter(rate.Inf, 1)
		return
	}
	s.limiter = rate.NewLimiter(rate.Every(d), 1)
}

// SetParallel 设置下载工作协程上限。
//
// 输入：n 协程数；<=0 用默认值，>32 按 32 处理
// 输出：无
// 预期：只影响下载；实际在飞请求数仍由 downloader 的自适应窗口限制
func (s *Store) SetParallel(n int) {
	switch {
	case n <= 0:
		s.threadCount.Store(defaultThreads)
	case n > 32:
		s.threadCount.Store(32)
	default:
		s.threadCount.Store(int64(n))
	}
}

// throttle 等待限流器放行，默认每秒最多发一条消息，降低触发 FLOOD_WAIT 的概率。
//
// 输入：ctx 用于取消等待
// 输出：ctx 错误或 nil
// 预期：并发调用按限流器排队，不会同时发出
func (s *Store) throttle(ctx context.Context) error {
	s.sendMu.Lock()
	l := s.limiter
	s.sendMu.Unlock()
	return l.Wait(ctx)
}

// ChannelID 返回目标频道 ID。
func (s *Store) ChannelID() int64 { return s.channelID }

// resolve 返回 bot 视角的频道，并缓存 access_hash。
//
// 注意：access_hash 与登录 session 绑定，换 session 后需要重新解析。
func (s *Store) resolve(ctx context.Context) (*tg.Channel, error) {
	s.mu.Lock()
	if s.channel != nil {
		ch := s.channel
		s.mu.Unlock()
		return ch, nil
	}
	cache := s.cache
	s.mu.Unlock()

	// 本地缓存只存 access_hash：标题会随频道更新变化，不能一起吃缓存
	if cache != nil {
		if hash, ok, err := cache.LoadAccessHash(ctx, s.channelID); err == nil && ok && hash != 0 {
			ch := &tg.Channel{ID: s.channelID, AccessHash: hash}
			s.mu.Lock()
			if s.channel == nil {
				s.channel = ch
			}
			got := s.channel
			s.mu.Unlock()
			return got, nil
		}
	}
	return s.loadChannel(ctx)
}

// loadChannel 发 channels.getChannels 并更新内存/本地缓存。
//
// 输入：ctx
// 输出：频道信息（含标题）
// 预期：不持 s.mu 调用 RPC —— 出错时 retryingAPI 会调 dropChannel 加锁，
// 持锁调用会自锁；并发调用经 singleflight 合并为一次 RPC，首个调用方取消不连累搭便车请求
func (s *Store) loadChannel(ctx context.Context) (*tg.Channel, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	chRes := s.metaSF.DoChan("channel", func() (any, error) {
		sfCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), singleflightTimeout)
		defer cancel()
		res, err := s.api.ChannelsGetChannels(sfCtx, []tg.InputChannelClass{
			&tg.InputChannel{ChannelID: s.channelID, AccessHash: 0},
		})
		if err != nil {
			return nil, DescribeError(err)
		}
		for _, c := range channel.ChatsOf(res) {
			if ch, ok := c.(*tg.Channel); ok {
				s.mu.Lock()
				s.channel = ch
				cache := s.cache
				s.mu.Unlock()
				if cache != nil {
					// 写缓存失败不影响本次调用：下次启动再付一次 RPC 而已
					_ = cache.SaveAccessHash(context.WithoutCancel(sfCtx), s.channelID, ch.AccessHash)
				}
				return ch, nil
			}
		}
		// 频道不存在、或被删后重建了同 ID 之外的新频道时都会走到这里
		return nil, fmt.Errorf("%s", i18n.T("err.channel_not_visible", s.channelID))
	})
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case res := <-chRes:
		if res.Err != nil {
			return nil, res.Err
		}
		return res.Val.(*tg.Channel), nil
	}
}

// SetChannelCache 注入频道 access_hash 的本地缓存；nil 表示不缓存。
//
// 输入：c 实现 ChannelCache 的持久化层
// 输出：无
// 预期：装配时调用一次；失败只影响启动时多一次 RPC，不影响正确性
func (s *Store) SetChannelCache(c ChannelCache) {
	s.mu.Lock()
	s.cache = c
	s.mu.Unlock()
}
