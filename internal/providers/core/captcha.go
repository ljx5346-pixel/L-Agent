// 通用验证码池与失败指数退避。
//
// 部分设计与实现翻译/借鉴自 JetHub（MIT License, Copyright (c) 2026 Jet）：
// captcha-pool.ts、captcha-backoff.ts。
package core

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// 验证码池与退避的缺省参数，对齐 JetHub captcha-pool.ts / captcha-backoff.ts。
const (
	// DefaultCaptchaTTL 预取验证码项默认存活 30 秒，保守避开上游 60~120 秒失效窗口。
	DefaultCaptchaTTL = 30 * time.Second
	// DefaultCaptchaBackoffThreshold 连续产出失败 3 次后进入指数冷却。
	DefaultCaptchaBackoffThreshold = 3
	// DefaultCaptchaBackoffBase 首次冷却 1 分钟，随后翻倍。
	DefaultCaptchaBackoffBase = time.Minute
	// DefaultCaptchaBackoffMax 冷却上限 30 分钟，避免永久锁死。
	DefaultCaptchaBackoffMax = 30 * time.Minute
)

// CaptchaKey 按「验证码类型 + 业务键」隔离缓存与退避状态。
type CaptchaKey struct {
	Type string
	Key  string
}

// CaptchaCooldownError 表示当前处于验证码产出冷却闸门内，本次并未发起真实产出。
// 单独区分该错误类型（对齐 JetHub captcha-backoff.ts）：冷却期被拒绝不得再次计入失败次数，
// 否则重复请求会把 1 分钟冷静期自我放大为 30 分钟。
type CaptchaCooldownError struct {
	Kind      string
	Key       string
	Remaining time.Duration
}

func (e *CaptchaCooldownError) Error() string {
	return fmt.Sprintf("captcha(%s/%s) 处于失败冷却中，剩余 %s", e.Kind, e.Key, formatDurationZh(e.Remaining))
}

// IsCaptchaCooldownError 判断错误是否为冷却闸门拒绝。
func IsCaptchaCooldownError(err error) bool {
	var ce *CaptchaCooldownError
	return errors.As(err, &ce)
}

// CaptchaBackoffOptions 配置验证码失败退避器。
type CaptchaBackoffOptions struct {
	Threshold int
	BaseDelay time.Duration
	MaxDelay  time.Duration
	Enabled   *bool
	Now       func() time.Time
}

// CaptchaBackoff 记录连续失败次数并在达到阈值后施加指数退避冷却。
type CaptchaBackoff struct {
	threshold int
	baseDelay time.Duration
	maxDelay  time.Duration
	enabled   bool
	now       func() time.Time

	mu     sync.Mutex
	streak int
	until  time.Time
}

// NewCaptchaBackoff 创建验证码失败退避器。
func NewCaptchaBackoff(opts CaptchaBackoffOptions) *CaptchaBackoff {
	threshold := opts.Threshold
	if threshold <= 0 {
		threshold = DefaultCaptchaBackoffThreshold
	}
	base := opts.BaseDelay
	if base <= 0 {
		base = DefaultCaptchaBackoffBase
	}
	maxDelay := opts.MaxDelay
	if maxDelay <= 0 {
		maxDelay = DefaultCaptchaBackoffMax
	}
	if maxDelay < base {
		maxDelay = base
	}
	enabled := true
	if opts.Enabled != nil {
		enabled = *opts.Enabled
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &CaptchaBackoff{
		threshold: threshold,
		baseDelay: base,
		maxDelay:  maxDelay,
		enabled:   enabled,
		now:       nowFn,
	}
}

// Remaining 返回距离冷却结束还需等待的时间；<=0 表示当前允许发起产出。
// 到点后自动清零截止时刻，但保留 streak（与 JetHub 一致，使后续连续失败仍维持指数增长）。
func (b *CaptchaBackoff) Remaining() time.Duration {
	if !b.enabled {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.until.IsZero() {
		return 0
	}
	rem := b.until.Sub(b.now())
	if rem <= 0 {
		b.until = time.Time{}
		return 0
	}
	return rem
}

// FailureStreak 返回当前连续失败次数。
func (b *CaptchaBackoff) FailureStreak() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.streak
}

// NoteSuccess 记一次成功产出，清零连续失败次数与冷却期。
func (b *CaptchaBackoff) NoteSuccess() {
	b.mu.Lock()
	b.streak = 0
	b.until = time.Time{}
	b.mu.Unlock()
}

// NoteFailure 记一次真实产出失败；达到阈值时进入或延长指数冷却并返回冷却截止时间。
func (b *CaptchaBackoff) NoteFailure() time.Time {
	if !b.enabled {
		return time.Time{}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.streak++
	if b.streak < b.threshold {
		return time.Time{}
	}
	steps := b.streak - b.threshold
	cooldown := b.baseDelay
	for i := 0; i < steps; i++ {
		cooldown *= 2
		if cooldown >= b.maxDelay {
			cooldown = b.maxDelay
			break
		}
	}
	b.until = b.now().Add(cooldown)
	return b.until
}

// Reset 重置全部退避状态。
func (b *CaptchaBackoff) Reset() {
	b.mu.Lock()
	b.streak = 0
	b.until = time.Time{}
	b.mu.Unlock()
}

type pooledCaptcha struct {
	token     string
	createdAt time.Time
	expiresAt time.Time
}

// CaptchaPoolOptions 配置通用验证码池。
type CaptchaPoolOptions struct {
	DefaultTTL time.Duration
	// MaxPerKey 每个 (Type, Key) 槽位最多缓存的未使用验证码数量，默认 1（对齐 JetHub）。
	MaxPerKey int
	// PrefetchEnabled 是否在 Take 后自动触发后台补池，默认 false（保守避免额外消耗设备信誉）。
	PrefetchEnabled bool
	Backoff         CaptchaBackoffOptions
	// Validate 可选合法性校验，入池与出池前都会检查，拒绝降级产物。
	Validate func(kind, key, token string) bool
	Now      func() time.Time
}

// CaptchaPool 是按 (类型, key) 管理的通用验证码池：
// - 一次性消费：Take 取走即移除，绝不复用已用过的验证码参数；
// - 过期淘汰：读写时自动丢弃过期项，并支持显式 PurgeExpired；
// - 失败退避：按 (类型, key) 独立计数与指数冷却，跳过冷却闸门自身错误以免自我放大。
type CaptchaPool struct {
	defaultTTL      time.Duration
	maxPerKey       int
	prefetchEnabled bool
	backoffOpts     CaptchaBackoffOptions
	validate        func(kind, key, token string) bool
	now             func() time.Time

	mu          sync.Mutex
	items       map[CaptchaKey][]pooledCaptcha
	backoffs    map[CaptchaKey]*CaptchaBackoff
	prefetching map[CaptchaKey]bool
}

// NewCaptchaPool 创建通用验证码池。
func NewCaptchaPool(opts CaptchaPoolOptions) *CaptchaPool {
	ttl := opts.DefaultTTL
	if ttl <= 0 {
		ttl = DefaultCaptchaTTL
	}
	maxPerKey := opts.MaxPerKey
	if maxPerKey <= 0 {
		maxPerKey = 1
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	bOpts := opts.Backoff
	if bOpts.Now == nil {
		bOpts.Now = nowFn
	}
	return &CaptchaPool{
		defaultTTL:      ttl,
		maxPerKey:       maxPerKey,
		prefetchEnabled: opts.PrefetchEnabled,
		backoffOpts:     bOpts,
		validate:        opts.Validate,
		now:             nowFn,
		items:           make(map[CaptchaKey][]pooledCaptcha),
		backoffs:        make(map[CaptchaKey]*CaptchaBackoff),
		prefetching:     make(map[CaptchaKey]bool),
	}
}

// Put 将一条尚未使用的验证码参数写入指定 (kind, key) 槽位。
// 若校验未通过则丢弃并返回 false；超出槽位容量时淘汰最旧项。
func (p *CaptchaPool) Put(kind, key, token string, ttl time.Duration) bool {
	if token == "" {
		return false
	}
	if p.validate != nil && !p.validate(kind, key, token) {
		return false
	}
	if ttl <= 0 {
		ttl = p.defaultTTL
	}
	now := p.now()
	ck := CaptchaKey{Type: kind, Key: key}

	p.mu.Lock()
	defer p.mu.Unlock()

	list := p.pruneLocked(ck, now)
	list = append(list, pooledCaptcha{
		token:     token,
		createdAt: now,
		expiresAt: now.Add(ttl),
	})
	if len(list) > p.maxPerKey {
		list = list[len(list)-p.maxPerKey:]
	}
	p.items[ck] = list
	return true
}

// PeekFresh 只读检查指定 (kind, key) 是否存在未过期且合法的验证码（不消耗）。
func (p *CaptchaPool) PeekFresh(kind, key string) bool {
	now := p.now()
	ck := CaptchaKey{Type: kind, Key: key}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, it := range p.items[ck] {
		if now.Before(it.expiresAt) && (p.validate == nil || p.validate(kind, key, it.token)) {
			return true
		}
	}
	return false
}

// Take 消费并移出指定 (kind, key) 的一条未过期合法验证码；无可用项返回 ("", false)。
func (p *CaptchaPool) Take(kind, key string) (string, bool) {
	now := p.now()
	ck := CaptchaKey{Type: kind, Key: key}
	p.mu.Lock()
	defer p.mu.Unlock()

	list := p.pruneLocked(ck, now)
	for len(list) > 0 {
		head := list[0]
		list = list[1:]
		if p.validate != nil && !p.validate(kind, key, head.token) {
			continue
		}
		if len(list) == 0 {
			delete(p.items, ck)
		} else {
			p.items[ck] = list
		}
		return head.token, true
	}
	delete(p.items, ck)
	return "", false
}

// TakeOrMint 优先从池中取出可用验证码；未命中时先检查失败退避冷却，
// 冷却未激活则调用 mint 现产，并根据结果自动更新退避状态；若开启预取则后台补池。
func (p *CaptchaPool) TakeOrMint(
	ctx context.Context,
	kind, key string,
	ttl time.Duration,
	mint func(context.Context) (string, error),
) (string, error) {
	if token, ok := p.Take(kind, key); ok {
		if p.prefetchEnabled && mint != nil {
			p.prefetchAsync(kind, key, ttl, mint)
		}
		return token, nil
	}

	if rem := p.BackoffRemaining(kind, key); rem > 0 {
		return "", &CaptchaCooldownError{Kind: kind, Key: key, Remaining: rem}
	}
	if mint == nil {
		return "", fmt.Errorf("captcha(%s/%s): 未提供产出函数且池内无可用项", kind, key)
	}

	token, err := mint(ctx)
	if err != nil {
		// 冷却闸门错误与外部取消不计入失败退避。
		if !IsCaptchaCooldownError(err) && !errors.Is(err, context.Canceled) {
			p.NoteFailure(kind, key)
		}
		return "", err
	}
	if p.validate != nil && !p.validate(kind, key, token) {
		p.NoteFailure(kind, key)
		return "", fmt.Errorf("captcha(%s/%s): 产出的验证码参数未通过合法性校验", kind, key)
	}

	p.NoteSuccess(kind, key)
	if p.prefetchEnabled {
		p.prefetchAsync(kind, key, ttl, mint)
	}
	return token, nil
}

// BackoffRemaining 返回指定 (kind, key) 当前剩余退避冷却时间。
func (p *CaptchaPool) BackoffRemaining(kind, key string) time.Duration {
	return p.backoffFor(CaptchaKey{Type: kind, Key: key}).Remaining()
}

// NoteFailure 记一次验证码产出失败并更新退避状态。
func (p *CaptchaPool) NoteFailure(kind, key string) time.Time {
	return p.backoffFor(CaptchaKey{Type: kind, Key: key}).NoteFailure()
}

// NoteSuccess 记一次验证码产出成功并清零退避状态。
func (p *CaptchaPool) NoteSuccess(kind, key string) {
	p.backoffFor(CaptchaKey{Type: kind, Key: key}).NoteSuccess()
}

// PurgeExpired 淘汰所有已过期的缓存验证码，返回淘汰条数。
func (p *CaptchaPool) PurgeExpired() int {
	now := p.now()
	p.mu.Lock()
	defer p.mu.Unlock()
	removed := 0
	for ck, list := range p.items {
		before := len(list)
		kept := p.pruneLocked(ck, now)
		removed += before - len(kept)
		if len(kept) == 0 {
			delete(p.items, ck)
		} else {
			p.items[ck] = kept
		}
	}
	return removed
}

// Clear 清理缓存与退避状态；kind 与 key 均为空时清空全池。
func (p *CaptchaPool) Clear(kind, key string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if kind == "" && key == "" {
		clear(p.items)
		clear(p.backoffs)
		return
	}
	for ck := range p.items {
		if (kind == "" || ck.Type == kind) && (key == "" || ck.Key == key) {
			delete(p.items, ck)
		}
	}
	for ck := range p.backoffs {
		if (kind == "" || ck.Type == kind) && (key == "" || ck.Key == key) {
			delete(p.backoffs, ck)
		}
	}
}

func (p *CaptchaPool) prefetchAsync(kind, key string, ttl time.Duration, mint func(context.Context) (string, error)) {
	ck := CaptchaKey{Type: kind, Key: key}
	p.mu.Lock()
	if p.prefetching[ck] {
		p.mu.Unlock()
		return
	}
	if len(p.pruneLocked(ck, p.now())) >= p.maxPerKey {
		p.mu.Unlock()
		return
	}
	p.prefetching[ck] = true
	p.mu.Unlock()

	go func() {
		defer func() {
			p.mu.Lock()
			delete(p.prefetching, ck)
			p.mu.Unlock()
		}()
		if p.BackoffRemaining(kind, key) > 0 {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		token, err := mint(ctx)
		if err != nil {
			if !IsCaptchaCooldownError(err) {
				p.NoteFailure(kind, key)
			}
			return
		}
		if p.Put(kind, key, token, ttl) {
			p.NoteSuccess(kind, key)
		}
	}()
}

func (p *CaptchaPool) backoffFor(ck CaptchaKey) *CaptchaBackoff {
	p.mu.Lock()
	defer p.mu.Unlock()
	b, ok := p.backoffs[ck]
	if !ok {
		b = NewCaptchaBackoff(p.backoffOpts)
		p.backoffs[ck] = b
	}
	return b
}

func (p *CaptchaPool) pruneLocked(ck CaptchaKey, now time.Time) []pooledCaptcha {
	list := p.items[ck]
	if len(list) == 0 {
		return nil
	}
	kept := list[:0]
	for _, it := range list {
		if now.Before(it.expiresAt) {
			kept = append(kept, it)
		}
	}
	return kept
}
