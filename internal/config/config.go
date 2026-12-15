package config

// TOML 配置读取。
//
// 所有可选字段缺失时保持零值，由调用方决定默认行为。

import (
	"os"
	"strings"

	"github.com/BurntSushi/toml"
)

// Config 是顶层配置。
type Config struct {
	Telegram  Telegram   `toml:"telegram"`
	Mount     Mount      `toml:"mount"`
	Volumes   []Volume   `toml:"volumes"`
	Web       Web        `toml:"web"`
	Downloads Downloads  `toml:"downloads"`
	Log       Log        `toml:"log"`
	Notify    Notify     `toml:"notify"`
	Tray      TrayConfig `toml:"tray"`
	// NotifyTransferComplete 控制是否发送传输完成系统通知，默认关闭。
	NotifyTransferComplete bool `toml:"notify_transfer_complete"`
	// NotifyAndroidProgress 控制是否在 Android 通知栏显示传输进度条，默认关闭。
	NotifyAndroidProgress bool `toml:"notify_android_progress"`
	// BackfillThumbOnDownload 控制下载完成后是否用本地文件补全缺失缩略图，默认开启。
	BackfillThumbOnDownload bool `toml:"backfill_thumb_on_download"`
}

// Notify 是通知配置段，所有开关默认关闭；显式配置时优先于旧版顶层字段。
type Notify struct {
	NotifyTransferComplete *bool `toml:"notify_transfer_complete"`
	NotifyAndroidProgress  *bool `toml:"notify_android_progress"`
}

// TrayConfig 是桌面托盘运行行为配置。
type TrayConfig struct {
	// LightweightMode 控制窗口关闭一分钟后是否释放 WebView 内存（默认 false）。
	LightweightMode bool `toml:"lightweight_mode"`
}

// LightweightMode 返回是否启用桌面轻量模式（默认 false）。
func (c Config) LightweightMode() bool {
	return c.Tray.LightweightMode
}

// TransferCompleteNotify 返回是否启用传输完成通知（默认 false）。
func (c Config) TransferCompleteNotify() bool {
	if c.Notify.NotifyTransferComplete != nil {
		return *c.Notify.NotifyTransferComplete
	}
	return c.NotifyTransferComplete
}

// AndroidProgressNotify 返回是否启用 Android 传输进度通知（默认 false）。
func (c Config) AndroidProgressNotify() bool {
	if c.Notify.NotifyAndroidProgress != nil {
		return *c.Notify.NotifyAndroidProgress
	}
	return c.NotifyAndroidProgress
}

// BackfillThumbEnabled 返回下载完成后是否用本地文件补全缺失缩略图（默认 true）。
func (c Config) BackfillThumbEnabled() bool {
	if c.Downloads.BackfillThumbOnDownload != nil {
		return *c.Downloads.BackfillThumbOnDownload
	}
	return true
}

// Web 是本地面板配置。
type Web struct {
	// Port 监听端口，0 用 DefaultWebPort；被占用时仍会退回随机端口。
	Port int `toml:"port"`
}

// DefaultWebPort 是面板默认端口。
const DefaultWebPort = 8720

// DefaultLogLevel 是日志默认级别。
const DefaultLogLevel = "info"

// ListenPort 返回面板端口。
//
// 输入：无
// 输出：端口号，默认 DefaultWebPort，越界时同样回落默认值
// 预期：只用于 127.0.0.1 回环监听，端口冲突由调用方退回随机端口
func (w Web) ListenPort() int {
	if w.Port <= 0 || w.Port > 65535 {
		return DefaultWebPort
	}
	return w.Port
}

// Log 是日志配置。
type Log struct {
	Level      string `toml:"level"`
	File       string `toml:"file"`
	MaxSizeMB  int    `toml:"max_size_mb"`
	MaxBackups int    `toml:"max_backups"`
	MaxAgeDays int    `toml:"max_age_days"`
}

// Telegram 是账号与频道配置。
type Telegram struct {
	APIID        int    `toml:"api_id"`
	APIHashFile  string `toml:"api_hash_file"`
	BotTokenFile string `toml:"bot_token_file"`
	ChannelID    int64  `toml:"channel_id"`
	AccessHash   int64  `toml:"access_hash"`
	ChatID       int64  `toml:"chat_id"`
	// Proxy 是 SOCKS5 代理地址（host:port），空表示不启用。
	// 输入：配置里的 telegram.proxy；输出：无
	// 预期：设置为 127.0.0.1:7890 时 MTProto 的 TCP 由代理建立
	Proxy string `toml:"proxy"`
}

// 运行时默认值：配置缺省、面板展示、实际执行必须共用同一份数字。
const (
	// DefaultSyncSeconds 是自动增量同步的默认间隔秒数。
	DefaultSyncSeconds = 15
	// DefaultDownloadParallel 是下载并发连接数的默认值。
	// 单条 MTProto 连接吃不满带宽：第三方客户端对大文件会开到 8 条以上，
	// 上传分片与下载共用这个池子，8 是吞吐与占用的平衡点
	DefaultDownloadParallel = 8
	// DefaultReadChunkMB 是每次向上游取数的分片大小默认值（MB）。
	DefaultReadChunkMB = 8
	// DefaultUploadParallel 是上传并发分片数的默认值。
	DefaultUploadParallel = 4
)

// Mount 是挂载配置。
type Mount struct {
	// AutoSync 是自动增量同步开关：缺省（nil）视为开启，显式 false 关闭。
	AutoSync *bool `toml:"auto_sync"`
	// SyncSeconds 是托盘自动增量同步的间隔秒数：0 用 DefaultSyncSeconds，负数关闭。
	SyncSeconds int `toml:"sync_seconds"`
	// DownloadParallel 是下载并发连接数：0 用 DefaultDownloadParallel，范围 1..8。
	DownloadParallel int `toml:"download_parallel"`
	// ReadChunkMB 是每次向上游取数的分片大小（MB）：0 用 DefaultReadChunkMB，范围 1..64。
	ReadChunkMB int `toml:"read_chunk_mb"`
	// UploadParallel 是上传并发分片数：0 用 DefaultUploadParallel，范围 1..16。
	UploadParallel int `toml:"upload_parallel"`
}

// SyncOn 返回是否启用自动增量同步。
//
// 输入：无
// 输出：sync_seconds 非负且 auto_sync 未显式关闭时为 true
// 预期：面板开关与托盘共用这一判断；负数间隔仍然优先表示关闭
func (m Mount) SyncOn() bool {
	if m.SyncSeconds < 0 {
		return false
	}
	return m.AutoSync == nil || *m.AutoSync
}

// UploadParallelism 返回上传并发分片数。
//
// 输入：无
// 输出：并发数，默认 DefaultUploadParallel，夹在 1..16
// 预期：网络好的可以调大，慢网络调小；与下载并发独立
func (c Mount) UploadParallelism() int {
	n := c.UploadParallel
	if n <= 0 {
		return DefaultUploadParallel
	}
	if n > 16 {
		return 16
	}
	return n
}

// ReadChunk 返回读分片大小（字节）。
//
// 输入：无
// 输出：字节数，默认 DefaultReadChunkMB，夹在 1..64MB
// 预期：网络快的可以调大减少请求数，网络慢的调小降低等待
func (c Mount) ReadChunk() int64 {
	mb := c.ReadChunkMB
	if mb <= 0 {
		mb = DefaultReadChunkMB
	}
	if mb > 64 {
		mb = 64
	}
	return int64(mb) << 20
}

// DownloadConnections 返回下载连接数。
//
// 输入：无
// 输出：连接数，默认 DefaultDownloadParallel，夹在 1..16
// 预期：单条 MTProto 连接吃不满带宽，多条才有效；过多会互相挤占
func (m Mount) DownloadConnections() int {
	n := m.DownloadParallel
	if n <= 0 {
		return DefaultDownloadParallel
	}
	if n > 16 {
		return 16
	}
	return n
}

// Volume 是一个卷（一个频道）。
type Volume struct {
	Name    string `toml:"name"`
	ChatID  int64  `toml:"chat_id"`
	Enabled bool   `toml:"enabled"`
}

// Load 读取 TOML 配置。
//
// 输入：path 配置文件
// 输出：Config
// 预期：文件不存在或语法错误时返回 error
func Load(path string) (Config, error) {
	c := Config{BackfillThumbOnDownload: true}
	md, err := toml.DecodeFile(path, &c)
	if err != nil {
		return c, err
	}
	if md.IsDefined("notify", "notify_transfer_complete") && c.Notify.NotifyTransferComplete != nil {
		c.NotifyTransferComplete = *c.Notify.NotifyTransferComplete
	} else if md.IsDefined("notify_transfer_complete") {
		v := c.NotifyTransferComplete
		c.Notify.NotifyTransferComplete = &v
	}
	if md.IsDefined("notify", "notify_android_progress") && c.Notify.NotifyAndroidProgress != nil {
		c.NotifyAndroidProgress = *c.Notify.NotifyAndroidProgress
	} else if md.IsDefined("notify_android_progress") {
		v := c.NotifyAndroidProgress
		c.Notify.NotifyAndroidProgress = &v
	}
	switch {
	case md.IsDefined("downloads", "backfill_thumb_on_download") && c.Downloads.BackfillThumbOnDownload != nil:
		c.BackfillThumbOnDownload = *c.Downloads.BackfillThumbOnDownload
	case md.IsDefined("backfill_thumb_on_download"):
		v := c.BackfillThumbOnDownload
		c.Downloads.BackfillThumbOnDownload = &v
	default:
		v := true
		c.BackfillThumbOnDownload = true
		c.Downloads.BackfillThumbOnDownload = &v
	}
	return c, nil
}

// APIHash 读取 api_hash 文件内容。
func (c Config) APIHash() string { return readTrim(c.Telegram.APIHashFile) }

// BotToken 读取 bot token 文件内容。
func (c Config) BotToken() string { return readTrim(c.Telegram.BotTokenFile) }

func readTrim(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}
