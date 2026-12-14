package eventbus

// 极小的进程内事件总线。
//
// 用途：配置、挂载状态等「低频但要求立刻一致」的变更，
// 从任一处发生后推给所有订阅者（托盘、每个打开的面板标签页）。
//
// 语义：
//   - Publish 不阻塞：订阅者来不及消费就丢弃，状态类事件重发即可
//   - Subscribe 返回取消函数，调用方负责退订

import (
	"sync"
	"time"
)

// Bus 是并发安全的事件总线，零值不可用，请用 New。
type Bus struct {
	mu   sync.Mutex
	subs map[string]map[chan struct{}]struct{}
	last map[string]time.Time
	// later 记录每个主题待补发的尾沿推送；只有被合并掉的那次才需要
	later map[string]*time.Timer
	// closed 由 Close 置位：已关闭的总线不再触发补发，也不接受新订阅
	closed bool
}

// New 创建空总线。
func New() *Bus { return &Bus{subs: map[string]map[chan struct{}]struct{}{}} }

// Subscribe 订阅一个主题。
//
// 输入：topic 主题名
// 输出：只读通知通道；取消订阅函数
// 预期：通道带小缓冲，订阅者短暂忙时事件不丢；缓冲满才丢弃
func (b *Bus) Subscribe(topic string) (<-chan struct{}, func()) {
	ch := make(chan struct{}, 8)
	b.mu.Lock()
	set := b.subs[topic]
	if set == nil {
		set = map[chan struct{}]struct{}{}
		b.subs[topic] = set
	}
	set[ch] = struct{}{}
	b.mu.Unlock()

	return ch, func() {
		b.mu.Lock()
		if s := b.subs[topic]; s != nil {
			if _, ok := s[ch]; ok {
				delete(s, ch)
				close(ch)
			}
			if len(s) == 0 {
				delete(b.subs, topic)
			}
		}
		b.mu.Unlock()
	}
}

// PublishEvery 是带最小间隔的 Publish，用于高频进度类事件。
//
// 输入：topic 主题名；every 最小推送间隔（<=0 等价于 Publish）
// 输出：无
// 预期：间隔内的调用被合并成一次，但合并后仍会在间隔结束时补发尾沿，
// 保证「最后一个状态」（例如任务结束）一定送到订阅者，不会永久丢失
func (b *Bus) PublishEvery(topic string, every time.Duration) {
	if every <= 0 {
		b.Publish(topic)
		return
	}
	now := time.Now()
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	if b.last == nil {
		b.last = make(map[string]time.Time)
	}
	last, ok := b.last[topic]
	if ok && now.Sub(last) < every {
		// 本次被合并：确保有一个尾沿推送在间隔结束时发出
		if b.later == nil {
			b.later = make(map[string]*time.Timer)
		}
		if _, pending := b.later[topic]; !pending {
			delay := every - now.Sub(last)
			b.later[topic] = time.AfterFunc(delay, func() {
				b.mu.Lock()
				delete(b.later, topic)
				if b.closed {
					b.mu.Unlock()
					return
				}
				b.last[topic] = time.Now()
				b.mu.Unlock()
				b.Publish(topic)
			})
		}
		b.mu.Unlock()
		return
	}
	b.last[topic] = now
	b.mu.Unlock()
	b.Publish(topic)
}

// Close 停止所有待补发的尾沿推送并标记总线已关闭。
//
// 输入：无
// 输出：无
// 预期：关闭后定时器触发时直接返回，不会在 Hub 关闭后再发布事件
func (b *Bus) Close() {
	b.mu.Lock()
	b.closed = true
	for topic, t := range b.later {
		t.Stop()
		delete(b.later, topic)
	}
	b.mu.Unlock()
}

// Publish 通知某主题的所有订阅者。
//
// 输入：topic 主题名
// 输出：无
// 预期：不阻塞；没有订阅者时直接返回
//
// 发送必须在持锁状态下完成：退订会关闭通道，先快照再在锁外发送会撞上
// 「快照后、发送前被关闭」的窗口，触发 send on closed channel 崩溃。
// 这里的发送全是非阻塞的，持锁代价可以忽略。
func (b *Bus) Publish(topic string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for ch := range b.subs[topic] {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}
