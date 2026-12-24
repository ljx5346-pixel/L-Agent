// 会话亲和与按当日负载溢出均衡。
//
// 翻译/借鉴自 JetHub（MIT License, Copyright (c) 2026 Jet）的 src/session-balance.ts：
// 基于 sessionKey 的 SHA-256 rendezvous 哈希把同一会话稳定落到同一健康账号，
// 单账号当日请求数达到阈值（默认 300）时整组沉底，让长会话自动溢出到其他账号。
package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strings"
	"sync"
	"time"
)

// DefaultOverflowRequests 是单账号当日请求数的缺省溢出阈值。
const DefaultOverflowRequests = 300

// sessionKeyCtxKey 是会话键在 context 中的键。
type sessionKeyCtxKey struct{}

// WithSessionKey 把会话标识挂到 ctx 上，供账号池选号做会话亲和与负载溢出。
func WithSessionKey(ctx context.Context, key string) context.Context {
	key = strings.TrimSpace(key)
	if key == "" {
		return ctx
	}
	return context.WithValue(ctx, sessionKeyCtxKey{}, key)
}

// SessionKeyFrom 取出 ctx 上的会话标识；未登记时返回空串。
func SessionKeyFrom(ctx context.Context) string {
	key, _ := ctx.Value(sessionKeyCtxKey{}).(string)
	return key
}

// SessionAccountScore 计算 (scope, sessionID, accountID) 的稳定 SHA-256 十六进制分数。
func SessionAccountScore(scope, sessionID, accountID string) string {
	sum := sha256.Sum256([]byte(scope + "\x00" + sessionID + "\x00" + accountID))
	return hex.EncodeToString(sum[:])
}

// RankAccountsBySession 按 sessionID 对账号做 rendezvous 哈希排序（分数从高到低）。
// 返回新切片，不修改入参；相同输入跨进程、跨重启结果稳定。
func RankAccountsBySession[T any](accounts []T, idOf func(T) string, sessionID, scope string) []T {
	type scored struct {
		item  T
		id    string
		score string
	}
	list := make([]scored, 0, len(accounts))
	for _, acc := range accounts {
		id := idOf(acc)
		list = append(list, scored{item: acc, id: id, score: SessionAccountScore(scope, sessionID, id)})
	}
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].score != list[j].score {
			return list[i].score > list[j].score
		}
		return list[i].id < list[j].id
	})
	out := make([]T, 0, len(list))
	for _, entry := range list {
		out = append(out, entry.item)
	}
	return out
}

// RankIDsBySessionWithOverflow 返回按会话亲和与负载溢出排好的账号 ID 顺序。
// 超阈值账号整组沉到最后；全员超载时退回纯哈希序。
func RankIDsBySessionWithOverflow(ids []string, sessionID, scope string, loads map[string]int, threshold int) []string {
	ranked := RankAccountsBySession(ids, func(id string) string { return id }, sessionID, scope)
	if threshold <= 0 {
		return ranked
	}
	fresh := make([]string, 0, len(ranked))
	overflowed := make([]string, 0, len(ranked))
	for _, id := range ranked {
		load := loads[id]
		if load <= 0 {
			load = 0
		}
		if load < threshold {
			fresh = append(fresh, id)
		} else {
			overflowed = append(overflowed, id)
		}
	}
	if len(fresh) == 0 || len(overflowed) == 0 {
		return ranked
	}
	return append(fresh, overflowed...)
}

// SessionBalancer 维护会话均衡开关、溢出阈值与进程内当日请求计数。
// 计数按 UTC+8 日界归零，不落盘；选号路径零网络请求。
type SessionBalancer struct {
	mu        sync.Mutex
	enabled   bool
	threshold int
	now       func() time.Time
	counts    map[string]int // UTC+8 day + provider + accountID -> requests
}

// NewSessionBalancer 创建默认开启、溢出阈值 300 的会话均衡器。
func NewSessionBalancer() *SessionBalancer {
	return &SessionBalancer{
		enabled:   true,
		threshold: DefaultOverflowRequests,
		now:       time.Now,
		counts:    make(map[string]int),
	}
}

// SetEnabled 切换会话均衡总开关。
func (b *SessionBalancer) SetEnabled(enabled bool) {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.enabled = enabled
	b.mu.Unlock()
}

// Enabled 报告会话均衡是否启用。
func (b *SessionBalancer) Enabled() bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.enabled
}

// SetOverflowThreshold 设置单账号当日请求数溢出阈值；0 表示关闭溢出均衡。
func (b *SessionBalancer) SetOverflowThreshold(threshold int) {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.threshold = threshold
	b.mu.Unlock()
}

// OverflowThreshold 返回当前溢出阈值。
func (b *SessionBalancer) OverflowThreshold() int {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.threshold
}

func utc8DayKey(t time.Time) string {
	return t.UTC().Add(8 * time.Hour).Format(time.DateOnly)
}

func (b *SessionBalancer) countKey(day, provider, accountID string) string {
	return day + "\x00" + provider + "\x00" + accountID
}

// LoadIndex 返回指定渠道今天的账号请求数索引（UTC+8 日界）。
func (b *SessionBalancer) LoadIndex(provider string) map[string]int {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	day := utc8DayKey(b.now())
	prefix := day + "\x00" + provider + "\x00"
	out := make(map[string]int)
	for key, n := range b.counts {
		if strings.HasPrefix(key, prefix) {
			out[strings.TrimPrefix(key, prefix)] = n
		}
	}
	return out
}

// NoteRequest 记录指定账号发生了一次请求；仅对实际会话选号调用。
func (b *SessionBalancer) NoteRequest(provider, accountID string) {
	if b == nil || provider == "" || accountID == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	day := utc8DayKey(b.now())
	b.counts[b.countKey(day, provider, accountID)]++
	// 顺手丢弃非当天的旧计数，避免长驻进程无限增长。
	for key := range b.counts {
		if !strings.HasPrefix(key, day+"\x00") {
			delete(b.counts, key)
		}
	}
}

// OrderAccountIDs 返回按会话亲和与负载溢出排好的账号 ID 顺序。
func (b *SessionBalancer) OrderAccountIDs(provider, sessionKey string, ids []string) []string {
	if b == nil || sessionKey == "" || len(ids) == 0 {
		return append([]string(nil), ids...)
	}
	b.mu.Lock()
	enabled := b.enabled
	threshold := b.threshold
	b.mu.Unlock()
	if !enabled {
		return append([]string(nil), ids...)
	}
	return RankIDsBySessionWithOverflow(ids, sessionKey, provider, b.LoadIndex(provider), threshold)
}

// UTC8DateString 返回给定时刻的 UTC+8 日期字符串（YYYY-MM-DD）。
func UTC8DateString(now time.Time) string {
	return now.UTC().Add(8 * time.Hour).Format(time.DateOnly)
}

// NextUTC8DayStart 返回给定时刻之后的下一个 UTC+8 零点。
func NextUTC8DayStart(now time.Time) time.Time {
	zone := time.FixedZone("UTC+8", 8*60*60)
	local := now.In(zone)
	next := time.Date(local.Year(), local.Month(), local.Day()+1, 0, 0, 0, 0, zone)
	return next
}
