// 渠道注册中心、交互式登录会话管理与渠道总览快照聚合。
//
// 部分设计与实现翻译/借鉴自 JetHub（MIT License, Copyright (c) 2026 Jet）。
package core

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// 登录会话状态常量，与 internal/api 的 LoginStatus* 取值对齐。
const (
	LoginStatusRunning   = "running"
	LoginStatusDone      = "done"
	LoginStatusError     = "error"
	LoginStatusCancelled = "cancelled"
)

// LoginTicket 描述已启动的登录会话句柄。
type LoginTicket struct {
	LoginID   string `json:"loginId"`
	Provider  string `json:"provider"`
	AccountID string `json:"accountId,omitempty"`
	Status    string `json:"status"`
	StartedAt int64  `json:"startedAt"`
}

// LoginEvent 是推送给上层的完整登录进度事件（附带 LoginID 与 Provider）。
type LoginEvent struct {
	LoginID  string `json:"loginId"`
	Provider string `json:"provider"`
	LoginProgress
}

// ProviderQuotaSummary 是渠道级别的额度聚合汇总，用于渠道卡片展示。
type ProviderQuotaSummary struct {
	Remaining float64 `json:"remaining"`
	Total     float64 `json:"total"`
	Unit      string  `json:"unit"`
	Unknown   bool    `json:"unknown"`
}

// ProviderSummary 是渠道总览中的单张渠道卡片聚合快照。
type ProviderSummary struct {
	SupportsCheckin       bool                 `json:"supportsCheckin"`
	SupportsOnboarding    bool                 `json:"supportsOnboarding"`
	SupportsPermanentLock bool                 `json:"supportsPermanentLock"`
	PermanentLocked       bool                 `json:"permanentLocked"`
	EnabledModelCount     int                  `json:"enabledModelCount"`
	TotalModelCount       int                  `json:"totalModelCount"`
	Provider              string               `json:"provider"`
	DisplayName           string               `json:"displayName"`
	Enabled               bool                 `json:"enabled"`
	OrderIndex            int                  `json:"orderIndex"`
	Registered            bool                 `json:"registered"`
	AccountCount          int                  `json:"accountCount"`
	HealthyCount          int                  `json:"healthyCount"`
	EnabledCount          int                  `json:"enabledCount"`
	Quota                 ProviderQuotaSummary `json:"quota"`
	LastRefreshAt         int64                `json:"lastRefreshAt"`
	LastError             string               `json:"lastError"`
}

type ProviderModelState struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	ContextWindow int    `json:"context_window"`
	Reasoning     bool   `json:"reasoning"`
	Disabled      bool   `json:"disabled"`
	Dead          bool   `json:"dead"`
	DeadReason    string `json:"dead_reason"`
	DeadAt        int64  `json:"dead_at"`
}

type modelCatalogCache struct {
	models    []ModelInfo
	fetchedAt time.Time
}

// SeedProviderModels 复用聚合预热的单账号目录供界面展示，不替代模型管理页的多账号合并结果。
func (r *Registry) SeedProviderModels(provider string, models []ModelInfo) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.modelCatalogs[provider].fetchedAt.IsZero() {
		r.modelCatalogs[provider] = modelCatalogCache{models: slices.Clone(models)}
	}
}

// CachedProviderModels 仅使用本地目录与最新禁用设置，目录过期也不在展示路径请求上游。
func (r *Registry) CachedProviderModels(ctx context.Context, provider string) ([]ProviderModelState, error) {
	r.mu.RLock()
	cached, ok := r.modelCatalogs[provider]
	r.mu.RUnlock()
	if !ok {
		return nil, nil
	}
	return r.modelStates(ctx, provider, cached.models)
}

func (r *Registry) ListProviderModels(ctx context.Context, provider string) ([]ProviderModelState, error) {
	prov, ok := r.Get(provider)
	if !ok {
		return nil, ErrProviderNotFound
	}
	r.mu.RLock()
	cached, cachedOK := r.modelCatalogs[provider]
	r.mu.RUnlock()
	models := cached.models
	if !cachedOK || r.now().Sub(cached.fetchedAt) >= 120*time.Second {
		accounts, err := r.pool.ListAccounts(ctx, provider)
		if err != nil {
			return nil, err
		}
		models = nil
		var lastErr error
		seenModels := make(map[string]bool)
		success := false
		for _, acc := range accounts {
			cred, err := r.pool.LoadCredential(acc)
			if err != nil {
				lastErr = err
				continue
			}
			accountModels, err := prov.ListModels(ctx, acc, cred)
			if err == nil {
				success = true
				if models == nil {
					models = []ModelInfo{}
				}
				for _, model := range accountModels {
					if !seenModels[model.ID] {
						models = append(models, model)
						seenModels[model.ID] = true
					}
				}
				continue
			}
			lastErr = err
		}
		if !success && lastErr != nil {
			return nil, lastErr
		}
		if models != nil {
			r.mu.Lock()
			r.modelCatalogs[provider] = modelCatalogCache{models: models, fetchedAt: r.now()}
			r.mu.Unlock()
		}
	}
	return r.modelStates(ctx, provider, models)
}

func (r *Registry) modelStates(ctx context.Context, provider string, models []ModelInfo) ([]ProviderModelState, error) {
	settings, err := r.pool.Repo().ModelSettings(ctx, provider)
	if err != nil {
		return nil, err
	}
	out := make([]ProviderModelState, 0, len(models)+len(settings.DeadModels))
	seen := make(map[string]bool)
	for _, model := range models {
		dead, isDead := settings.DeadModels[model.ID]
		out = append(out, ProviderModelState{ID: model.ID, Name: model.DisplayName, ContextWindow: model.ContextWindow, Reasoning: model.SupportsReasoning, Disabled: slices.Contains(settings.DisabledModels, model.ID), Dead: isDead, DeadReason: dead.Reason, DeadAt: dead.At})
		seen[model.ID] = true
	}
	for id, dead := range settings.DeadModels {
		if !seen[id] {
			out = append(out, ProviderModelState{ID: id, Name: id, Disabled: slices.Contains(settings.DisabledModels, id), Dead: true, DeadReason: dead.Reason, DeadAt: dead.At})
		}
	}
	for _, id := range settings.DisabledModels {
		if !seen[id] {
			if _, dead := settings.DeadModels[id]; !dead {
				out = append(out, ProviderModelState{ID: id, Name: id, Disabled: true})
			}
		}
	}
	return out, nil
}

// OverviewSnapshot 是渠道中心的聚合快照（6 家渠道卡片 + 全部账号元数据）。
type OverviewSnapshot struct {
	Providers []ProviderSummary       `json:"providers"`
	Accounts  []store.ProviderAccount `json:"accounts"`
}

type activeLoginSession struct {
	ticket LoginTicket
	cancel context.CancelFunc
}

// Registry 统一管理已注册的 Provider 实例、进行中的登录会话与渠道总览快照。
type Registry struct {
	pool      *Pool
	scheduler *RefreshScheduler
	now       func() time.Time

	mu            sync.RWMutex
	providers     map[string]Provider
	modelCatalogs map[string]modelCatalogCache
	logins        map[string]*activeLoginSession // loginID -> session
	byProv        map[string]string              // provider -> loginID（防同渠道并发重复登录）
	byAccount     map[string]string              // accountID -> loginID（防同账号并发重登）
}

// NewRegistry 创建渠道注册中心；scheduler 可为 nil（后续经 SetScheduler 绑定）。
func NewRegistry(pool *Pool, scheduler *RefreshScheduler) *Registry {
	return &Registry{
		pool:          pool,
		scheduler:     scheduler,
		now:           time.Now,
		providers:     make(map[string]Provider),
		modelCatalogs: make(map[string]modelCatalogCache),
		logins:        make(map[string]*activeLoginSession),
		byProv:        make(map[string]string),
		byAccount:     make(map[string]string),
	}
}

func (r *Registry) InvalidateProviderModels(provider string) {
	r.mu.Lock()
	delete(r.modelCatalogs, provider)
	r.mu.Unlock()
}

// SetScheduler 绑定静默续期调度器，使登录成功后自动清除退避并唤醒调度。
func (r *Registry) SetScheduler(s *RefreshScheduler) {
	r.mu.Lock()
	r.scheduler = s
	r.mu.Unlock()
}

// Register 注册一个渠道适配器；空 ID 返回错误，重复注册覆盖旧实例。
func (r *Registry) Register(p Provider) error {
	if p == nil || p.ID() == "" {
		return errors.New("渠道实例或渠道 ID 不能为空")
	}
	r.mu.Lock()
	r.providers[p.ID()] = p
	r.mu.Unlock()
	return nil
}

// Get 按渠道 ID 获取已注册的 Provider 实例。
func (r *Registry) Get(provider string) (Provider, bool) {
	r.mu.RLock()
	p, ok := r.providers[provider]
	r.mu.RUnlock()
	return p, ok
}

// Has 判断渠道适配器是否已注册。
func (r *Registry) Has(provider string) bool {
	_, ok := r.Get(provider)
	return ok
}

// DisplayName 返回渠道展示名（优先取已注册适配器，缺省用内置品牌名）。
func (r *Registry) DisplayName(provider string) string {
	if p, ok := r.Get(provider); ok && p.DisplayName() != "" {
		return p.DisplayName()
	}
	return DefaultDisplayName(provider)
}

// List 按缺省渠道顺序返回所有已注册的 Provider 实例。
func (r *Registry) List() []Provider {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Provider, 0, len(r.providers))
	seen := make(map[string]struct{}, len(r.providers))
	for _, id := range supportedProviders {
		if p, ok := r.providers[id]; ok {
			out = append(out, p)
			seen[id] = struct{}{}
		}
	}
	for id, p := range r.providers {
		if _, ok := seen[id]; !ok {
			out = append(out, p)
		}
	}
	return out
}

// StartLogin 为指定渠道（或既有账号 accountID 重登）启动异步交互式登录会话。
// 同一渠道或同一账号已有进行中的登录时返回 ErrLoginInProgress。
// onEvent 在登录推进、完成、失败或取消时被调用。
func (r *Registry) StartLogin(
	parentCtx context.Context,
	provider string,
	accountID string,
	onEvent func(LoginEvent),
) (LoginTicket, error) {
	prov, ok := r.Get(provider)
	if !ok {
		return LoginTicket{}, &ProviderError{
			Kind:         ErrProviderNotFound,
			Provider:     provider,
			Message:      fmt.Sprintf("渠道 %s 未注册", provider),
			FriendlyHint: fmt.Sprintf("渠道 %s 尚未启用或未注册适配器，暂不支持登录", r.DisplayName(provider)),
		}
	}
	if accountID != "" && r.pool != nil {
		acc, err := r.pool.GetAccount(parentCtx, accountID)
		if err != nil {
			return LoginTicket{}, err
		}
		if acc.Provider != provider {
			return LoginTicket{}, &ProviderError{
				Kind:         ErrAccountNotFound,
				Provider:     provider,
				AccountID:    accountID,
				Message:      "账号不属于指定渠道",
				FriendlyHint: "目标账号与所选渠道不匹配",
			}
		}
	}

	r.mu.Lock()
	if existingID, busy := r.byProv[provider]; busy {
		r.mu.Unlock()
		return LoginTicket{}, &ProviderError{
			Kind:         ErrLoginInProgress,
			Provider:     provider,
			Message:      fmt.Sprintf("渠道 %s 已有进行中的登录会话 %s", provider, existingID),
			FriendlyHint: fmt.Sprintf("渠道 %s 当前已有登录流程正在进行，请先完成或取消", r.DisplayName(provider)),
		}
	}
	if accountID != "" {
		if existingID, busy := r.byAccount[accountID]; busy {
			r.mu.Unlock()
			return LoginTicket{}, &ProviderError{
				Kind:         ErrLoginInProgress,
				Provider:     provider,
				AccountID:    accountID,
				Message:      fmt.Sprintf("账号 %s 已有进行中的登录会话 %s", accountID, existingID),
				FriendlyHint: "该账号正在重新登录中，请先完成或取消当前流程",
			}
		}
	}

	loginID := generateLoginID()
	loginCtx, cancel := context.WithCancel(parentCtx)
	ticket := LoginTicket{
		LoginID:   loginID,
		Provider:  provider,
		AccountID: accountID,
		Status:    LoginStatusRunning,
		StartedAt: r.now().UnixMilli(),
	}
	r.logins[loginID] = &activeLoginSession{ticket: ticket, cancel: cancel}
	r.byProv[provider] = loginID
	if accountID != "" {
		r.byAccount[accountID] = loginID
	}
	r.mu.Unlock()

	go r.runLoginSession(loginCtx, cancel, prov, ticket, onEvent)
	return ticket, nil
}

// CancelLogin 取消指定 LoginID 的进行中登录会话；会话不存在返回 false。
func (r *Registry) CancelLogin(loginID string) bool {
	r.mu.Lock()
	sess, ok := r.logins[loginID]
	r.mu.Unlock()
	if !ok {
		return false
	}
	sess.cancel()
	return true
}

// ActiveLogin 返回指定渠道当前进行中的登录句柄。
func (r *Registry) ActiveLogin(provider string) (LoginTicket, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	id, ok := r.byProv[provider]
	if !ok {
		return LoginTicket{}, false
	}
	sess, ok := r.logins[id]
	if !ok {
		return LoginTicket{}, false
	}
	return sess.ticket, true
}

// ListActiveLogins 返回全部进行中的登录会话句柄。
func (r *Registry) ListActiveLogins() []LoginTicket {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]LoginTicket, 0, len(r.logins))
	for _, s := range r.logins {
		out = append(out, s.ticket)
	}
	return out
}

func (r *Registry) runLoginSession(
	ctx context.Context,
	cancel context.CancelFunc,
	prov Provider,
	ticket LoginTicket,
	onEvent func(LoginEvent),
) {
	defer cancel()
	defer r.cleanupLogin(ticket.LoginID, ticket.Provider, ticket.AccountID)

	stepNum := 0
	emit := func(p LoginProgress) {
		if p.Step <= 0 {
			stepNum++
			p.Step = stepNum
		} else if p.Step > stepNum {
			stepNum = p.Step
		}
		if onEvent != nil {
			onEvent(LoginEvent{
				LoginID:       ticket.LoginID,
				Provider:      ticket.Provider,
				LoginProgress: p,
			})
		}
	}

	res, err := prov.Login(ctx, func(p LoginProgress) {
		p.Done = false
		emit(p)
	})
	if err != nil {
		if errors.Is(err, context.Canceled) {
			if r.pool != nil {
				r.pool.RecordRefreshLog(context.Background(), store.RefreshLog{
					Provider:  ticket.Provider,
					AccountID: ticket.AccountID,
					Action:    ActionLogin,
					Status:    LogStatusSkipped,
					Summary:   "用户取消登录",
				})
			}
			emit(LoginProgress{
				Message:      "登录已取消",
				Done:         true,
				Error:        "登录已取消",
				FriendlyHint: "已取消本次登录流程",
			})
			return
		}
		hint := FriendlyHintOf(err)
		if r.pool != nil {
			r.pool.RecordRefreshLog(context.Background(), store.RefreshLog{
				Provider:  ticket.Provider,
				AccountID: ticket.AccountID,
				Action:    ActionLogin,
				Status:    LogStatusFailed,
				Summary:   "登录失败：" + hint,
				Detail:    err.Error(),
			})
		}
		emit(LoginProgress{
			Message:      "登录失败",
			Done:         true,
			Error:        err.Error(),
			FriendlyHint: hint,
		})
		return
	}

	if res == nil || len(res.Credential) == 0 {
		errMsg := "登录流程未返回有效凭据"
		emit(LoginProgress{
			Message:      "登录失败",
			Done:         true,
			Error:        errMsg,
			FriendlyHint: "登录完成但未获取到凭据，请重试",
		})
		return
	}

	savedAcc, saveErr := r.persistLoginResult(context.Background(), ticket, res)
	if saveErr != nil {
		emit(LoginProgress{
			Message:      "保存账号凭据失败",
			Done:         true,
			Error:        saveErr.Error(),
			FriendlyHint: "登录已授权，但保存本地加密凭据失败：" + saveErr.Error(),
		})
		return
	}

	r.mu.RLock()
	sched := r.scheduler
	r.mu.RUnlock()
	if sched != nil {
		sched.NotifyAccountAdded(savedAcc.ID)
	}

	if r.pool != nil {
		summary := "账号登录成功"
		if savedAcc.Nickname != "" {
			summary = fmt.Sprintf("账号 %s 登录成功", savedAcc.Nickname)
		}
		r.pool.RecordRefreshLog(context.Background(), store.RefreshLog{
			Provider:  savedAcc.Provider,
			AccountID: savedAcc.ID,
			Action:    ActionLogin,
			Status:    LogStatusOK,
			Summary:   summary,
		})
	}

	doneMsg := "登录成功"
	if savedAcc.Nickname != "" {
		doneMsg = fmt.Sprintf("登录成功：%s", savedAcc.Nickname)
	}
	emit(LoginProgress{
		Message:      doneMsg,
		Done:         true,
		FriendlyHint: "账号已加密保存并加入调度池",
	})
}

func (r *Registry) persistLoginResult(ctx context.Context, ticket LoginTicket, res *LoginResult) (store.ProviderAccount, error) {
	if r.pool == nil {
		return store.ProviderAccount{
			ID:       firstNonEmpty(ticket.AccountID, res.AccountID),
			Provider: ticket.Provider,
			Nickname: res.Nickname,
		}, nil
	}

	nowMs := r.now().UnixMilli()
	targetID := firstNonEmpty(ticket.AccountID, res.AccountID)
	var acc store.ProviderAccount
	if targetID != "" {
		if existing, err := r.pool.GetAccount(ctx, targetID); err == nil {
			acc = existing
		}
	}
	acc.ID = targetID
	acc.Provider = ticket.Provider
	if res.Nickname != "" {
		acc.Nickname = res.Nickname
	}
	acc.Enabled = true
	acc.Refreshable = res.Refreshable
	acc.Status = AccountStatusOK
	acc.LastError = ""
	acc.ExpiresAt = res.ExpiresAt
	acc.LastRefreshAt = nowMs
	if res.Quota != nil {
		res.Quota.Normalize(nowMs)
		if raw, err := json.Marshal(res.Quota); err == nil {
			acc.QuotaJSON = raw
		}
	}
	if len(res.Meta) > 0 {
		acc.MetaJSON = res.Meta
	}
	return r.pool.UpsertAccount(ctx, acc, res.Credential)
}

func (r *Registry) cleanupLogin(loginID, provider, accountID string) {
	r.mu.Lock()
	delete(r.logins, loginID)
	if r.byProv[provider] == loginID {
		delete(r.byProv, provider)
	}
	if accountID != "" && r.byAccount[accountID] == loginID {
		delete(r.byAccount, accountID)
	}
	r.mu.Unlock()
}

// Overview 聚合 6 家渠道的启用态、账号健康度、额度汇总与最近续期/失败状态，
// 供上层 daemon 直接组装 providers.overview 响应。
func (r *Registry) Overview(ctx context.Context) (OverviewSnapshot, error) {
	if r.pool == nil {
		return OverviewSnapshot{}, errors.New("账号池未初始化")
	}
	configs, err := r.pool.ListConfigs(ctx)
	if err != nil {
		return OverviewSnapshot{}, err
	}
	accounts, err := r.pool.ListAccounts(ctx, "")
	if err != nil {
		return OverviewSnapshot{}, err
	}

	byProv := make(map[string][]store.ProviderAccount, len(configs))
	for _, acc := range accounts {
		byProv[acc.Provider] = append(byProv[acc.Provider], acc)
	}

	cards := make([]ProviderSummary, 0, len(configs))
	for _, cfg := range configs {
		provAccounts := byProv[cfg.Provider]
		card := ProviderSummary{
			Provider:              cfg.Provider,
			DisplayName:           r.DisplayName(cfg.Provider),
			Enabled:               cfg.Enabled,
			OrderIndex:            cfg.OrderIndex,
			Registered:            r.Has(cfg.Provider),
			AccountCount:          len(provAccounts),
			Quota:                 ProviderQuotaSummary{Unknown: true},
			SupportsCheckin:       SupportsDailyCheckin(cfg.Provider),
			SupportsOnboarding:    SupportsOnboarding(cfg.Provider),
			SupportsPermanentLock: SupportsPermanentLock(cfg.Provider),
			PermanentLocked:       SupportsPermanentLock(cfg.Provider) && r.pool.IsPermanentCreditsLocked(ctx, cfg.Provider),
		}
		if models, err := r.CachedProviderModels(ctx, cfg.Provider); err == nil {
			card.TotalModelCount = len(models)
			if cfg.Enabled {
				for _, model := range models {
					if !model.Disabled && !model.Dead {
						card.EnabledModelCount++
					}
				}
			}
		}
		var (
			hasQuota    bool
			remSum      float64
			totSum      float64
			quotaUnit   string
			lastRefresh int64
			lastErr     string
		)
		for _, acc := range provAccounts {
			if acc.Enabled {
				card.EnabledCount++
				if acc.Status == AccountStatusOK {
					card.HealthyCount++
				}
			}
			if acc.LastRefreshAt > lastRefresh {
				lastRefresh = acc.LastRefreshAt
			}
			if acc.LastError != "" && lastErr == "" {
				lastErr = acc.LastError
			}
			if q := ParseQuotaInfo(acc.QuotaJSON); q != nil && !q.Unknown {
				hasQuota = true
				remSum += q.Remaining
				totSum += q.Total
				if quotaUnit == "" && q.Unit != "" {
					quotaUnit = q.Unit
				}
			}
		}
		if hasQuota {
			card.Quota = ProviderQuotaSummary{
				Remaining: remSum,
				Total:     totSum,
				Unit:      quotaUnit,
				Unknown:   false,
			}
		}
		card.LastRefreshAt = lastRefresh
		card.LastError = lastErr
		cards = append(cards, card)
	}

	return OverviewSnapshot{
		Providers: cards,
		Accounts:  accounts,
	}, nil
}

func generateLoginID() string {
	var buf [8]byte
	_, _ = rand.Read(buf[:])
	return "login-" + hex.EncodeToString(buf[:])
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
