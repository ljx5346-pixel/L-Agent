// Package bus 提供进程内发布-订阅事件总线。
package bus

import (
	"encoding/json"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
)

// subscriberBuffer 是单订阅者缓冲上限（按 M0 技术方案 2.3 节），满时关闭订阅并标记溢出。
const subscriberBuffer = 256

// Bus 是进程内事件总线接口，并发安全。
type Bus interface {
	// Publish 把 data 序列化为 JSON 并向匹配的订阅者投递，事件 Seq 全局单调递增。
	Publish(topic string, data any)
	// Subscribe 订阅指定主题；topics 为空或包含 "*" 时订阅全部主题。
	Subscribe(topics []string) *Subscription
}

// Subscription 表示一次事件订阅；调用方不再需要时必须调用 Cancel 释放资源。
type Subscription struct {
	ch         chan api.Event
	cancel     func()
	overflowed atomic.Bool
}

// Events 返回事件只读通道；取消订阅或缓冲满溢出时关闭。
func (s *Subscription) Events() <-chan api.Event { return s.ch }

// Cancel 取消订阅并关闭事件通道，重复调用安全。
func (s *Subscription) Cancel() { s.cancel() }

// Overflowed 报告该订阅是否因缓冲满而被总线关闭。
func (s *Subscription) Overflowed() bool { return s.overflowed.Load() }

type subscriber struct {
	sub    *Subscription
	all    bool
	topics map[string]struct{}
	closed bool
}

func (s *subscriber) match(topic string) bool {
	if s.all {
		return true
	}
	_, ok := s.topics[topic]
	return ok
}

type memoryBus struct {
	mu   sync.Mutex
	seq  uint64
	subs map[*subscriber]struct{}
}

// New 创建基于内存的 Bus 实例。
func New() Bus {
	return &memoryBus{
		subs: make(map[*subscriber]struct{}),
	}
}

func (b *memoryBus) Publish(topic string, data any) {
	var raw json.RawMessage
	if data == nil {
		raw = json.RawMessage("null")
	} else {
		encoded, err := json.Marshal(data)
		if err != nil {
			// 无法序列化的数据直接丢弃，避免向 RPC 层投递非法 JSON 导致下游编码失败。
			return
		}
		raw = encoded
	}

	// Seq 分配与通道投递在同一把锁内完成，保证所有订阅者收到的事件序号严格递增，且不会向已关闭通道写入。
	b.mu.Lock()
	defer b.mu.Unlock()

	b.seq++
	ev := api.Event{
		Topic: topic,
		Seq:   b.seq,
		Data:  raw,
	}

	for s := range b.subs {
		if !s.match(topic) {
			continue
		}
		select {
		case s.sub.ch <- ev:
		default:
			s.sub.overflowed.Store(true)
			s.closed = true
			delete(b.subs, s)
			close(s.sub.ch)
		}
	}
}

func (b *memoryBus) Subscribe(topics []string) *Subscription {
	all := len(topics) == 0 || slices.Contains(topics, "*")
	var topicSet map[string]struct{}
	if !all {
		topicSet = make(map[string]struct{}, len(topics))
		for _, t := range topics {
			topicSet[t] = struct{}{}
		}
	}

	sub := &Subscription{
		ch: make(chan api.Event, subscriberBuffer),
	}
	entry := &subscriber{
		sub:    sub,
		all:    all,
		topics: topicSet,
	}
	sub.cancel = func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if entry.closed {
			return
		}
		entry.closed = true
		delete(b.subs, entry)
		close(sub.ch)
	}

	b.mu.Lock()
	b.subs[entry] = struct{}{}
	b.mu.Unlock()

	return sub
}
