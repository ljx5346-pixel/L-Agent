// 通用 TTL 缓存、额度共享缓存与模型目录缓存。
//
// 部分设计与实现翻译/借鉴自 JetHub（MIT License, Copyright (c) 2026 Jet）：
// ttl-cache.ts、balance-cache.ts。
package core

import (
	"context"
	"errors"
	"sync"
	"time"
)

// CacheEntry 表示缓存中的单条记录及其独立有效期。
type CacheEntry[V any] struct {
	Value     V
	UpdatedAt time.Time
	TTL       time.Duration
	Stale     bool
}

type cacheFlight[V any] struct {
	done chan struct{}
	val  V
	err  error
}

// TTLCache 是并发安全的泛型 TTL 缓存，支持按结果动态定 TTL、同键在飞去重与过期条目只读查看。
// 加载失败（返回 error）时不会写入缓存，且主动清理在飞状态避免固化错误。
type TTLCache[K comparable, V any] struct {
	defaultTTL time.Duration
	ttlFor     func(V) time.Duration
	now        func() time.Time

	mu       sync.Mutex
	entries  map[K]CacheEntry[V]
	inflight map[K]*cacheFlight[V]
}

// TTLCacheOptions 配置 TTLCache 行为。
type TTLCacheOptions[V any] struct {
	DefaultTTL time.Duration
	// TTLFor 可选，按加载结果返回该条目的有效期；返回 <=0 时回落到 DefaultTTL。
	TTLFor func(V) time.Duration
	Now    func() time.Time
}

// NewTTLCache 创建新的泛型 TTL 缓存实例。
func NewTTLCache[K comparable, V any](opts TTLCacheOptions[V]) *TTLCache[K, V] {
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	ttl := opts.DefaultTTL
	if ttl <= 0 {
		ttl = time.Minute
	}
	return &TTLCache[K, V]{
		defaultTTL: ttl,
		ttlFor:     opts.TTLFor,
		now:        nowFn,
		entries:    make(map[K]CacheEntry[V]),
		inflight:   make(map[K]*cacheFlight[V]),
	}
}

// Get 优先返回未过期缓存；未命中或 force=true 时调用 loader 并在飞去重。
// 若 ctx 被取消，仅取消当前等待者，不阻断其它并发等待同一 loader 的调用方。
func (c *TTLCache[K, V]) Get(ctx context.Context, key K, force bool, loader func(context.Context) (V, error)) (V, error) {
	if !force {
		if hit, ok := c.Peek(key); ok {
			return hit.Value, nil
		}
	}

	c.mu.Lock()
	if !force {
		if entry, ok := c.entries[key]; ok && c.now().Sub(entry.UpdatedAt) < entry.TTL {
			c.mu.Unlock()
			return entry.Value, nil
		}
	}
	if fl, ok := c.inflight[key]; ok {
		c.mu.Unlock()
		select {
		case <-fl.done:
			return fl.val, fl.err
		case <-ctx.Done():
			var zero V
			return zero, ctx.Err()
		}
	}
	fl := &cacheFlight[V]{done: make(chan struct{})}
	c.inflight[key] = fl
	c.mu.Unlock()

	go func() {
		defer close(fl.done)
		// 脱离单个调用方的取消信号，避免一个请求中止连带打死同键合并的其它等待者。
		loadCtx := context.WithoutCancel(ctx)
		val, err := loader(loadCtx)
		fl.val = val
		fl.err = err

		c.mu.Lock()
		delete(c.inflight, key)
		if err == nil {
			c.entries[key] = CacheEntry[V]{
				Value:     val,
				UpdatedAt: c.now(),
				TTL:       c.effectiveTTL(val),
			}
		}
		c.mu.Unlock()
	}()

	select {
	case <-fl.done:
		return fl.val, fl.err
	case <-ctx.Done():
		var zero V
		return zero, ctx.Err()
	}
}

// Peek 严格检查 TTL，命中未过期项返回 (entry, true)；过期项返回 false（不触发加载）。
func (c *TTLCache[K, V]) Peek(key K) (CacheEntry[V], bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok {
		return CacheEntry[V]{}, false
	}
	if c.now().Sub(entry.UpdatedAt) >= entry.TTL {
		return CacheEntry[V]{}, false
	}
	entry.Stale = false
	return entry, true
}

// PeekStale 返回缓存条目（无论新鲜或过期）并设置 Stale 标记，不丢弃条目，供陈旧兼顶使用。
func (c *TTLCache[K, V]) PeekStale(key K) (CacheEntry[V], bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok {
		return CacheEntry[V]{}, false
	}
	entry.Stale = c.now().Sub(entry.UpdatedAt) >= entry.TTL
	return entry, true
}

// Set 直接写入已知缓存值。
func (c *TTLCache[K, V]) Set(key K, value V) {
	c.mu.Lock()
	c.entries[key] = CacheEntry[V]{
		Value:     value,
		UpdatedAt: c.now(),
		TTL:       c.effectiveTTL(value),
	}
	c.mu.Unlock()
}

// Delete 删除指定键的缓存。
func (c *TTLCache[K, V]) Delete(key K) {
	c.mu.Lock()
	delete(c.entries, key)
	c.mu.Unlock()
}

// DeleteFunc 删除所有满足 pred 的键。
func (c *TTLCache[K, V]) DeleteFunc(pred func(K) bool) {
	c.mu.Lock()
	for k := range c.entries {
		if pred(k) {
			delete(c.entries, k)
		}
	}
	c.mu.Unlock()
}

// PurgeExpired 清理所有已过期的条目，返回清理数量。
func (c *TTLCache[K, V]) PurgeExpired() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	removed := 0
	for k, e := range c.entries {
		if now.Sub(e.UpdatedAt) >= e.TTL {
			delete(c.entries, k)
			removed++
		}
	}
	return removed
}

// Clear 清空全部缓存条目。
func (c *TTLCache[K, V]) Clear() {
	c.mu.Lock()
	clear(c.entries)
	c.mu.Unlock()
}

func (c *TTLCache[K, V]) effectiveTTL(v V) time.Duration {
	if c.ttlFor != nil {
		if d := c.ttlFor(v); d > 0 {
			return d
		}
	}
	return c.defaultTTL
}

// AccountCacheKey 以 (Provider, AccountID) 作为额度与模型缓存的复合键。
type AccountCacheKey struct {
	Provider  string
	AccountID string
}

// QuotaReading 表示额度缓存的一条读数（成功读数、失败短缓存读数或陈旧兼顶读数）。
type QuotaReading struct {
	Quota *QuotaInfo
	At    time.Time
	Err   string
	Stale bool
}

// QuotaCacheOptions 配置额度共享缓存的成功/失败/陈旧兼顶三档 TTL（对齐 JetHub balance-cache.ts）。
type QuotaCacheOptions struct {
	// SuccessTTL 成功读数有效期，默认 120s。
	SuccessTTL time.Duration
	// FailureTTL 失败读数短有效期，默认 15s，防止网络抖动被缓存过久或无限打上游。
	FailureTTL time.Duration
	// StaleTTL 陈旧兼顶最长有效时长，默认 15m，避免展示过旧余额。
	StaleTTL time.Duration
	Now      func() time.Time
}

// QuotaCache 是按 (provider, accountID) 共享的额度读数缓存：
// - 成功读数走 SuccessTTL（120s），失败读数走 FailureTTL（15s）；
// - 并发失败时通过独立的 lastSuccess 表保住上次成功读数，支持 GetWithStaleFallback 陈旧兼顶；
// - ctx 取消原样上抛，不写入失败读数。
type QuotaCache struct {
	cache      *TTLCache[AccountCacheKey, QuotaReading]
	staleTTL   time.Duration
	now        func() time.Time
	mu         sync.RWMutex
	lastSucces map[AccountCacheKey]QuotaReading
}

// NewQuotaCache 创建额度共享缓存。
func NewQuotaCache(opts QuotaCacheOptions) *QuotaCache {
	successTTL := opts.SuccessTTL
	if successTTL <= 0 {
		successTTL = 120 * time.Second
	}
	failureTTL := opts.FailureTTL
	if failureTTL <= 0 {
		failureTTL = 15 * time.Second
	}
	staleTTL := opts.StaleTTL
	if staleTTL <= 0 {
		staleTTL = 15 * time.Minute
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &QuotaCache{
		cache: NewTTLCache[AccountCacheKey, QuotaReading](TTLCacheOptions[QuotaReading]{
			DefaultTTL: successTTL,
			TTLFor: func(r QuotaReading) time.Duration {
				if r.Err != "" {
					return failureTTL
				}
				return successTTL
			},
			Now: nowFn,
		}),
		staleTTL:   staleTTL,
		now:        nowFn,
		lastSucces: make(map[AccountCacheKey]QuotaReading),
	}
}

// Get 读取或回源获取账号额度；失败以 QuotaReading.Err 形式短缓存，仅 ctx 取消原样返回 error。
func (q *QuotaCache) Get(
	ctx context.Context,
	provider, accountID string,
	force bool,
	fetch func(context.Context) (*QuotaInfo, error),
) (QuotaReading, error) {
	key := AccountCacheKey{Provider: provider, AccountID: accountID}
	reading, err := q.cache.Get(ctx, key, force, func(loadCtx context.Context) (QuotaReading, error) {
		at := q.now()
		info, fetchErr := fetch(loadCtx)
		if fetchErr != nil {
			if errors.Is(fetchErr, context.Canceled) || errors.Is(fetchErr, context.DeadlineExceeded) {
				return QuotaReading{}, fetchErr
			}
			return QuotaReading{At: at, Err: fetchErr.Error()}, nil
		}
		if info != nil {
			info.Normalize(at.UnixMilli())
		}
		okReading := QuotaReading{Quota: info, At: at}
		q.mu.Lock()
		q.lastSucces[key] = okReading
		q.mu.Unlock()
		return okReading, nil
	})
	if err != nil {
		return QuotaReading{}, err
	}
	return reading, nil
}

// GetWithStaleFallback 在回源失败且非强制刷新时，回落到 StaleTTL 内的上一次成功读数（并标 Stale=true）。
func (q *QuotaCache) GetWithStaleFallback(
	ctx context.Context,
	provider, accountID string,
	force bool,
	fetch func(context.Context) (*QuotaInfo, error),
) (QuotaReading, error) {
	reading, err := q.Get(ctx, provider, accountID, force, fetch)
	if err != nil {
		return QuotaReading{}, err
	}
	if reading.Err == "" || force {
		return reading, nil
	}
	key := AccountCacheKey{Provider: provider, AccountID: accountID}
	q.mu.RLock()
	prev, ok := q.lastSucces[key]
	q.mu.RUnlock()
	if !ok || prev.Quota == nil || q.now().Sub(prev.At) >= q.staleTTL {
		reading.Stale = true
		return reading, nil
	}
	return QuotaReading{
		Quota: prev.Quota,
		At:    prev.At,
		Err:   reading.Err,
		Stale: true,
	}, nil
}

// Write 写入已知成功额度读数（同时更新陈旧兼顶表）。
func (q *QuotaCache) Write(provider, accountID string, info *QuotaInfo) {
	if info == nil {
		return
	}
	at := q.now()
	info.Normalize(at.UnixMilli())
	r := QuotaReading{Quota: info, At: at}
	key := AccountCacheKey{Provider: provider, AccountID: accountID}
	q.cache.Set(key, r)
	q.mu.Lock()
	q.lastSucces[key] = r
	q.mu.Unlock()
}

// Peek 只读查看当前未过期额度读数。
func (q *QuotaCache) Peek(provider, accountID string) (QuotaReading, bool) {
	entry, ok := q.cache.Peek(AccountCacheKey{Provider: provider, AccountID: accountID})
	if !ok {
		return QuotaReading{}, false
	}
	return entry.Value, true
}

// InvalidateAccount 清除单个账号的额度缓存与陈旧兼顶记录。
// 凭据续期、领取积分等会让余额读数过期的动作后调用。
func (q *QuotaCache) InvalidateAccount(provider, accountID string) {
	key := AccountCacheKey{Provider: provider, AccountID: accountID}
	q.cache.Delete(key)
	q.mu.Lock()
	delete(q.lastSucces, key)
	q.mu.Unlock()
}

// Clear 清除指定渠道（provider 为空时清除全部）的额度缓存与陈旧兼顶记录。
func (q *QuotaCache) Clear(provider string) {
	if provider == "" {
		q.cache.Clear()
		q.mu.Lock()
		clear(q.lastSucces)
		q.mu.Unlock()
		return
	}
	q.cache.DeleteFunc(func(k AccountCacheKey) bool { return k.Provider == provider })
	q.mu.Lock()
	for k := range q.lastSucces {
		if k.Provider == provider {
			delete(q.lastSucces, k)
		}
	}
	q.mu.Unlock()
}

// ModelCatalogCache 按 (provider, accountID) 缓存模型目录，减少频繁探测远端目录接口。
type ModelCatalogCache struct {
	cache *TTLCache[AccountCacheKey, []ModelInfo]
}

// NewModelCatalogCache 创建模型目录 TTL 缓存；ttl 非正数时默认 5 分钟。
func NewModelCatalogCache(ttl time.Duration) *ModelCatalogCache {
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	return &ModelCatalogCache{
		cache: NewTTLCache[AccountCacheKey, []ModelInfo](TTLCacheOptions[[]ModelInfo]{
			DefaultTTL: ttl,
		}),
	}
}

// Get 获取或加载模型目录，返回切片副本避免调用方原地修改污染缓存。
func (m *ModelCatalogCache) Get(
	ctx context.Context,
	provider, accountID string,
	force bool,
	fetch func(context.Context) ([]ModelInfo, error),
) ([]ModelInfo, error) {
	list, err := m.cache.Get(ctx, AccountCacheKey{Provider: provider, AccountID: accountID}, force, fetch)
	if err != nil {
		return nil, err
	}
	out := make([]ModelInfo, len(list))
	copy(out, list)
	return out, nil
}

// Set 写入模型目录缓存副本。
func (m *ModelCatalogCache) Set(provider, accountID string, models []ModelInfo) {
	cp := make([]ModelInfo, len(models))
	copy(cp, models)
	m.cache.Set(AccountCacheKey{Provider: provider, AccountID: accountID}, cp)
}

// InvalidateAccount 清除单个账号的模型目录缓存。
func (m *ModelCatalogCache) InvalidateAccount(provider, accountID string) {
	m.cache.Delete(AccountCacheKey{Provider: provider, AccountID: accountID})
}

// InvalidateProvider 清除指定渠道（为空时清除全部）的模型目录缓存。
func (m *ModelCatalogCache) InvalidateProvider(provider string) {
	if provider == "" {
		m.cache.Clear()
		return
	}
	m.cache.DeleteFunc(func(k AccountCacheKey) bool { return k.Provider == provider })
}
