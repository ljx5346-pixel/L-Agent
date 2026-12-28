// 账号池、并发租约、限流冷却、永久锁与共享选号编排。
//
// 部分设计与实现翻译/借鉴自 JetHub（MIT License, Copyright (c) 2026 Jet）：
// account-pool.ts、account-probe.ts、permanent-lock-store.ts、credential-resolver.ts、dead-model-store.ts。
package core

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// PoolHooks 定义账号池状态变动与活动日志的回调钩子，供上层（如 daemon 事件总线）订阅。
type PoolHooks struct {
	OnModelsChanged        func(provider string)
	OnProviderChanged      func(provider string, enabled bool)
	OnAccountAdded         func(acc store.ProviderAccount)
	OnAccountUpdated       func(acc store.ProviderAccount)
	OnAccountDeleted       func(provider, accountID string)
	OnAccountStatusChanged func(acc store.ProviderAccount, oldStatus, newStatus string)
	OnRateLimited          func(acc store.ProviderAccount, modelID string, resetAtMs int64)
	OnRefreshLog           func(entry store.RefreshLog)
}

func (p *Pool) SetModelsDisabledBatch(ctx context.Context, provider string, modelIDs []string, disabled bool) error {
	if !IsSupportedProvider(provider) {
		return ErrProviderNotFound
	}
	for _, id := range modelIDs {
		if strings.TrimSpace(id) == "" {
			return errors.New("模型标识不能为空")
		}
	}
	err := p.repo.UpdateModelSettings(ctx, provider, providerDefaultOrder(provider), func(s *store.ProviderModelSettings) {
		set := make(map[string]bool, len(s.DisabledModels))
		for _, id := range s.DisabledModels {
			set[id] = true
		}
		for _, id := range modelIDs {
			if disabled {
				set[id] = true
			} else {
				delete(set, id)
			}
		}
		s.DisabledModels = make([]string, 0, len(set))
		for id := range set {
			s.DisabledModels = append(s.DisabledModels, id)
		}
		sort.Strings(s.DisabledModels)
	})
	if err == nil {
		p.modelsChanged(provider)
	}
	return err
}

func (p *Pool) SetModelDisabled(ctx context.Context, provider, modelID string, disabled bool) error {
	return p.SetModelsDisabledBatch(ctx, provider, []string{modelID}, disabled)
}

func (p *Pool) MarkModelDead(ctx context.Context, provider, modelID, reason string) error {
	if !IsSupportedProvider(provider) {
		return ErrProviderNotFound
	}
	if strings.TrimSpace(modelID) == "" {
		return errors.New("模型标识不能为空")
	}
	err := p.repo.UpdateModelSettings(ctx, provider, providerDefaultOrder(provider), func(s *store.ProviderModelSettings) {
		s.DeadModels[modelID] = store.DeadModel{Reason: reason, At: p.now().UnixMilli()}
	})
	if err == nil {
		p.modelsChanged(provider)
	}
	return err
}

func (p *Pool) ClearDeadModel(ctx context.Context, provider, modelID string) error {
	if !IsSupportedProvider(provider) {
		return ErrProviderNotFound
	}
	if strings.TrimSpace(modelID) == "" {
		return errors.New("模型标识不能为空")
	}
	err := p.repo.UpdateModelSettings(ctx, provider, providerDefaultOrder(provider), func(s *store.ProviderModelSettings) { delete(s.DeadModels, modelID) })
	if err == nil {
		p.modelsChanged(provider)
	}
	return err
}

func (p *Pool) modelsChanged(provider string) {
	p.mu.Lock()
	cb := p.hooks.OnModelsChanged
	p.mu.Unlock()
	if cb != nil {
		cb(provider)
	}
}

// JetHub 默认隐藏失效模型 30 天，让重新上架的模型能自动恢复。显式设为 0 才永久隐藏。
func deadModelTTLDays() float64 {
	days, err := strconv.ParseFloat(strings.TrimSpace(os.Getenv("DSH_DEAD_MODEL_TTL_DAYS")), 64)
	if err != nil || days < 0 || math.IsNaN(days) || math.IsInf(days, 0) {
		return 30
	}
	return days
}

func (p *Pool) FilterModels(ctx context.Context, provider string, models []ModelInfo) ([]ModelInfo, error) {
	enabled, err := p.IsProviderEnabled(ctx, provider)
	if err != nil {
		return nil, err
	}
	if !enabled {
		return []ModelInfo{}, nil
	}
	settings, err := p.repo.ModelSettings(ctx, provider)
	if err != nil {
		return nil, err
	}
	now := p.now().UnixMilli()
	ttlMs := deadModelTTLDays() * float64((24 * time.Hour).Milliseconds())
	out := make([]ModelInfo, 0, len(models))
	for _, model := range models {
		if slices.Contains(settings.DisabledModels, model.ID) {
			continue
		}
		if mark, dead := settings.DeadModels[model.ID]; dead && (ttlMs == 0 || float64(now-mark.At) <= ttlMs) {
			continue
		}
		out = append(out, model)
	}
	return out, nil
}

// Lease 表示某个账号上持有的一次并发调用租约；请求结束后必须调用 Release 归还。
type Lease struct {
	AccountID  string
	Provider   string
	ModelID    string
	AcquiredAt time.Time

	once    sync.Once
	release func()
}

// Release 释放并发租约，重复调用安全（幂等）。
func (l *Lease) Release() {
	if l == nil {
		return
	}
	l.once.Do(func() {
		if l.release != nil {
			l.release()
		}
	})
}

// ResolveOptions 是共享选号编排 ResolveAccount 的输入参数。
type ResolveOptions struct {
	Provider          string
	ModelID           string
	IsFreeModel       bool
	ExcludeAccountIDs map[string]struct{}
	// MaxConcurrency 为正数时，活跃租约达到该上限的账号将被跳过。
	MaxConcurrency int
	// PickAccount 仅在已通过凭据、限流及永久积分检查的账号中选择。
	PickAccount func(ids []string) int
	// QuotaReader 可选；为空时回落读取账号元数据中缓存的 quota_json。
	QuotaReader func(ctx context.Context, acc store.ProviderAccount, cred Credential) (*QuotaInfo, error)
	// SkipLiveQuota 为真时不实时读余额，直接用账号元数据里的快照。
	//
	// 目录读取（providerCatalog）只需要「一个能用的账号」去调 ListModels，不参与余额排序；
	// 不跳过的话每次目录读取与后台刷新都会为每个候选账号打一次余额接口，白白拖慢目录
	// 并给上游加压。真正的推理选号不设此标志，照常实时读。
	SkipLiveQuota bool
}

// ResolvedAccount 是 ResolveAccount 成功选出的可用账号、凭据与并发租约。
type ResolvedAccount struct {
	Account    store.ProviderAccount
	Credential Credential
	Lease      *Lease
	Quota      *QuotaInfo
}

// Pool 管理 6 家渠道的启用态、账号元数据、DPAPI 凭据、限流冷却、永久锁与并发租约。
type Pool struct {
	repo  store.ProviderRepo
	creds store.CredentialStore
	now   func() time.Time

	mu              sync.Mutex
	rateMu          sync.Mutex
	hooks           PoolHooks
	activeLeases    map[string]int
	zeroOutputUntil map[string]time.Time
	permanentLocked map[string]bool
	permLockLoaded  bool
	sessionBalancer *SessionBalancer
	// quotaCache 是选号用的余额共享缓存（对照 JetHub balance-cache.ts）。
	// 仅在注入了 lookup 时创建；未注入时选号继续读账号元数据里的 quota_json 快照。
	quotaCache *QuotaCache
	// lookup 按渠道标识找适配器，供选号实时读余额；未注入时为 nil。
	lookup ProviderLookup
}

// NewPool 创建渠道账号池；repo 与 creds 均不得为 nil。
func NewPool(repo store.ProviderRepo, creds store.CredentialStore) *Pool {
	return &Pool{
		repo:            repo,
		creds:           creds,
		now:             time.Now,
		activeLeases:    make(map[string]int),
		zeroOutputUntil: make(map[string]time.Time),
		permanentLocked: make(map[string]bool),
	}
}

// liveQuotaConcurrency 是实时余额读数的并发上限：缓存未命中时每个账号都要打一次
// 上游余额接口，不限并发会在账号很多时瞬间打爆上游。
const liveQuotaConcurrency = 6

// SetProviderLookup 注入渠道适配器查找器与选号用的余额缓存。
//
// 注入后 ResolveAccount 会对每个候选账号**实时读一次余额**（经缓存抑制网络请求），
// 而不是继续用账号元数据里可能几小时前的 quota_json 快照——「临时 / 永久」分桶是
// 当前时刻的函数，快照会让排序长期失真（对照 JetHub buddy-balance-selector.ts
// 「缓存原料、绝不冻结分类」）。未注入时行为与注入前完全一致。
func (p *Pool) SetProviderLookup(lookup ProviderLookup, cache *QuotaCache) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.lookup = lookup
	p.quotaCache = cache
}

// providerLookup 取出当前注入的查找器与余额缓存；未注入时返回 nil。
func (p *Pool) providerLookup() (ProviderLookup, *QuotaCache) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.lookup, p.quotaCache
}

// liveQuota 实时读取一个账号的余额：命中缓存直接返回，未命中经适配器查一次上游。
//
// ⚠️ **失败不抛错**：返回 nil 表示「这次查不到」，由调用方按现有语义处理
// （未锁永久积分时回落快照，锁定时按 fail-closed 剔除）。凭据过期是最常见的失败原因，
// 此时应继续用别的号，而不是让整个选号失败。
//
// ⚠️ **缓存只抑制网络请求，不冻结分类**：命中缓存返回的是**原料**（QuotaInfo 里的
// Packages 与各分桶金额），调用方按当前时刻重新判窗口，故一笔距到期 15.02 天的余额
// 会在用户什么都不做的两分钟里正确越过窗口线。
func (p *Pool) liveQuota(ctx context.Context, acc store.ProviderAccount, cred Credential) *QuotaInfo {
	lookup, cache := p.providerLookup()
	if lookup == nil || cache == nil {
		return nil
	}
	prov, ok := lookup.Get(acc.Provider)
	if !ok || prov == nil {
		return nil
	}
	reading, err := cache.GetWithStaleFallback(ctx, acc.Provider, acc.ID, false,
		func(loadCtx context.Context) (*QuotaInfo, error) {
			return prov.ProbeQuota(loadCtx, acc, cred)
		})
	if err != nil || reading.Quota == nil {
		return nil
	}
	// 缓存里的读数是并发共享的，调用方要按当前时刻 Normalize（会写字段），
	// 故返回浅拷贝：Packages 切片只读、不会在调用方手里被改写。
	copied := *reading.Quota
	return &copied
}

// InvalidateQuotaCache 清空选号用的余额缓存；账号凭据变化、领取积分或手动刷新余额后调用。
func (p *Pool) InvalidateQuotaCache(provider string) {
	p.mu.Lock()
	cache := p.quotaCache
	p.mu.Unlock()
	if cache != nil {
		cache.Clear(provider)
	}
}

// NoteZeroOutput 只在当前账号池内共享冷却，不把单次空响应持久化为模型失效。
func (p *Pool) NoteZeroOutput(target string, now time.Time, cooldown time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for key, until := range p.zeroOutputUntil {
		if !until.After(now) {
			delete(p.zeroOutputUntil, key)
		}
	}
	p.zeroOutputUntil[target] = now.Add(cooldown)
}

func (p *Pool) IsTargetCoolingDown(target string, now time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.zeroOutputUntil[target].After(now)
}

// SetHooks 注册账号池回调钩子。
func (p *Pool) SetHooks(hooks PoolHooks) {
	p.mu.Lock()
	p.hooks = hooks
	p.mu.Unlock()
}

// SetSessionBalancer 注入会话亲和与负载溢出均衡器；为 nil 时退回账号池原有排序。
func (p *Pool) SetSessionBalancer(b *SessionBalancer) {
	p.mu.Lock()
	p.sessionBalancer = b
	p.mu.Unlock()
}

// SessionBalancer 返回当前注入的会话均衡器；未注入时返回 nil。
func (p *Pool) SessionBalancer() *SessionBalancer {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.sessionBalancer
}

// Repo 返回底层 ProviderRepo，供调度器与注册中心复用。
func (p *Pool) Repo() store.ProviderRepo {
	return p.repo
}

// Credentials 返回底层 DPAPI 凭据存储。
func (p *Pool) Credentials() store.CredentialStore {
	return p.creds
}

// ListConfigs 返回全部 6 家渠道的配置；尚未落库的渠道按缺省值（启用、按支持顺序）补齐。
func (p *Pool) ListConfigs(ctx context.Context) ([]store.ProviderConfig, error) {
	rows, err := p.repo.ListConfigs(ctx)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]store.ProviderConfig, len(rows))
	for _, r := range rows {
		byID[r.Provider] = r
	}
	out := make([]store.ProviderConfig, 0, len(supportedProviders))
	for idx, id := range supportedProviders {
		if cfg, ok := byID[id]; ok {
			out = append(out, cfg)
			continue
		}
		out = append(out, store.ProviderConfig{
			Provider:     id,
			Enabled:      true,
			OrderIndex:   idx,
			SettingsJSON: json.RawMessage(`{}`),
		})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].OrderIndex != out[j].OrderIndex {
			return out[i].OrderIndex < out[j].OrderIndex
		}
		return providerDefaultOrder(out[i].Provider) < providerDefaultOrder(out[j].Provider)
	})
	return out, nil
}

// IsProviderEnabled 查询指定渠道是否启用；尚未落库时默认视为启用。
func (p *Pool) IsProviderEnabled(ctx context.Context, provider string) (bool, error) {
	cfg, err := p.repo.GetConfig(ctx, provider)
	if errors.Is(err, store.ErrNotFound) {
		return IsSupportedProvider(provider), nil
	}
	if err != nil {
		return false, err
	}
	return cfg.Enabled, nil
}

// SetProviderEnabled 切换渠道启用状态并通知回调。
func (p *Pool) SetProviderEnabled(ctx context.Context, provider string, enabled bool) error {
	if !IsSupportedProvider(provider) {
		return &ProviderError{
			Kind:         ErrProviderNotFound,
			Provider:     provider,
			Message:      fmt.Sprintf("不支持的渠道 %q", provider),
			FriendlyHint: fmt.Sprintf("不支持的渠道 %q，当前仅支持 %s", provider, strings.Join(supportedProviders, "、")),
		}
	}
	if err := p.repo.SetEnabled(ctx, provider, enabled); err != nil {
		return err
	}
	p.mu.Lock()
	cb := p.hooks.OnProviderChanged
	p.mu.Unlock()
	if cb != nil {
		cb(provider, enabled)
	}
	return nil
}

// IsPermanentCreditsLocked 返回该渠道是否开启了「锁定永久积分」保护。
func (p *Pool) IsPermanentCreditsLocked(ctx context.Context, provider string) bool {
	p.ensurePermanentLocksLoaded(ctx)
	p.mu.Lock()
	locked := p.permanentLocked[provider]
	p.mu.Unlock()
	return locked
}

// SetPermanentCreditsLocked 持久化并更新渠道级的「锁定永久积分」开关。
func (p *Pool) SetPermanentCreditsLocked(ctx context.Context, provider string, locked bool) error {
	p.ensurePermanentLocksLoaded(ctx)
	if err := p.repo.SetPermanentCreditsLocked(ctx, provider, providerDefaultOrder(provider), locked); err != nil {
		return err
	}
	p.mu.Lock()
	if locked {
		p.permanentLocked[provider] = true
	} else {
		delete(p.permanentLocked, provider)
	}
	p.mu.Unlock()
	return nil
}

func (p *Pool) ensurePermanentLocksLoaded(ctx context.Context) {
	p.mu.Lock()
	if p.permLockLoaded {
		p.mu.Unlock()
		return
	}
	p.mu.Unlock()

	rows, err := p.repo.ListConfigs(ctx)
	if err != nil {
		return
	}
	loaded := make(map[string]bool)
	for _, r := range rows {
		if len(r.SettingsJSON) == 0 {
			continue
		}
		var settings map[string]any
		if json.Unmarshal(r.SettingsJSON, &settings) == nil {
			if v, ok := settings["permanentCreditsLocked"].(bool); ok && v {
				loaded[r.Provider] = true
			}
		}
	}
	p.mu.Lock()
	if !p.permLockLoaded {
		p.permanentLocked = loaded
		p.permLockLoaded = true
	}
	p.mu.Unlock()
}

// ListAccounts 列出账号；provider 为空时返回全部渠道的账号。
func (p *Pool) ListAccounts(ctx context.Context, provider string) ([]store.ProviderAccount, error) {
	return p.repo.ListAccounts(ctx, provider)
}

// GetAccount 按 ID 获取账号元数据。
func (p *Pool) GetAccount(ctx context.Context, accountID string) (store.ProviderAccount, error) {
	acc, err := p.repo.GetAccount(ctx, accountID)
	if errors.Is(err, store.ErrNotFound) {
		return store.ProviderAccount{}, &ProviderError{
			Kind:         ErrAccountNotFound,
			AccountID:    accountID,
			Message:      fmt.Sprintf("账号 %s 不存在", accountID),
			FriendlyHint: "目标账号不存在或已被删除",
			Cause:        err,
		}
	}
	return acc, err
}

// UpsertAccount 注册或更新账号：先加密保存 DPAPI 凭据（若 cred 非空），再写入 SQLite 元数据。
// 若 acc.ID 为空则自动生成唯一 ID。
func (p *Pool) UpsertAccount(ctx context.Context, acc store.ProviderAccount, cred Credential) (store.ProviderAccount, error) {
	if !IsSupportedProvider(acc.Provider) {
		return store.ProviderAccount{}, &ProviderError{
			Kind:         ErrProviderNotFound,
			Provider:     acc.Provider,
			Message:      fmt.Sprintf("不支持的渠道 %q", acc.Provider),
			FriendlyHint: fmt.Sprintf("不支持的渠道 %q", acc.Provider),
		}
	}
	isNew := false
	if acc.ID == "" {
		acc.ID = generateAccountID(acc.Provider)
		isNew = true
	} else {
		if _, err := p.repo.GetAccount(ctx, acc.ID); errors.Is(err, store.ErrNotFound) {
			isNew = true
		}
	}
	if acc.CredentialRef == "" {
		acc.CredentialRef = store.DefaultAccountCredentialRef(acc.ID)
	}
	if acc.Status == "" {
		acc.Status = AccountStatusOK
	}
	if acc.CreatedAt == 0 {
		acc.CreatedAt = p.now().UnixMilli()
	}
	if len(cred) > 0 {
		if err := p.creds.Save(acc.CredentialRef, cred); err != nil {
			return store.ProviderAccount{}, fmt.Errorf("保存账号凭据 %s: %w", acc.ID, err)
		}
	}
	if isNew && acc.OrderIndex == 0 {
		if existing, listErr := p.repo.ListAccounts(ctx, acc.Provider); listErr == nil {
			acc.OrderIndex = len(existing)
		}
	}
	saved, err := p.repo.UpsertAccount(ctx, acc)
	if err != nil {
		return store.ProviderAccount{}, err
	}
	// 凭据变了余额读数就不可信了：登录/重登写入了新凭据，缓存里的旧余额必须作废，
	// 否则下一次选号会在新凭据上继续用旧读数。
	p.invalidateQuotaAccount(saved.Provider, saved.ID)
	p.mu.Lock()
	onAdded := p.hooks.OnAccountAdded
	onUpdated := p.hooks.OnAccountUpdated
	p.mu.Unlock()
	if isNew && onAdded != nil {
		onAdded(saved)
	} else if !isNew && onUpdated != nil {
		onUpdated(saved)
	}
	return saved, nil
}

// UpdateAccount 按补丁更新账号元数据，并在状态变化时触发回调。
func (p *Pool) UpdateAccount(ctx context.Context, accountID string, patch store.AccountPatch) (store.ProviderAccount, error) {
	prev, err := p.GetAccount(ctx, accountID)
	if err != nil {
		return store.ProviderAccount{}, err
	}
	updated, err := p.repo.UpdateAccount(ctx, accountID, patch)
	if err != nil {
		return store.ProviderAccount{}, err
	}
	p.mu.Lock()
	onUpdated := p.hooks.OnAccountUpdated
	onStatus := p.hooks.OnAccountStatusChanged
	p.mu.Unlock()
	if onUpdated != nil {
		onUpdated(updated)
	}
	if onStatus != nil && prev.Status != updated.Status {
		onStatus(updated, prev.Status, updated.Status)
	}
	return updated, nil
}

// SetAccountEnabled 启用或停用单个账号；停用时将状态同步标记为 disabled，启用时若原为 disabled 则恢复为 ok。
func (p *Pool) SetAccountEnabled(ctx context.Context, accountID string, enabled bool) (store.ProviderAccount, error) {
	prev, err := p.GetAccount(ctx, accountID)
	if err != nil {
		return store.ProviderAccount{}, err
	}
	patch := store.AccountPatch{Enabled: &enabled}
	if !enabled && prev.Status == AccountStatusOK {
		st := AccountStatusDisabled
		patch.Status = &st
	} else if enabled && prev.Status == AccountStatusDisabled {
		st := AccountStatusOK
		patch.Status = &st
	}
	return p.UpdateAccount(ctx, accountID, patch)
}

// DeleteAccount 删除账号元数据并同步删除对应的 DPAPI 凭据文件。
func (p *Pool) DeleteAccount(ctx context.Context, accountID string) error {
	acc, err := p.GetAccount(ctx, accountID)
	if err != nil {
		return err
	}
	if err := p.repo.DeleteAccount(ctx, accountID); err != nil {
		return err
	}
	if acc.CredentialRef != "" {
		_ = p.creds.Delete(acc.CredentialRef)
	}
	// 账号已删除，缓存里的余额读数不再有主。
	p.invalidateQuotaAccount(acc.Provider, accountID)
	p.mu.Lock()
	delete(p.activeLeases, accountID)
	cb := p.hooks.OnAccountDeleted
	p.mu.Unlock()
	if cb != nil {
		cb(acc.Provider, accountID)
	}
	return nil
}

// UpdateAccountProxy 设置或清空单个账号的出口代理 URL，并触发账号更新回调。
func (p *Pool) UpdateAccountProxy(ctx context.Context, accountID, proxyURL string) (store.ProviderAccount, error) {
	if _, err := p.GetAccount(ctx, accountID); err != nil {
		return store.ProviderAccount{}, err
	}
	if err := p.repo.UpdateAccountProxy(ctx, accountID, strings.TrimSpace(proxyURL)); err != nil {
		return store.ProviderAccount{}, err
	}
	updated, err := p.repo.GetAccount(ctx, accountID)
	if err != nil {
		return store.ProviderAccount{}, err
	}
	p.mu.Lock()
	onUpdated := p.hooks.OnAccountUpdated
	p.mu.Unlock()
	if onUpdated != nil {
		onUpdated(updated)
	}
	return updated, nil
}

// ReorderAccounts 持久化某渠道下账号的优先级顺序。
func (p *Pool) ReorderAccounts(ctx context.Context, provider string, accountIDs []string) error {
	if !IsSupportedProvider(provider) {
		return &ProviderError{
			Kind:         ErrProviderNotFound,
			Provider:     provider,
			Message:      fmt.Sprintf("不支持的渠道 %q", provider),
			FriendlyHint: fmt.Sprintf("不支持的渠道 %q，当前仅支持 %s", provider, strings.Join(supportedProviders, "、")),
		}
	}
	return p.repo.ReorderAccounts(ctx, provider, accountIDs)
}

// SaveProviderOrder 持久化渠道自定义展示顺序。
func (p *Pool) SaveProviderOrder(ctx context.Context, providers []string) error {
	return p.repo.SaveProviderOrder(ctx, providers)
}

// LoadCredential 解密读取账号对应的凭据正文。
func (p *Pool) LoadCredential(acc store.ProviderAccount) (Credential, error) {
	if acc.CredentialRef == "" {
		return nil, fmt.Errorf("账号 %s 缺少 credential_ref", acc.ID)
	}
	raw, err := p.creds.Load(acc.CredentialRef)
	if err != nil {
		return nil, err
	}
	return Credential(raw), nil
}

// SaveCredential 覆盖写入账号的加密凭据文件。
func (p *Pool) SaveCredential(acc store.ProviderAccount, cred Credential) error {
	ref := acc.CredentialRef
	if ref == "" {
		ref = store.DefaultAccountCredentialRef(acc.ID)
	}
	if err := p.creds.Save(ref, cred); err != nil {
		return err
	}
	// 凭据覆盖写入后旧余额读数作废（静默续期会走到这里）。
	p.invalidateQuotaAccount(acc.Provider, acc.ID)
	return nil
}

// invalidateQuotaAccount 作废单个账号的选号余额缓存；未注入缓存时静默忽略。
func (p *Pool) invalidateQuotaAccount(provider, accountID string) {
	p.mu.Lock()
	cache := p.quotaCache
	p.mu.Unlock()
	if cache != nil {
		cache.InvalidateAccount(provider, accountID)
	}
}

// MarkAccountLocked 将账号标记为永久锁定并记录面向用户的中文原因。
func (p *Pool) MarkAccountLocked(ctx context.Context, accountID, reason string) (store.ProviderAccount, error) {
	st := AccountStatusLocked
	if reason == "" {
		reason = "账号已被锁定，暂停自动调度"
	}
	return p.UpdateAccount(ctx, accountID, store.AccountPatch{
		Status:    &st,
		LastError: &reason,
	})
}

// UnlockAccount 解除账号锁定态，恢复为 ok 并清空错误摘要。
func (p *Pool) UnlockAccount(ctx context.Context, accountID string) (store.ProviderAccount, error) {
	st := AccountStatusOK
	empty := ""
	return p.UpdateAccount(ctx, accountID, store.AccountPatch{
		Status:    &st,
		LastError: &empty,
	})
}

// ParseRateLimits 解析账号的 rate_limits_json，返回 modelID -> resetAtMs 映射。
// 同时兼容扁平对象与嵌套 {"modelRateLimits": {...}} 形态。
func ParseRateLimits(raw json.RawMessage) map[string]int64 {
	out := make(map[string]int64)
	if len(raw) == 0 {
		return out
	}
	var generic map[string]any
	if err := json.Unmarshal(raw, &generic); err != nil {
		return out
	}
	source := generic
	if nested, ok := generic["modelRateLimits"].(map[string]any); ok {
		source = nested
	}
	for k, v := range source {
		if strings.TrimSpace(k) == "" {
			continue
		}
		if ts, ok := toInt64(v); ok && ts > 0 {
			out[k] = ts
		}
	}
	return out
}

// IsModelRateLimited 判断指定账号在目标模型上此刻是否处于限流冷却期。
// 空 modelID 不做限流过滤（对齐 JetHub account-pool.ts 约定）。
func IsModelRateLimited(acc store.ProviderAccount, modelID string, nowMs int64) bool {
	if modelID == "" {
		return false
	}
	limits := ParseRateLimits(acc.RateLimitsJSON)
	resetAt, ok := limits[modelID]
	return ok && resetAt > 0 && nowMs < resetAt
}

// AllAccountsRateLimitedForModel 判定一批启用账号是否全部因目标模型处于限流冷却中。
// 返回 (最早解禁时间毫秒, 受限账号数, 是否全部受限)。
// 与 JetHub account-pool.ts 一致：用于区分「全部限流」与「未登录」，避免误导用户重新登录。
func AllAccountsRateLimitedForModel(accounts []store.ProviderAccount, modelID string, nowMs int64) (int64, int, bool) {
	if modelID == "" || len(accounts) == 0 {
		return 0, 0, false
	}
	var earliest int64
	for _, acc := range accounts {
		limits := ParseRateLimits(acc.RateLimitsJSON)
		resetAt := limits[modelID]
		if resetAt <= 0 || nowMs >= resetAt {
			return 0, 0, false
		}
		if earliest == 0 || resetAt < earliest {
			earliest = resetAt
		}
	}
	return earliest, len(accounts), earliest > 0
}

// MarkRateLimited 记录账号在指定模型上的限流冷却解禁时间（Unix 毫秒）。
// 仅当新的 resetAtMs 晚于当前尚未过期的标记时更新，避免旧探测结果缩短已有冷却期。
func (p *Pool) MarkRateLimited(ctx context.Context, accountID, modelID string, resetAtMs int64) error {
	return p.markRateLimited(ctx, accountID, modelID, resetAtMs, false)
}

// MarkQuotaExhausted 保留已生效的冷却。账号池也会报告额度耗尽，不能据此把 429 的
// 2 分钟冷却延长到次日零点，JetHub 的千问办公账号曾因此被误封 6 小时。
func (p *Pool) MarkQuotaExhausted(ctx context.Context, accountID, modelID string, resetAtMs int64) error {
	return p.markRateLimited(ctx, accountID, modelID, resetAtMs, true)
}

func (p *Pool) markRateLimited(ctx context.Context, accountID, modelID string, resetAtMs int64, preserveActive bool) error {
	if modelID == "" || resetAtMs <= 0 {
		return nil
	}
	acc, changed, err := p.writeRateLimit(ctx, accountID, modelID, resetAtMs, preserveActive)
	if err != nil {
		return err
	}
	if !changed && preserveActive {
		return nil
	}
	if changed {
		p.mu.Lock()
		hooks := p.hooks
		p.mu.Unlock()
		if hooks.OnAccountUpdated != nil {
			hooks.OnAccountUpdated(acc)
		}
		if hooks.OnRateLimited != nil {
			hooks.OnRateLimited(acc, modelID, resetAtMs)
		}
	}
	// 收到 429/限流后将该账号沉底到同渠道末尾并落盘，避免解禁后反复抢占首位。
	if !changed || resetAtMs > p.now().UnixMilli() {
		_ = p.sinkAccountToProviderEnd(ctx, acc)
	}
	return nil
}

func (p *Pool) writeRateLimit(ctx context.Context, accountID, modelID string, resetAtMs int64, preserveActive bool) (store.ProviderAccount, bool, error) {
	// 各模型共用一列 JSON，串行读改写以免并发额度错误覆盖刚写入的短冷却。回调留在锁外，允许重入。
	p.rateMu.Lock()
	defer p.rateMu.Unlock()
	acc, err := p.GetAccount(ctx, accountID)
	if err != nil {
		return acc, false, err
	}
	nowMs := p.now().UnixMilli()
	limits := ParseRateLimits(acc.RateLimitsJSON)
	if cur := limits[modelID]; cur > nowMs && (preserveActive || cur >= resetAtMs) {
		return acc, false, nil
	}
	for key, until := range limits {
		if until <= nowMs {
			delete(limits, key)
		}
	}
	limits[modelID] = resetAtMs
	raw, err := json.Marshal(limits)
	if err != nil {
		return acc, false, err
	}
	updated, err := p.repo.UpdateAccount(ctx, accountID, store.AccountPatch{RateLimits: raw})
	return updated, err == nil, err
}

// sinkAccountToProviderEnd 将指定账号移动到同渠道账号顺序的末尾并持久化。
func (p *Pool) sinkAccountToProviderEnd(ctx context.Context, acc store.ProviderAccount) error {
	accounts, err := p.repo.ListAccounts(ctx, acc.Provider)
	if err != nil {
		return err
	}
	if len(accounts) <= 1 {
		return nil
	}
	index := -1
	for i, item := range accounts {
		if item.ID == acc.ID {
			index = i
			break
		}
	}
	if index < 0 || index == len(accounts)-1 {
		return nil
	}
	ids := make([]string, 0, len(accounts))
	for _, item := range accounts {
		if item.ID != acc.ID {
			ids = append(ids, item.ID)
		}
	}
	ids = append(ids, acc.ID)
	return p.repo.ReorderAccounts(ctx, acc.Provider, ids)
}

// ClearRateLimits 清除账号上指定模型的限流标记；modelIDs 为空时清除该账号全部限流标记。
// 返回实际清除的条目数。
func (p *Pool) ClearRateLimits(ctx context.Context, accountID string, modelIDs ...string) (int, error) {
	acc, err := p.GetAccount(ctx, accountID)
	if err != nil {
		return 0, err
	}
	limits := ParseRateLimits(acc.RateLimitsJSON)
	if len(limits) == 0 {
		return 0, nil
	}
	cleared := 0
	if len(modelIDs) == 0 {
		cleared = len(limits)
		limits = map[string]int64{}
	} else {
		for _, m := range modelIDs {
			if _, ok := limits[m]; ok {
				delete(limits, m)
				cleared++
			}
		}
	}
	if cleared == 0 {
		return 0, nil
	}
	raw, err := json.Marshal(limits)
	if err != nil {
		return 0, err
	}
	if _, err := p.UpdateAccount(ctx, accountID, store.AccountPatch{RateLimits: raw}); err != nil {
		return 0, err
	}
	return cleared, nil
}

// AcquireLease 为指定账号增加并发租约计数，返回可幂等释放的 Lease。
func (p *Pool) AcquireLease(provider, accountID, modelID string) *Lease {
	p.mu.Lock()
	p.activeLeases[accountID]++
	p.mu.Unlock()
	return &Lease{
		AccountID:  accountID,
		Provider:   provider,
		ModelID:    modelID,
		AcquiredAt: p.now(),
		release: func() {
			p.mu.Lock()
			if cur := p.activeLeases[accountID]; cur <= 1 {
				delete(p.activeLeases, accountID)
			} else {
				p.activeLeases[accountID] = cur - 1
			}
			p.mu.Unlock()
		},
	}
}

// ActiveLeases 返回指定账号当前活跃的并发租约数。
func (p *Pool) ActiveLeases(accountID string) int {
	p.mu.Lock()
	n := p.activeLeases[accountID]
	p.mu.Unlock()
	return n
}

// PinnedAccount 描述一次请求显式绑定的渠道与账号；指定后选号不得静默回退到其他账号或渠道。
type PinnedAccount struct {
	Provider  string
	AccountID string
}

type pinnedAccountKey struct{}

// WithPinnedAccount 把显式绑定的渠道与账号写入 ctx，供账号池在选号时严格约束身份。
func WithPinnedAccount(ctx context.Context, provider, accountID string) context.Context {
	p := strings.TrimSpace(provider)
	a := strings.TrimSpace(accountID)
	if p == "" && a == "" {
		return ctx
	}
	return context.WithValue(ctx, pinnedAccountKey{}, PinnedAccount{Provider: p, AccountID: a})
}

// PinnedAccountFrom 读取 ctx 上显式绑定的渠道与账号；未绑定时返回 ok=false。
func PinnedAccountFrom(ctx context.Context) (PinnedAccount, bool) {
	if ctx == nil {
		return PinnedAccount{}, false
	}
	pinned, ok := ctx.Value(pinnedAccountKey{}).(PinnedAccount)
	if !ok || (pinned.Provider == "" && pinned.AccountID == "") {
		return PinnedAccount{}, false
	}
	return pinned, true
}

// CheckAccountBinding 无副作用地复核指定渠道（及可选账号）当前是否可用，不发起上游探测、不签发租约。
// 供候选筛选与排队转执行时核对失效、限流、占用与永久积分锁状态。
func (p *Pool) CheckAccountBinding(ctx context.Context, provider, accountID, modelID string, isFreeModel bool, maxConcurrency int) (store.ProviderAccount, error) {
	provider = strings.TrimSpace(provider)
	accountID = strings.TrimSpace(accountID)
	if !IsSupportedProvider(provider) {
		return store.ProviderAccount{}, &ProviderError{
			Kind:         ErrProviderNotFound,
			Provider:     provider,
			AccountID:    accountID,
			ModelID:      modelID,
			Message:      fmt.Sprintf("不支持的渠道 %q", provider),
			FriendlyHint: fmt.Sprintf("不支持的渠道 %q", provider),
		}
	}
	enabled, err := p.IsProviderEnabled(ctx, provider)
	if err != nil {
		return store.ProviderAccount{}, err
	}
	if !enabled {
		return store.ProviderAccount{}, &ProviderError{
			Kind:         ErrNoAvailableAccount,
			Provider:     provider,
			AccountID:    accountID,
			ModelID:      modelID,
			Message:      "渠道已停用",
			FriendlyHint: fmt.Sprintf("渠道 %s 当前处于停用状态，渠道不可用", DefaultDisplayName(provider)),
		}
	}
	nowMs := p.now().UnixMilli()
	permLocked := !isFreeModel && p.IsPermanentCreditsLocked(ctx, provider)

	if accountID == "" {
		accounts, err := p.repo.ListAccounts(ctx, provider)
		if err != nil {
			return store.ProviderAccount{}, err
		}
		if len(accounts) == 0 {
			return store.ProviderAccount{}, &ProviderError{
				Kind:         ErrNoAvailableAccount,
				Provider:     provider,
				ModelID:      modelID,
				Message:      "渠道下暂无账号",
				FriendlyHint: fmt.Sprintf("渠道 %s 尚未添加账号，渠道不可用", DefaultDisplayName(provider)),
			}
		}
		var (
			enabledHealthy []store.ProviderAccount
			reauthCount    int
			lockedCount    int
			permBlocked    int
			permUnknown    int
			busyCount      int
		)
		for _, acc := range accounts {
			if !acc.Enabled || acc.Status == AccountStatusDisabled {
				continue
			}
			if acc.Status == AccountStatusLocked {
				lockedCount++
				continue
			}
			if acc.Status == AccountStatusReauthRequired || acc.Status == AccountStatusInvalid || acc.Status == AccountStatusExpired {
				reauthCount++
				continue
			}
			enabledHealthy = append(enabledHealthy, acc)
			if IsModelRateLimited(acc, modelID, nowMs) {
				continue
			}
			if maxConcurrency > 0 && p.ActiveLeases(acc.ID) >= maxConcurrency {
				busyCount++
				continue
			}
			cred, loadErr := p.LoadCredential(acc)
			if loadErr != nil || len(cred) == 0 {
				reauthCount++
				continue
			}
			if permLocked {
				q := ParseQuotaInfo(acc.QuotaJSON)
				if q == nil || q.Unknown || q.UpdatedAt == 0 {
					permUnknown++
					continue
				}
				if !hasExpiringWithinWindow(q, nowMs) {
					permBlocked++
					continue
				}
			}
			return acc, nil
		}
		if resetAt, cnt, allLimited := AllAccountsRateLimitedForModel(enabledHealthy, modelID, nowMs); allLimited {
			remain := time.Until(time.UnixMilli(resetAt))
			if remain < 0 {
				remain = 0
			}
			hint := fmt.Sprintf("渠道 %s 全部 %d 个可用账号在模型 %s 上均处于限流冷却中，预计 %s 后恢复",
				DefaultDisplayName(provider), cnt, modelID, formatDurationZh(remain))
			return store.ProviderAccount{}, NewRateLimitError(provider, modelID, remain, resetAt, hint, nil)
		}
		if busyCount > 0 {
			return store.ProviderAccount{}, NewRateLimitError(provider, modelID, 2*time.Second, 0,
				fmt.Sprintf("渠道 %s 可用账号当前并发占用已满，限流等待中", DefaultDisplayName(provider)), nil)
		}
		if permUnknown > 0 {
			return store.ProviderAccount{}, &ProviderError{
				Kind:         ErrPermanentLocked,
				Provider:     provider,
				ModelID:      modelID,
				Message:      "已开启永久积分锁且无法确认存在临期额度",
				FriendlyHint: fmt.Sprintf("渠道 %s 已开启永久积分锁且无法确认存在临期额度，渠道不可用", DefaultDisplayName(provider)),
			}
		}
		if permBlocked > 0 {
			return store.ProviderAccount{}, &ProviderError{
				Kind:         ErrPermanentLocked,
				Provider:     provider,
				ModelID:      modelID,
				Message:      "仅剩永久积分且已开启锁定保护",
				FriendlyHint: fmt.Sprintf("渠道 %s 仅剩永久积分且已开启锁定保护，渠道不可用", DefaultDisplayName(provider)),
			}
		}
		if reauthCount > 0 {
			return store.ProviderAccount{}, NewAuthExpiredError(provider, "", "",
				fmt.Sprintf("渠道 %s 的已启用账号登录态均已失效或过期，渠道不可用", DefaultDisplayName(provider)), nil)
		}
		if lockedCount > 0 {
			return store.ProviderAccount{}, NewAccountLockedError(provider, "",
				fmt.Sprintf("渠道 %s 的已启用账号均处于锁定状态，渠道不可用", DefaultDisplayName(provider)), nil)
		}
		return store.ProviderAccount{}, &ProviderError{
			Kind:         ErrNoAvailableAccount,
			Provider:     provider,
			ModelID:      modelID,
			Message:      "无可用启用账号",
			FriendlyHint: fmt.Sprintf("渠道 %s 当前没有已启用的可用账号，渠道不可用", DefaultDisplayName(provider)),
		}
	}

	acc, err := p.GetAccount(ctx, accountID)
	if err != nil {
		return store.ProviderAccount{}, err
	}
	if !strings.EqualFold(acc.Provider, provider) {
		return store.ProviderAccount{}, &ProviderError{
			Kind:         ErrNoAvailableAccount,
			Provider:     provider,
			AccountID:    accountID,
			ModelID:      modelID,
			Message:      fmt.Sprintf("账号 %s 属于渠道 %s，与目标渠道 %s 不一致", accountID, acc.Provider, provider),
			FriendlyHint: fmt.Sprintf("绑定账号 %s 属于渠道 %s，与目标渠道 %s 不一致，渠道不可用", accountID, acc.Provider, provider),
		}
	}
	if err := p.checkPinnedAccountState(acc, modelID, nowMs, nil, maxConcurrency); err != nil {
		return store.ProviderAccount{}, err
	}
	cred, loadErr := p.LoadCredential(acc)
	if loadErr != nil || len(cred) == 0 {
		return store.ProviderAccount{}, NewAuthExpiredError(provider, acc.ID, "",
			fmt.Sprintf("绑定账号 %s 本地凭据缺失或损坏，请重新登录，渠道不可用", acc.ID), loadErr)
	}
	if permLocked {
		q := ParseQuotaInfo(acc.QuotaJSON)
		if q == nil || q.Unknown || q.UpdatedAt == 0 {
			return store.ProviderAccount{}, &ProviderError{
				Kind:         ErrPermanentLocked,
				Provider:     provider,
				AccountID:    acc.ID,
				ModelID:      modelID,
				Message:      "已开启永久积分锁且无法确认绑定账号存在临期额度",
				FriendlyHint: fmt.Sprintf("渠道 %s 已开启永久积分锁且无法确认绑定账号 %s 存在临期额度，渠道不可用", DefaultDisplayName(provider), acc.ID),
			}
		}
		if !hasExpiringWithinWindow(q, nowMs) {
			return store.ProviderAccount{}, &ProviderError{
				Kind:         ErrPermanentLocked,
				Provider:     provider,
				AccountID:    acc.ID,
				ModelID:      modelID,
				Message:      "绑定账号仅剩永久积分且已开启锁定保护",
				FriendlyHint: fmt.Sprintf("绑定账号 %s 仅剩永久积分且渠道 %s 已开启锁定保护，渠道不可用", acc.ID, DefaultDisplayName(provider)),
			}
		}
	}
	return acc, nil
}

func (p *Pool) checkPinnedAccountState(acc store.ProviderAccount, modelID string, nowMs int64, excluded map[string]struct{}, maxConcurrency int) error {
	if !acc.Enabled || acc.Status == AccountStatusDisabled {
		return &ProviderError{
			Kind:         ErrNoAvailableAccount,
			Provider:     acc.Provider,
			AccountID:    acc.ID,
			ModelID:      modelID,
			Message:      "绑定账号已停用",
			FriendlyHint: fmt.Sprintf("绑定账号 %s 当前已停用，渠道不可用", acc.ID),
		}
	}
	if acc.Status == AccountStatusLocked {
		return NewAccountLockedError(acc.Provider, acc.ID,
			fmt.Sprintf("绑定账号 %s 处于锁定状态，渠道不可用", acc.ID), nil)
	}
	if acc.Status == AccountStatusReauthRequired || acc.Status == AccountStatusInvalid || acc.Status == AccountStatusExpired {
		return NewAuthExpiredError(acc.Provider, acc.ID, "",
			fmt.Sprintf("绑定账号 %s 登录态已失效或过期，请重新登录，渠道不可用", acc.ID), nil)
	}
	if _, skip := excluded[acc.ID]; skip {
		return &ProviderError{
			Kind:         ErrNoAvailableAccount,
			Provider:     acc.Provider,
			AccountID:    acc.ID,
			ModelID:      modelID,
			Message:      "绑定账号已被排除",
			FriendlyHint: fmt.Sprintf("绑定账号 %s 已被当前请求排除，渠道不可用", acc.ID),
		}
	}
	if IsModelRateLimited(acc, modelID, nowMs) {
		resetAt := ParseRateLimits(acc.RateLimitsJSON)[modelID]
		remain := time.Until(time.UnixMilli(resetAt))
		if remain < 0 {
			remain = 0
		}
		return NewRateLimitError(acc.Provider, modelID, remain, resetAt,
			fmt.Sprintf("绑定账号 %s 在模型 %s 上处于限流冷却中，预计 %s 后恢复", acc.ID, modelID, formatDurationZh(remain)), nil)
	}
	if maxConcurrency > 0 && p.ActiveLeases(acc.ID) >= maxConcurrency {
		return NewRateLimitError(acc.Provider, modelID, 2*time.Second, 0,
			fmt.Sprintf("绑定账号 %s 当前并发占用已满，触发限流等待", acc.ID), nil)
	}
	return nil
}

func (p *Pool) resolvePinnedAccount(ctx context.Context, opts ResolveOptions, pinned PinnedAccount) (*ResolvedAccount, error) {
	if pinned.Provider != "" && !strings.EqualFold(opts.Provider, pinned.Provider) {
		return nil, &ProviderError{
			Kind:         ErrNoAvailableAccount,
			Provider:     opts.Provider,
			AccountID:    pinned.AccountID,
			ModelID:      opts.ModelID,
			Message:      "请求渠道与绑定渠道不一致",
			FriendlyHint: fmt.Sprintf("请求渠道 %s 与绑定渠道 %s 不一致，拒绝回退", opts.Provider, pinned.Provider),
		}
	}
	if !IsSupportedProvider(opts.Provider) {
		return nil, &ProviderError{
			Kind:         ErrProviderNotFound,
			Provider:     opts.Provider,
			ModelID:      opts.ModelID,
			Message:      fmt.Sprintf("不支持的渠道 %q", opts.Provider),
			FriendlyHint: fmt.Sprintf("不支持的渠道 %q", opts.Provider),
		}
	}
	enabled, err := p.IsProviderEnabled(ctx, opts.Provider)
	if err != nil {
		return nil, err
	}
	if !enabled {
		return nil, &ProviderError{
			Kind:         ErrNoAvailableAccount,
			Provider:     opts.Provider,
			AccountID:    pinned.AccountID,
			ModelID:      opts.ModelID,
			Message:      "渠道已停用",
			FriendlyHint: fmt.Sprintf("绑定渠道 %s 当前处于停用状态，渠道不可用", DefaultDisplayName(opts.Provider)),
		}
	}
	acc, err := p.GetAccount(ctx, pinned.AccountID)
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(acc.Provider, opts.Provider) {
		return nil, &ProviderError{
			Kind:         ErrNoAvailableAccount,
			Provider:     opts.Provider,
			AccountID:    pinned.AccountID,
			ModelID:      opts.ModelID,
			Message:      "绑定账号所属渠道与请求渠道不一致",
			FriendlyHint: fmt.Sprintf("绑定账号 %s 属于渠道 %s，与请求渠道 %s 不一致，拒绝串号", pinned.AccountID, acc.Provider, opts.Provider),
		}
	}
	nowMs := p.now().UnixMilli()
	if err := p.checkPinnedAccountState(acc, opts.ModelID, nowMs, opts.ExcludeAccountIDs, opts.MaxConcurrency); err != nil {
		return nil, err
	}
	cred, loadErr := p.LoadCredential(acc)
	if loadErr != nil || len(cred) == 0 {
		return nil, NewAuthExpiredError(opts.Provider, acc.ID, "",
			fmt.Sprintf("绑定账号 %s 本地加密凭据缺失或损坏，请重新登录，渠道不可用", acc.ID), loadErr)
	}
	permLocked := !opts.IsFreeModel && p.IsPermanentCreditsLocked(ctx, opts.Provider)
	liveLookup, liveCache := p.providerLookup()
	useLiveQuota := opts.QuotaReader == nil && !opts.SkipLiveQuota && liveLookup != nil && liveCache != nil
	var quota *QuotaInfo
	if opts.QuotaReader != nil {
		q, qErr := opts.QuotaReader(ctx, acc, cred)
		if qErr != nil || q == nil {
			if permLocked {
				return nil, &ProviderError{
					Kind:         ErrPermanentLocked,
					Provider:     opts.Provider,
					AccountID:    acc.ID,
					ModelID:      opts.ModelID,
					Message:      "已开启永久积分锁且无法确认绑定账号存在临期额度",
					FriendlyHint: fmt.Sprintf("渠道 %s 已开启永久积分锁且无法确认绑定账号 %s 存在临期额度，渠道不可用", DefaultDisplayName(opts.Provider), acc.ID),
				}
			}
		} else {
			q.Normalize(nowMs)
			quota = q
		}
	} else if useLiveQuota {
		if q := p.liveQuota(ctx, acc, cred); q != nil {
			q.Normalize(nowMs)
			quota = q
		} else if permLocked {
			return nil, &ProviderError{
				Kind:         ErrPermanentLocked,
				Provider:     opts.Provider,
				AccountID:    acc.ID,
				ModelID:      opts.ModelID,
				Message:      "已开启永久积分锁且无法确认绑定账号存在临期额度",
				FriendlyHint: fmt.Sprintf("渠道 %s 已开启永久积分锁且无法确认绑定账号 %s 存在临期额度，渠道不可用", DefaultDisplayName(opts.Provider), acc.ID),
			}
		}
	}
	if quota == nil {
		quota = ParseQuotaInfo(acc.QuotaJSON)
	}
	if permLocked {
		if quota == nil || quota.Unknown || quota.UpdatedAt == 0 {
			return nil, &ProviderError{
				Kind:         ErrPermanentLocked,
				Provider:     opts.Provider,
				AccountID:    acc.ID,
				ModelID:      opts.ModelID,
				Message:      "已开启永久积分锁且无法确认绑定账号存在临期额度",
				FriendlyHint: fmt.Sprintf("渠道 %s 已开启永久积分锁且无法确认绑定账号 %s 存在临期额度，渠道不可用", DefaultDisplayName(opts.Provider), acc.ID),
			}
		}
		if !hasExpiringWithinWindow(quota, nowMs) {
			return nil, &ProviderError{
				Kind:         ErrPermanentLocked,
				Provider:     opts.Provider,
				AccountID:    acc.ID,
				ModelID:      opts.ModelID,
				Message:      "绑定账号仅剩永久积分且已开启锁定保护",
				FriendlyHint: fmt.Sprintf("绑定账号 %s 仅剩永久积分且渠道 %s 已开启锁定保护，渠道不可用", acc.ID, DefaultDisplayName(opts.Provider)),
			}
		}
	}
	if opts.PickAccount != nil {
		_ = opts.PickAccount([]string{acc.ID})
	}
	p.mu.Lock()
	balancer := p.sessionBalancer
	p.mu.Unlock()
	if balancer != nil {
		balancer.NoteRequest(acc.Provider, acc.ID)
	}
	lease := p.AcquireLease(acc.Provider, acc.ID, opts.ModelID)
	return &ResolvedAccount{
		Account:    acc,
		Credential: cred,
		Lease:      lease,
		Quota:      quota,
	}, nil
}

// ResolveAccount 按渠道与模型执行共享选号编排：
//  1. 若 ctx 携带 PinnedAccount，严格校验并锁定目标渠道/账号，失败时不静默回退；
//  2. 校验渠道启用态；
//  3. 过滤停用、永久锁定、需重登、已排除、限流冷却中及超过并发上限的账号；
//  4. 若候选为空，精准区分「全部限流」「全部需重登/锁定」与「无账号」，返回带中文友好提示的标准错误；
//  5. 非免费模型且渠道开启永久积分锁定时，跳过仅剩永久积分或已耗尽的账号，绝不静默消耗永久积分；
//  6. 按并发租约数、临期余额/到期时间、剩余额度排序，加载有效 DPAPI 凭据并签发并发租约。
func (p *Pool) ResolveAccount(ctx context.Context, opts ResolveOptions) (*ResolvedAccount, error) {
	if pinned, ok := PinnedAccountFrom(ctx); ok {
		if pinned.Provider != "" && !strings.EqualFold(opts.Provider, pinned.Provider) {
			return nil, &ProviderError{
				Kind:         ErrNoAvailableAccount,
				Provider:     opts.Provider,
				AccountID:    pinned.AccountID,
				ModelID:      opts.ModelID,
				Message:      "请求渠道与绑定渠道不一致",
				FriendlyHint: fmt.Sprintf("请求渠道 %s 与绑定渠道 %s 不一致，拒绝回退", opts.Provider, pinned.Provider),
			}
		}
		if pinned.AccountID != "" {
			return p.resolvePinnedAccount(ctx, opts, pinned)
		}
	}
	if !IsSupportedProvider(opts.Provider) {
		return nil, &ProviderError{
			Kind:         ErrProviderNotFound,
			Provider:     opts.Provider,
			Message:      fmt.Sprintf("不支持的渠道 %q", opts.Provider),
			FriendlyHint: fmt.Sprintf("不支持的渠道 %q", opts.Provider),
		}
	}
	enabled, err := p.IsProviderEnabled(ctx, opts.Provider)
	if err != nil {
		return nil, err
	}
	if !enabled {
		return nil, &ProviderError{
			Kind:         ErrNoAvailableAccount,
			Provider:     opts.Provider,
			ModelID:      opts.ModelID,
			Message:      "渠道已停用",
			FriendlyHint: fmt.Sprintf("渠道 %s 当前处于停用状态，请在渠道中心开启后再试", DefaultDisplayName(opts.Provider)),
		}
	}

	accounts, err := p.repo.ListAccounts(ctx, opts.Provider)
	if err != nil {
		return nil, err
	}
	if len(accounts) == 0 {
		return nil, &ProviderError{
			Kind:         ErrNoAvailableAccount,
			Provider:     opts.Provider,
			ModelID:      opts.ModelID,
			Message:      "渠道下暂无账号",
			FriendlyHint: fmt.Sprintf("渠道 %s 尚未添加账号，请先在渠道中心登录账号", DefaultDisplayName(opts.Provider)),
		}
	}

	nowMs := p.now().UnixMilli()
	var (
		enabledHealthy []store.ProviderAccount
		candidates     []store.ProviderAccount
		reauthCount    int
		lockedCount    int
	)

	for _, acc := range accounts {
		if !acc.Enabled || acc.Status == AccountStatusDisabled {
			continue
		}
		if acc.Status == AccountStatusLocked {
			lockedCount++
			continue
		}
		if acc.Status == AccountStatusReauthRequired || acc.Status == AccountStatusInvalid {
			reauthCount++
			continue
		}
		if _, excluded := opts.ExcludeAccountIDs[acc.ID]; excluded {
			continue
		}
		enabledHealthy = append(enabledHealthy, acc)
		if IsModelRateLimited(acc, opts.ModelID, nowMs) {
			continue
		}
		if opts.MaxConcurrency > 0 && p.ActiveLeases(acc.ID) >= opts.MaxConcurrency {
			continue
		}
		candidates = append(candidates, acc)
	}

	if len(candidates) == 0 {
		if resetAt, cnt, allLimited := AllAccountsRateLimitedForModel(enabledHealthy, opts.ModelID, nowMs); allLimited {
			remain := time.Until(time.UnixMilli(resetAt))
			if remain < 0 {
				remain = 0
			}
			hint := fmt.Sprintf("渠道 %s 全部 %d 个可用账号在模型 %s 上均处于限流冷却中，预计 %s 后恢复",
				DefaultDisplayName(opts.Provider), cnt, opts.ModelID, formatDurationZh(remain))
			return nil, NewRateLimitError(opts.Provider, opts.ModelID, remain, resetAt, hint, nil)
		}
		if len(enabledHealthy) > 0 && opts.MaxConcurrency > 0 {
			return nil, NewRateLimitError(opts.Provider, opts.ModelID, 2*time.Second, 0,
				fmt.Sprintf("渠道 %s 可用账号当前并发已满，请稍后重试", DefaultDisplayName(opts.Provider)), nil)
		}
		if reauthCount > 0 {
			return nil, NewAuthExpiredError(opts.Provider, "", "",
				fmt.Sprintf("渠道 %s 的已启用账号登录态均已失效，请在渠道中心重新登录", DefaultDisplayName(opts.Provider)), nil)
		}
		if lockedCount > 0 {
			return nil, NewAccountLockedError(opts.Provider, "",
				fmt.Sprintf("渠道 %s 的已启用账号均处于锁定状态，请检查账号状态", DefaultDisplayName(opts.Provider)), nil)
		}
		return nil, &ProviderError{
			Kind:         ErrNoAvailableAccount,
			Provider:     opts.Provider,
			ModelID:      opts.ModelID,
			Message:      "无可用启用账号",
			FriendlyHint: fmt.Sprintf("渠道 %s 当前没有已启用的可用账号，请在渠道中心启用或新增账号", DefaultDisplayName(opts.Provider)),
		}
	}

	permLocked := !opts.IsFreeModel && p.IsPermanentCreditsLocked(ctx, opts.Provider)

	// 实时余额读数：注入了查找器时，每个候选账号都查一次余额（缓存只抑制网络请求，
	// 分桶仍按当前时刻现算）。未注入时 liveQuota 恒返回 nil，行为与注入前完全一致。
	liveLookup, liveCache := p.providerLookup()
	useLiveQuota := opts.QuotaReader == nil && !opts.SkipLiveQuota && liveLookup != nil && liveCache != nil

	type scoredCandidate struct {
		acc    store.ProviderAccount
		cred   Credential
		quota  *QuotaInfo
		leases int
		index  int
	}

	scored := make([]scoredCandidate, 0, len(candidates))
	blockedByPermLock := 0
	unconfirmedByPermLock := 0
	// 实时余额读数并发取：缓存未命中时每个账号都要打一次上游余额接口，串行会把
	// 首字延迟按账号数线性放大（JetHub 的选号器同样是并发查余额）。缓存命中时
	// 并发没有额外开销；并发度按账号数封顶，避免账号很多时瞬间打爆上游。
	var (
		liveQuotas []*QuotaInfo
		liveWG     sync.WaitGroup
	)
	if useLiveQuota {
		liveQuotas = make([]*QuotaInfo, len(candidates))
		sem := make(chan struct{}, liveQuotaConcurrency)
		for i, acc := range candidates {
			cred, loadErr := p.LoadCredential(acc)
			if loadErr != nil || len(cred) == 0 {
				continue
			}
			liveWG.Add(1)
			go func(i int, acc store.ProviderAccount, cred Credential) {
				defer liveWG.Done()
				select {
				case sem <- struct{}{}:
				case <-ctx.Done():
					return
				}
				defer func() { <-sem }()
				liveQuotas[i] = p.liveQuota(ctx, acc, cred)
			}(i, acc, cred)
		}
		liveWG.Wait()
	}
	for idx, acc := range candidates {
		cred, loadErr := p.LoadCredential(acc)
		if loadErr != nil || len(cred) == 0 {
			continue
		}
		var quota *QuotaInfo
		if opts.QuotaReader != nil {
			q, qErr := opts.QuotaReader(ctx, acc, cred)
			if qErr != nil || q == nil {
				// 已锁定永久积分时探测失败按 fail-closed 处理，根不信任陈旧缓存。
				if permLocked {
					unconfirmedByPermLock++
					continue
				}
			} else if q != nil {
				q.Normalize(nowMs)
				quota = q
			}
		} else if useLiveQuota {
			// 实时读数优先；查不到时回落快照（未锁永久积分时允许，锁定时按 fail-closed 剔除）。
			if q := liveQuotas[idx]; q != nil {
				q.Normalize(nowMs)
				quota = q
			} else if permLocked {
				unconfirmedByPermLock++
				continue
			}
		}
		if quota == nil {
			quota = ParseQuotaInfo(acc.QuotaJSON)
		}
		if permLocked {
			if quota == nil || quota.Unknown || quota.UpdatedAt == 0 {
				unconfirmedByPermLock++
				continue
			}
			if !hasExpiringWithinWindow(quota, nowMs) {
				blockedByPermLock++
				continue
			}
		}
		scored = append(scored, scoredCandidate{
			acc:    acc,
			cred:   cred,
			quota:  quota,
			leases: p.ActiveLeases(acc.ID),
			index:  idx,
		})
	}

	if len(scored) == 0 {
		if unconfirmedByPermLock > 0 {
			return nil, &ProviderError{
				Kind:         ErrPermanentLocked,
				Provider:     opts.Provider,
				ModelID:      opts.ModelID,
				Message:      "已开启永久积分锁且无法确认该账号存在临期额度",
				FriendlyHint: fmt.Sprintf("渠道 %s 已开启永久积分锁且无法确认该账号存在临期额度，请先在渠道中心探测账号额度或解锁永久积分", DefaultDisplayName(opts.Provider)),
			}
		}
		if blockedByPermLock > 0 {
			return nil, &ProviderError{
				Kind:         ErrPermanentLocked,
				Provider:     opts.Provider,
				ModelID:      opts.ModelID,
				Message:      "仅剩永久积分且已开启锁定保护",
				FriendlyHint: fmt.Sprintf("渠道 %s 已开启「锁定永久积分」，当前账号的限时/赠送额度已耗尽，如需使用永久积分请先在渠道中心解锁", DefaultDisplayName(opts.Provider)),
			}
		}
		return nil, NewAuthExpiredError(opts.Provider, "", "",
			fmt.Sprintf("渠道 %s 候选账号的本地加密凭据缺失或损坏，请重新登录账号", DefaultDisplayName(opts.Provider)), nil)
	}

	sort.SliceStable(scored, func(i, j int) bool {
		a, b := scored[i], scored[j]
		if a.leases != b.leases {
			return a.leases < b.leases
		}
		rankA, expA := balanceRank(a.quota)
		rankB, expB := balanceRank(b.quota)
		if rankA != rankB {
			return rankA < rankB
		}
		if expA != expB {
			if expA == 0 {
				return false
			}
			if expB == 0 {
				return true
			}
			return expA < expB
		}
		if a.acc.ExpiresAt != b.acc.ExpiresAt {
			if a.acc.ExpiresAt == 0 {
				return false
			}
			if b.acc.ExpiresAt == 0 {
				return true
			}
			return a.acc.ExpiresAt < b.acc.ExpiresAt
		}
		remA := quotaRemaining(a.quota)
		remB := quotaRemaining(b.quota)
		if remA != remB {
			return remA > remB
		}
		return a.index < b.index
	})

	// 会话亲和与当日负载溢出：命中会话标识时按 rendezvous 哈希顺序稳定选号，
	// 超阈值账号整组沉底；未注入均衡器或未命中会话时保持原有排序。
	sessionKey := SessionKeyFrom(ctx)
	p.mu.Lock()
	balancer := p.sessionBalancer
	p.mu.Unlock()
	if sessionKey != "" && balancer != nil && balancer.Enabled() {
		ids := make([]string, 0, len(scored))
		for _, c := range scored {
			ids = append(ids, c.acc.ID)
		}
		ordered := balancer.OrderAccountIDs(opts.Provider, sessionKey, ids)
		rank := make(map[string]int, len(ordered))
		for idx, id := range ordered {
			rank[id] = idx
		}
		sort.SliceStable(scored, func(i, j int) bool {
			return rank[scored[i].acc.ID] < rank[scored[j].acc.ID]
		})
	}

	index := 0
	if opts.PickAccount != nil {
		ids := make([]string, len(scored))
		for i, account := range scored {
			ids[i] = account.acc.ID
		}
		index = opts.PickAccount(ids)
	}
	picked := scored[index]
	if balancer != nil {
		balancer.NoteRequest(picked.acc.Provider, picked.acc.ID)
	}
	lease := p.AcquireLease(picked.acc.Provider, picked.acc.ID, opts.ModelID)
	return &ResolvedAccount{
		Account:    picked.acc,
		Credential: picked.cred,
		Lease:      lease,
		Quota:      picked.quota,
	}, nil
}

// hasExpiringWithinWindow 根据资源包明细与当前时间动态重算账号是否仍有临期窗口内到期的积分。
//
// 不再仅信任陈旧的静态 Tier 档位；无 Packages 明细时回退到 ExpiringBalance/ExpiringAt。
func hasExpiringWithinWindow(quota *QuotaInfo, nowMs int64) bool {
	if quota == nil || quota.Unknown {
		return false
	}
	windowMs := ExpiringWindowMs()
	if len(quota.Packages) > 0 {
		for _, pkg := range quota.Packages {
			if !pkg.Active || pkg.Remaining <= 0 || pkg.ExpiresAt <= 0 {
				continue
			}
			if pkg.ExpiresAt <= nowMs {
				continue
			}
			if pkg.ExpiresAt-nowMs < windowMs {
				return true
			}
		}
		return false
	}
	if quota.ExpiringBalance <= 0 {
		return false
	}
	if quota.ExpiringAt <= 0 {
		return true
	}
	return quota.ExpiringAt > nowMs && quota.ExpiringAt-nowMs < windowMs
}

// ProbeAccount 调用渠道的 ProbeQuota 探测指定账号额度（含已停用账号），
// 将最新额度写回数据库并记录 refresh_logs。
func (p *Pool) ProbeAccount(ctx context.Context, provider Provider, accountID string) (*QuotaInfo, error) {
	if provider == nil {
		return nil, &ProviderError{
			Kind:         ErrProviderNotFound,
			AccountID:    accountID,
			Message:      "渠道未注册",
			FriendlyHint: "目标渠道尚未注册，无法执行额度探测",
		}
	}
	acc, err := p.GetAccount(ctx, accountID)
	if err != nil {
		return nil, err
	}
	cred, err := p.LoadCredential(acc)
	if err != nil {
		hint := "本地加密凭据读取失败，请重新登录该账号"
		p.RecordRefreshLog(ctx, store.RefreshLog{
			Provider:  acc.Provider,
			AccountID: acc.ID,
			Action:    ActionProbe,
			Status:    LogStatusFailed,
			Summary:   "读取凭据失败",
			Detail:    err.Error(),
		})
		return nil, NewAuthExpiredError(acc.Provider, acc.ID, "", hint, err)
	}
	quota, err := provider.ProbeQuota(ctx, acc, cred)
	if err != nil {
		hint := FriendlyHintOf(err)
		patch := store.AccountPatch{LastError: &hint}
		if IsAuthExpired(err) {
			// 可静默续期的账号（refreshable=true）在额度探测时遇到临时令牌过期，
			// 只标记为 expired 待后台续期，绝不直接标成终态 reauth_required，
			// 否则会被 Refresher 跳过而永久卡死在「需重新登录」。
			st := AccountStatusReauthRequired
			if acc.Refreshable {
				st = AccountStatusExpired
			}
			patch.Status = &st
		}
		_, _ = p.UpdateAccount(ctx, acc.ID, patch)
		p.RecordRefreshLog(ctx, store.RefreshLog{
			Provider:  acc.Provider,
			AccountID: acc.ID,
			Action:    ActionProbe,
			Status:    LogStatusFailed,
			Summary:   "额度探测失败",
			Detail:    err.Error(),
		})
		return nil, err
	}
	nowMs := p.now().UnixMilli()
	if quota == nil {
		quota = &QuotaInfo{Unknown: true, UpdatedAt: nowMs}
	} else {
		quota.Normalize(nowMs)
	}
	rawQuota, _ := json.Marshal(quota)
	emptyErr := ""
	patch := store.AccountPatch{
		Quota:     rawQuota,
		LastError: &emptyErr,
	}
	if acc.Status == AccountStatusExpired || acc.Status == AccountStatusReauthRequired {
		st := AccountStatusOK
		patch.Status = &st
	}
	_, _ = p.UpdateAccount(ctx, acc.ID, patch)
	// 手动探测是权威读数：把它写进选号缓存，否则下一次选号仍会用探测前的旧余额
	// （缓存命中就不打上游了），用户会看到「刚探测完排序却没变」。
	p.writeQuotaCache(acc.Provider, acc.ID, quota)
	return quota, nil
}

// writeQuotaCache 把一份已知成功的额度读数写进选号缓存；未注入缓存时静默忽略。
func (p *Pool) writeQuotaCache(provider, accountID string, quota *QuotaInfo) {
	p.mu.Lock()
	cache := p.quotaCache
	p.mu.Unlock()
	if cache != nil && quota != nil {
		cache.Write(provider, accountID, quota)
	}
}

// RecordRefreshLog 追加一条活动日志到 refresh_logs 并触发 OnRefreshLog 回调。
func (p *Pool) RecordRefreshLog(ctx context.Context, entry store.RefreshLog) store.RefreshLog {
	if entry.Ts == 0 {
		entry.Ts = p.now().UnixMilli()
	}
	saved, err := p.repo.AppendRefreshLog(ctx, entry)
	if err != nil {
		return entry
	}
	p.mu.Lock()
	cb := p.hooks.OnRefreshLog
	p.mu.Unlock()
	if cb != nil {
		cb(saved)
	}
	return saved
}

// ParseQuotaInfo 解析账号的 quota_json，空对象或无效 JSON 返回 nil。
func ParseQuotaInfo(raw json.RawMessage) *QuotaInfo {
	if len(raw) == 0 || string(raw) == "{}" {
		return nil
	}
	var q QuotaInfo
	if err := json.Unmarshal(raw, &q); err != nil {
		return nil
	}
	if q.Remaining == 0 && q.Total == 0 && q.Unit == "" && !q.Unknown && q.Tier == "" && q.UpdatedAt == 0 {
		return nil
	}
	return &q
}

// balanceRank 返回余额分档排序权重（越小越优先）及最早到期时间戳。
// 优先消耗每日赠送与临期积分，再消耗永久积分，最后为未知或耗尽档。
func balanceRank(q *QuotaInfo) (rank int, expiringAt int64) {
	if q == nil || q.Unknown {
		return 4, 0
	}
	switch q.Tier {
	case BalanceTierDaily:
		return 0, q.ResetAt
	case BalanceTierExpiring:
		return 1, q.ExpiringAt
	case BalanceTierFree:
		return 2, 0
	case BalanceTierPermanent:
		return 3, 0
	case BalanceTierExhausted:
		return 5, 0
	default:
		if q.ExpiringBalance > 0 {
			return 1, q.ExpiringAt
		}
		if q.DailyBalance > 0 {
			return 0, q.ResetAt
		}
		if q.LongTermBalance > 0 {
			return 3, 0
		}
		if q.PermanentBalance > 0 {
			return 3, 0
		}
		return 4, 0
	}
}

func quotaRemaining(q *QuotaInfo) float64 {
	if q == nil || q.Unknown {
		return -1
	}
	return q.Remaining
}

func providerDefaultOrder(provider string) int {
	for i, id := range supportedProviders {
		if id == provider {
			return i
		}
	}
	return len(supportedProviders)
}

func generateAccountID(provider string) string {
	var buf [6]byte
	_, _ = rand.Read(buf[:])
	return fmt.Sprintf("%s-%s", provider, hex.EncodeToString(buf[:]))
}

func toInt64(v any) (int64, bool) {
	switch n := v.(type) {
	case float64:
		return int64(n), true
	case int64:
		return n, true
	case int:
		return int64(n), true
	case json.Number:
		i, err := n.Int64()
		return i, err == nil
	default:
		return 0, false
	}
}
