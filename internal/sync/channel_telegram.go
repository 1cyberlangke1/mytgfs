package sync

// Telegram 侧的差异拉取：只取消息号，节点语义由本地索引解释。

import (
	"context"
	"fmt"
	"sync"

	"github.com/gotd/td/tg"

	"mytgfs/internal/channel"
	"mytgfs/internal/i18n"
	"mytgfs/internal/telegramstore"
)

// ChannelDiffAPI 是频道增量同步所需的最小 RPC 子集。
//
// 输入：解析频道、拉差异的参数
// 输出：Telegram 原始返回
// 预期：bot 会话满足；测试注入假实现即可覆盖全部差异分支
type ChannelDiffAPI interface {
	ChannelsGetChannels(ctx context.Context, id []tg.InputChannelClass) (tg.MessagesChatsClass, error)
	UpdatesGetChannelDifference(ctx context.Context, request *tg.UpdatesGetChannelDifferenceRequest) (tg.UpdatesChannelDifferenceClass, error)
}

// TelegramChannelDiffer 用 updates.getChannelDifference 拉频道差异。
//
// 文档：https://core.telegram.org/method/updates.getChannelDifference
// 该方法 both users and bots 可用，因此常规增量同步只需 bot 会话。
type TelegramChannelDiffer struct {
	API       ChannelDiffAPI
	ChannelID int64
	// Cache 可选：与 Store 共用频道 access_hash 本地缓存，冷启动零次 ChannelsGetChannels
	Cache telegramstore.ChannelCache

	mu      sync.Mutex
	channel *tg.Channel // bot 视角解析一次，含正确的 access_hash
}

// SetChannelCache 注入频道 access_hash 本地缓存；nil 表示不缓存。
func (d *TelegramChannelDiffer) SetChannelCache(c telegramstore.ChannelCache) {
	d.mu.Lock()
	d.Cache = c
	d.mu.Unlock()
}

// ChannelDifference 请求 pts 之后的频道差异。
//
// 输入：pts 本地游标；limit 单轮事件上限（普通客户端 10-100）
// 输出：差异（只有消息号）；error
// 预期：TooLong 时同样只给消息号，由上层决定整体重建
func (d *TelegramChannelDiffer) ChannelDifference(ctx context.Context, pts, limit int) (Difference, error) {
	ch, err := d.channelOf(ctx)
	if err != nil {
		return Difference{}, err
	}
	res, err := d.API.UpdatesGetChannelDifference(ctx, &tg.UpdatesGetChannelDifferenceRequest{
		Channel: &tg.InputChannel{ChannelID: ch.ID, AccessHash: ch.AccessHash},
		Filter:  &tg.ChannelMessagesFilter{},
		Pts:     pts,
		Limit:   limit,
	})
	if err != nil {
		// access_hash 与登录 session 绑定：换会话/频道迁移后旧值会一直失败。
		// 丢掉内存与持久化缓存重解析一次，而不是让增量同步僵到进程重启
		if !channel.IsStale(err) {
			return Difference{}, err
		}
		d.dropChannel(ctx)
		ch, cerr := d.channelOf(ctx)
		if cerr != nil {
			return Difference{}, cerr
		}
		res, err = d.API.UpdatesGetChannelDifference(ctx, &tg.UpdatesGetChannelDifferenceRequest{
			Channel: &tg.InputChannel{ChannelID: ch.ID, AccessHash: ch.AccessHash},
			Filter:  &tg.ChannelMessagesFilter{},
			Pts:     pts,
			Limit:   limit,
		})
		if err != nil {
			return Difference{}, err
		}
	}

	switch v := res.(type) {
	case *tg.UpdatesChannelDifferenceEmpty:
		return Difference{Pts: v.Pts, Final: true, Timeout: v.Timeout}, nil
	case *tg.UpdatesChannelDifference:
		changed, nodes := diffNodesOf(v.NewMessages, editedMessages(v.OtherUpdates))
		return Difference{
			Pts:         v.Pts,
			Final:       v.Final,
			MetaChanged: hasMetaChange(v.NewMessages, v.OtherUpdates),
			Changed:     changed,
			Deleted:     deletedIDs(v.OtherUpdates),
			Nodes:       nodes,
		}, nil
	case *tg.UpdatesChannelDifferenceTooLong:
		newPts := 0
		if dlg, ok := v.Dialog.(*tg.Dialog); ok {
			newPts = dlg.Pts
		}
		changed, nodes := diffNodesOf(v.Messages, nil)
		return Difference{
			Pts:         newPts,
			Final:       true,
			TooLong:     true,
			MetaChanged: true,
			Timeout:     v.Timeout,
			Changed:     changed,
			Nodes:       nodes,
		}, nil
	}
	return Difference{}, fmt.Errorf(i18n.T("err.unknown_diff_type"), res)
}

// dropChannel 清空内存与持久化缓存中的频道 access_hash。
func (d *TelegramChannelDiffer) dropChannel(ctx context.Context) {
	d.mu.Lock()
	d.channel = nil
	cache := d.Cache
	d.mu.Unlock()
	if cache != nil {
		_ = cache.DropAccessHash(context.WithoutCancel(ctx), d.ChannelID)
	}
}

// channelOf 解析并缓存 bot 视角的频道，优先复用 ChannelCache。
//
// 输入：ctx
// 输出：含 access_hash 的频道
// 预期：命中本地缓存时零次 ChannelsGetChannels；过期后由 dropChannel 清盘重试
func (d *TelegramChannelDiffer) channelOf(ctx context.Context) (*tg.Channel, error) {
	d.mu.Lock()
	if d.channel != nil {
		ch := d.channel
		d.mu.Unlock()
		return ch, nil
	}
	cache := d.Cache
	d.mu.Unlock()

	if cache != nil {
		if hash, ok, err := cache.LoadAccessHash(ctx, d.ChannelID); err == nil && ok && hash != 0 {
			ch := &tg.Channel{ID: d.ChannelID, AccessHash: hash}
			d.mu.Lock()
			if d.channel == nil {
				d.channel = ch
			}
			got := d.channel
			d.mu.Unlock()
			return got, nil
		}
	}

	res, err := d.API.ChannelsGetChannels(ctx, []tg.InputChannelClass{
		&tg.InputChannel{ChannelID: d.ChannelID, AccessHash: 0},
	})
	if err != nil {
		return nil, err
	}
	for _, c := range channel.ChatsOf(res) {
		if ch, ok := c.(*tg.Channel); ok {
			d.mu.Lock()
			d.channel = ch
			cache := d.Cache
			d.mu.Unlock()
			if cache != nil && ch.AccessHash != 0 {
				_ = cache.SaveAccessHash(context.WithoutCancel(ctx), d.ChannelID, ch.AccessHash)
			}
			return ch, nil
		}
	}
	return nil, ChannelUnavailableError{ChannelID: d.ChannelID}
}

// isMetaAction 判断消息是否为频道头像或标题变更服务消息。
func isMetaAction(mc tg.MessageClass) bool {
	svc, ok := mc.(*tg.MessageService)
	if !ok || svc == nil {
		return false
	}
	switch svc.Action.(type) {
	case *tg.MessageActionChatEditPhoto,
		*tg.MessageActionChatDeletePhoto,
		*tg.MessageActionChatEditTitle:
		return true
	}
	return false
}

// hasMetaChange 检查差异消息与更新流中是否包含频道头像/标题变更。
func hasMetaChange(msgs []tg.MessageClass, updates []tg.UpdateClass) bool {
	for _, mc := range msgs {
		if isMetaAction(mc) {
			return true
		}
	}
	for _, u := range updates {
		switch v := u.(type) {
		case *tg.UpdateNewChannelMessage:
			if isMetaAction(v.Message) {
				return true
			}
		case *tg.UpdateNewMessage:
			if isMetaAction(v.Message) {
				return true
			}
		case *tg.UpdateEditChannelMessage:
			if isMetaAction(v.Message) {
				return true
			}
		case *tg.UpdateEditMessage:
			if isMetaAction(v.Message) {
				return true
			}
		}
	}
	return false
}

// diffNodesOf 合并两批消息并直接解析节点内容，避免后续再按消息号逐条回查。
func diffNodesOf(primary, edited []tg.MessageClass) ([]int, map[int]telegramstore.NodeInfo) {
	seen := make(map[int]bool, len(primary)+len(edited))
	ids := make([]int, 0, len(primary)+len(edited))
	nodes := make(map[int]telegramstore.NodeInfo, len(primary)+len(edited))
	for _, list := range [][]tg.MessageClass{primary, edited} {
		for _, mc := range list {
			msg, ok := mc.(*tg.Message)
			if !ok || seen[msg.ID] {
				continue
			}
			seen[msg.ID] = true
			if info, ok := telegramstore.NodeOf(msg, msg.Message); ok {
				ids = append(ids, msg.ID)
				nodes[msg.ID] = info
			}
		}
	}
	return ids, nodes
}

// deletedIDs 收集差异里的删除事件。
//
// 输入：other_updates
// 输出：被删除的消息 ID
// 预期：兼容频道删除与普通删除两种更新
func deletedIDs(updates []tg.UpdateClass) []int {
	var ids []int
	for _, u := range updates {
		switch v := u.(type) {
		case *tg.UpdateDeleteChannelMessages:
			ids = append(ids, v.Messages...)
		case *tg.UpdateDeleteMessages:
			ids = append(ids, v.Messages...)
		}
	}
	return ids
}

// editedMessages 收集差异里的编辑事件携带的消息。
func editedMessages(updates []tg.UpdateClass) []tg.MessageClass {
	var msgs []tg.MessageClass
	for _, u := range updates {
		switch v := u.(type) {
		case *tg.UpdateEditChannelMessage:
			msgs = append(msgs, v.Message)
		case *tg.UpdateEditMessage:
			msgs = append(msgs, v.Message)
		}
	}
	return msgs
}
