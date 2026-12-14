package trayapp

// 托盘主管进程：挂载卷、自动增量同步、按需开关 Web 面板、托盘菜单。
//
// 这个包不依赖命令行参数解析，方便 CLI 的 `tray` 子命令和
// GUI 子系统的 `mytgfs-tray.exe` 共用同一套逻辑。

import (
	"context"
	"reflect"
	"sync"
	"time"

	"mytgfs/internal/config"
	"mytgfs/internal/index"
	"mytgfs/internal/logging"
	"mytgfs/internal/push"
	tgsync "mytgfs/internal/sync"
	"mytgfs/internal/telegramstore"
)

// DefaultMaxSyncInterval 是空差量指数退避与隐藏窗口降频的默认上限。
const DefaultMaxSyncInterval = 180 * time.Second

// AutoSyncOptions 控制自动增量同步的空差量退避、隐藏降频与外部唤醒。
type AutoSyncOptions struct {
	// MaxInterval 是退避上限与窗口隐藏时的长间隔；<=0 默认取 DefaultMaxSyncInterval。
	MaxInterval time.Duration
	// IsHidden 返回主窗口是否隐藏或处于后台；为 true 时直接使用长间隔。
	IsHidden func() bool
	// Wake 收到信号时立即复位退避计数并唤醒下一轮同步。
	Wake <-chan struct{}
}

// IsVolumeGone 判断同步错误是否表示卷的频道已经不可用。
//
// 输入：任意 error
// 输出：true 表示频道被删/被踢/已迁移，重试不会好转
// 预期：调用方据此把卷从配置与运行时摘掉，避免面板一直显示不同步
func IsVolumeGone(err error) bool {
	return telegramstore.IsChannelGone(err) || tgsync.IsChannelUnavailable(err)
}

func SyncInterval(seconds int) time.Duration {
	switch {
	case seconds < 0:
		return 0
	case seconds == 0:
		return config.DefaultSyncSeconds * time.Second
	default:
		return time.Duration(seconds) * time.Second
	}
}

// StatusNotifier 把自动同步的变更转成 status 事件，面板据此刷新。
//
// 输入：events 推送通道；nil 时返回 nil
// 输出：AutoSyncWhile 的 notify 回调
// 预期：调用方只在真有变化时回调；回调到达就推送，包括只有封面变化（空列表）
func StatusNotifier(events push.Events) func(changed, removed []string) {
	if events == nil {
		return nil
	}
	return func(changed, removed []string) {
		events.Publish(push.TopicStatus)
	}
}

// SyncEnabled 返回一个读取配置文件的自动同步判断。
//
// 输入：cfgPath 配置文件；fallback 读失败时沿用的启动状态
// 输出：每次调用都重新读取 mount.auto_sync / mount.sync_seconds
// 预期：面板改设置后下一轮同步即生效，不需要重启桌面壳
func SyncEnabled(cfgPath string, fallback bool) func() bool {
	return func() bool {
		cur, err := config.Load(cfgPath)
		if err != nil {
			return fallback
		}
		return cur.Mount.SyncOn()
	}
}

// SyncEnabledFrom 优先读内存中的配置快照（如 appRoot.Config），避免每轮同步重复读盘。
func SyncEnabledFrom(cfgFn func() config.Config) func() bool {
	if cfgFn == nil {
		return func() bool { return true }
	}
	return func() bool {
		return cfgFn().Mount.SyncOn()
	}
}

// coverInvalidator 是可失效头像元数据缓存的节点源（*telegramstore.Store 实现）。
type coverInvalidator interface {
	InvalidateCover()
}

// nextSyncInterval 计算下一轮同步的等待时长：
//   - 窗口隐藏/退后台：直接使用长间隔 maxWait
//   - 前台空差量：按 2^emptyStreak 指数退避，封顶 maxWait（如 15s -> 30s -> 60s -> 120s -> 180s）
//   - 始终不低于服务端返回的 serverTimeout
func nextSyncInterval(base, maxWait time.Duration, emptyStreak int, hidden bool, serverTimeout time.Duration) time.Duration {
	if base <= 0 {
		base = time.Duration(config.DefaultSyncSeconds) * time.Second
	}
	if maxWait <= 0 {
		maxWait = max(DefaultMaxSyncInterval, base)
	} else if maxWait < base {
		maxWait = base
	}
	wait := base
	if hidden {
		wait = maxWait
	} else if emptyStreak > 0 {
		for i := 0; i < emptyStreak && wait < maxWait; i++ {
			wait *= 2
			if wait >= maxWait {
				wait = maxWait
				break
			}
		}
	}
	if serverTimeout > wait {
		wait = serverTimeout
	}
	return wait
}

// shouldInvalidateCover 判断本轮同步结果是否需要失效频道封面缓存。
// 仅当差异过大（TooLong/Truncated）、结果显式标记频道资料变化，或纯非文件 pts 推进时才失效，
// 避免普通文件上传/删除触发无谓的封面重拉。
func shouldInvalidateCover(res tgsync.ChannelSyncResult) bool {
	if res.Truncated {
		return true
	}
	if v, ok := extractProfileChanged(res); ok {
		return v
	}
	return res.PtsMoved && res.Pulled == 0 && res.Deleted == 0
}

func extractProfileChanged(res any) (bool, bool) {
	if p, ok := res.(interface{ ProfileChanged() bool }); ok {
		return p.ProfileChanged(), true
	}
	if p, ok := res.(interface{ ChannelProfileChanged() bool }); ok {
		return p.ChannelProfileChanged(), true
	}
	rv := reflect.ValueOf(res)
	if rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return false, false
		}
		rv = rv.Elem()
	}
	if rv.Kind() != reflect.Struct {
		return false, false
	}
	for _, field := range []string{"ProfileChanged", "ChannelProfileChanged"} {
		f := rv.FieldByName(field)
		if f.IsValid() && f.Kind() == reflect.Bool {
			return f.Bool(), true
		}
	}
	return false, false
}

// syncResultTimeout 提取服务端建议的最小轮询间隔（若同步结果携带 Timeout）。
func syncResultTimeout(res any) time.Duration {
	if t, ok := res.(interface{ SyncTimeout() time.Duration }); ok {
		return t.SyncTimeout()
	}
	if t, ok := res.(interface{ TimeoutSeconds() int }); ok {
		if sec := t.TimeoutSeconds(); sec > 0 {
			return time.Duration(sec) * time.Second
		}
	}
	rv := reflect.ValueOf(res)
	if rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return 0
		}
		rv = rv.Elem()
	}
	if rv.Kind() != reflect.Struct {
		return 0
	}
	f := rv.FieldByName("Timeout")
	if !f.IsValid() {
		return 0
	}
	if f.Type() == reflect.TypeOf(time.Duration(0)) {
		return time.Duration(f.Int())
	}
	switch f.Kind() {
	case reflect.Int, reflect.Int32, reflect.Int64:
		if sec := f.Int(); sec > 0 {
			return time.Duration(sec) * time.Second
		}
	}
	return 0
}

// AutoSyncWhile 周期性把频道差异应用进索引并通知挂载点刷新。
// 每轮先问 enabled：返回 false 时跳过本轮（只等下一个间隔）。
// onPtsMoved 在本轮需要失效频道资料/封面缓存时调用。
// onGone 在频道被删/被踢这类不可恢复错误时调用一次，调用后本循环退出。
func AutoSyncWhile(ctx context.Context, notify func(changed, removed []string), idx *index.Index, d tgsync.ChannelDiffer, st tgsync.NodeSource, interval time.Duration, mu *sync.Mutex, enabled func() bool, onPtsMoved func(), onGone func(error)) {
	AutoSyncWithOptions(ctx, notify, idx, d, st, interval, mu, enabled, onPtsMoved, onGone, AutoSyncOptions{})
}

// AutoSyncWithOptions 在 AutoSyncWhile 基础上支持空差量指数退避、窗口隐藏降频与外部立即唤醒。
func AutoSyncWithOptions(ctx context.Context, notify func(changed, removed []string), idx *index.Index, d tgsync.ChannelDiffer, st tgsync.NodeSource, interval time.Duration, mu *sync.Mutex, enabled func() bool, onPtsMoved func(), onGone func(error), opts AutoSyncOptions) {
	if interval <= 0 {
		// 导出函数自己兜住非法间隔
		interval = time.Minute
	}
	syncOnce := func() (tgsync.ChannelSyncResult, error) {
		if mu != nil {
			mu.Lock()
			defer mu.Unlock()
		}
		return tgsync.SyncChannel(ctx, idx, d, st, 100)
	}
	emptyStreak := 0
	for {
		var serverTimeout time.Duration
		if enabled == nil || enabled() {
			res, err := syncOnce()
			if ctx.Err() != nil {
				return
			}
			switch {
			case err != nil:
				// 频道被删/被踢这类错误重试不会好转：交给上层摘卷后退出，
				// 否则面板会一直显示这个卷「不同步」却给不出原因
				if onGone != nil && IsVolumeGone(err) {
					onGone(err)
					return
				}
				logging.Warn("log.autosync_failed", err)
				emptyStreak++
			default:
				serverTimeout = syncResultTimeout(res)
				hasFileChange := res.Pulled > 0 || res.Deleted > 0
				if hasFileChange && notify != nil {
					notify(res.Changed, res.Removed)
				}
				if shouldInvalidateCover(res) {
					if cw, ok := st.(coverInvalidator); ok {
						cw.InvalidateCover()
					}
					if onPtsMoved != nil {
						onPtsMoved()
					}
					if !hasFileChange && notify != nil {
						notify(nil, nil)
					}
				}
				if hasFileChange || res.PtsMoved || res.Truncated {
					emptyStreak = 0
				} else {
					emptyStreak++
				}
			}
		} else {
			// 自动同步关闭时保持基础轮询间隔，重新打开后可尽快响应
			emptyStreak = 0
		}

		hidden := opts.IsHidden != nil && opts.IsHidden()
		wait := nextSyncInterval(interval, opts.MaxInterval, emptyStreak, hidden, serverTimeout)
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-opts.Wake:
			timer.Stop()
			emptyStreak = 0
		case <-timer.C:
		}
	}
}
