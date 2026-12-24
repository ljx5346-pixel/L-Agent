package daemon

import (
	"context"
	"errors"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/llm"
	"github.com/ljx5346-pixel/L-Agent/internal/providers/core"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

const (
	// accountTestPrompt 是推理连通性实测使用的最小提示词。
	accountTestPrompt = "只回答两个字：收到"
	// accountTestTimeout 是单次推理连通性测试的超时上限。
	accountTestTimeout = 60 * time.Second
)

// setPermanentLock 开启或关闭指定渠道的永久积分锁并广播最新卡片。
func (s *providerService) setPermanentLock(ctx context.Context, p api.ProviderPermanentLockParams) (api.ProviderPermanentLockResult, error) {
	provider := strings.TrimSpace(p.Provider)
	if provider == "" {
		return api.ProviderPermanentLockResult{}, rpc.InvalidParams("provider 不能为空")
	}
	if !core.IsSupportedProvider(provider) {
		return api.ProviderPermanentLockResult{}, providerNotFound(provider)
	}
	if !core.SupportsPermanentLock(provider) {
		return api.ProviderPermanentLockResult{}, rpc.InvalidParams("该渠道不支持锁定永久积分")
	}
	s.mu.Lock()
	pool := s.pool
	s.mu.Unlock()
	if pool == nil {
		return api.ProviderPermanentLockResult{}, providerServiceUnavailable()
	}
	if err := pool.SetPermanentCreditsLocked(ctx, provider, p.Locked); err != nil {
		return api.ProviderPermanentLockResult{}, mapProviderError(err)
	}
	s.publishProvidersChanged()
	return api.ProviderPermanentLockResult{
		Provider:   provider,
		Locked:     p.Locked,
		WindowDays: core.ExpiringWindowDays(),
	}, nil
}

// setProviderOrder 持久化渠道自定义展示顺序。
func (s *providerService) setProviderOrder(ctx context.Context, p api.ProviderOrderSetParams) error {
	s.mu.Lock()
	pool := s.pool
	s.mu.Unlock()
	if pool == nil {
		return providerServiceUnavailable()
	}
	if err := pool.SaveProviderOrder(ctx, p.Providers); err != nil {
		return mapProviderError(err)
	}
	s.publishProvidersChanged()
	return nil
}

// reorderAccounts 持久化某渠道下账号优先级顺序。
func (s *providerService) reorderAccounts(ctx context.Context, p api.AccountReorderParams) error {
	provider := strings.TrimSpace(p.Provider)
	if provider == "" {
		return rpc.InvalidParams("provider 不能为空")
	}
	if !core.IsSupportedProvider(provider) {
		return providerNotFound(provider)
	}
	s.mu.Lock()
	pool := s.pool
	s.mu.Unlock()
	if pool == nil {
		return providerServiceUnavailable()
	}
	if err := pool.ReorderAccounts(ctx, provider, p.AccountIDs); err != nil {
		return mapProviderError(err)
	}
	s.publishProvidersChanged()
	return nil
}

// setAccountProxy 设置或清空单账号出口代理 URL。
func (s *providerService) setAccountProxy(ctx context.Context, p api.AccountSetProxyParams) error {
	accountID := strings.TrimSpace(p.AccountID)
	if accountID == "" {
		return rpc.InvalidParams("accountId 不能为空")
	}
	if err := core.ValidateProxyURL(p.ProxyURL); err != nil {
		return rpc.InvalidParams(err.Error())
	}
	s.mu.Lock()
	pool := s.pool
	s.mu.Unlock()
	if pool == nil {
		return providerServiceUnavailable()
	}
	if _, err := pool.UpdateAccountProxy(ctx, accountID, p.ProxyURL); err != nil {
		return mapProviderError(err)
	}
	s.publishProvidersChanged()
	return nil
}

// testAccount 使用真实渠道适配器发送最小对话请求实测推理连通性与耗时。
func (s *providerService) testAccount(ctx context.Context, p api.AccountTestParams) (api.AccountTestResult, error) {
	accountID := strings.TrimSpace(p.AccountID)
	if accountID == "" {
		return api.AccountTestResult{}, rpc.InvalidParams("accountId 不能为空")
	}
	s.mu.Lock()
	pool, registry := s.pool, s.registry
	s.mu.Unlock()
	if pool == nil || registry == nil {
		return api.AccountTestResult{}, providerServiceUnavailable()
	}
	acc, err := pool.GetAccount(ctx, accountID)
	if err != nil {
		return api.AccountTestResult{}, mapProviderError(err)
	}
	prov, ok := registry.Get(acc.Provider)
	if !ok {
		return api.AccountTestResult{}, providerNotFound(acc.Provider)
	}
	cred, err := pool.LoadCredential(acc)
	if err != nil {
		return api.AccountTestResult{
			OK:    false,
			Error: core.FriendlyHintOf(err),
		}, nil
	}
	modelID, err := s.pickTestModel(ctx, registry, prov, acc, cred, p.ModelID)
	if err != nil {
		return api.AccountTestResult{OK: false, Error: err.Error()}, nil
	}
	reply, latency, callErr := probeAccountInference(ctx, prov, acc, cred, modelID)
	if callErr != nil {
		return api.AccountTestResult{
			OK:        false,
			LatencyMs: latency,
			Error:     core.FriendlyHintOf(callErr),
		}, nil
	}
	return api.AccountTestResult{OK: true, LatencyMs: latency, Reply: reply}, nil
}

// retestAccount 对限流账号（单个或某渠道全部限流账号）发最小请求实测，成功则清除限流记录。
func (s *providerService) retestAccount(ctx context.Context, p api.AccountRetestParams) (api.AccountRetestResult, error) {
	accountID := strings.TrimSpace(p.AccountID)
	provider := strings.TrimSpace(p.Provider)
	if accountID == "" && provider == "" {
		return api.AccountRetestResult{}, rpc.InvalidParams("须指定账号或渠道")
	}
	s.mu.Lock()
	pool, registry := s.pool, s.registry
	s.mu.Unlock()
	if pool == nil || registry == nil {
		return api.AccountRetestResult{}, providerServiceUnavailable()
	}
	var accounts []store.ProviderAccount
	if accountID != "" {
		acc, err := pool.GetAccount(ctx, accountID)
		if err != nil {
			return api.AccountRetestResult{}, mapProviderError(err)
		}
		accounts = []store.ProviderAccount{acc}
	} else {
		list, err := pool.ListAccounts(ctx, provider)
		if err != nil {
			return api.AccountRetestResult{}, mapProviderError(err)
		}
		accounts = list
	}
	res := api.AccountRetestResult{Items: []api.AccountRetestItem{}}
	nowMs := time.Now().UnixMilli()
	for _, acc := range accounts {
		limits := core.ParseRateLimits(acc.RateLimitsJSON)
		models := make([]string, 0, len(limits))
		for modelID, resetAt := range limits {
			if resetAt > nowMs {
				models = append(models, modelID)
			}
		}
		sort.Strings(models)
		if len(models) == 0 {
			continue
		}
		prov, ok := registry.Get(acc.Provider)
		if !ok {
			for _, modelID := range models {
				res.Items = append(res.Items, api.AccountRetestItem{
					AccountID: acc.ID, ModelID: modelID, Error: "渠道适配器未注册",
				})
			}
			continue
		}
		cred, credErr := pool.LoadCredential(acc)
		if credErr != nil {
			for _, modelID := range models {
				res.Items = append(res.Items, api.AccountRetestItem{
					AccountID: acc.ID, ModelID: modelID, Error: core.FriendlyHintOf(credErr),
				})
			}
			continue
		}
		for _, modelID := range models {
			_, latency, callErr := probeAccountInference(ctx, prov, acc, cred, modelID)
			item := api.AccountRetestItem{
				AccountID: acc.ID,
				ModelID:   modelID,
				OK:        callErr == nil,
				LatencyMs: latency,
			}
			if callErr != nil {
				item.Error = core.FriendlyHintOf(callErr)
			} else if _, clearErr := pool.ClearRateLimits(ctx, acc.ID, modelID); clearErr == nil {
				item.Cleared = true
				res.ClearedCount++
			}
			res.Items = append(res.Items, item)
		}
	}
	if res.ClearedCount > 0 {
		s.publishProvidersChanged()
	}
	return res, nil
}

// resetAccount 无网络请求直接清除单个账号或某渠道全部账号的限流冷却。
func (s *providerService) resetAccount(ctx context.Context, p api.AccountResetParams) (api.AccountResetResult, error) {
	accountID := strings.TrimSpace(p.AccountID)
	provider := strings.TrimSpace(p.Provider)
	if accountID == "" && provider == "" {
		return api.AccountResetResult{}, rpc.InvalidParams("须指定账号或渠道")
	}
	s.mu.Lock()
	pool := s.pool
	s.mu.Unlock()
	if pool == nil {
		return api.AccountResetResult{}, providerServiceUnavailable()
	}
	var accounts []store.ProviderAccount
	if accountID != "" {
		acc, err := pool.GetAccount(ctx, accountID)
		if err != nil {
			return api.AccountResetResult{}, mapProviderError(err)
		}
		accounts = []store.ProviderAccount{acc}
	} else {
		list, err := pool.ListAccounts(ctx, provider)
		if err != nil {
			return api.AccountResetResult{}, mapProviderError(err)
		}
		accounts = list
	}
	res := api.AccountResetResult{}
	for _, acc := range accounts {
		cleared, err := pool.ClearRateLimits(ctx, acc.ID)
		if err != nil {
			return api.AccountResetResult{}, mapProviderError(err)
		}
		res.ClearedCount += cleared
	}
	if res.ClearedCount > 0 {
		s.publishProvidersChanged()
	}
	return res, nil
}

// pickTestModel 为探活挑选一个可用模型：显式指定 > 限流标记中的模型 > 目录首个可用模型。
func (s *providerService) pickTestModel(
	ctx context.Context,
	registry *core.Registry,
	prov core.Provider,
	acc store.ProviderAccount,
	cred core.Credential,
	requested string,
) (string, error) {
	if model := strings.TrimSpace(requested); model != "" {
		return model, nil
	}
	limits := core.ParseRateLimits(acc.RateLimitsJSON)
	if len(limits) > 0 {
		ids := make([]string, 0, len(limits))
		for id := range limits {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		return ids[0], nil
	}
	models, err := registry.ListProviderModels(ctx, acc.Provider)
	if err == nil {
		for _, model := range models {
			if !model.Disabled && !model.Dead && strings.TrimSpace(model.ID) != "" {
				return model.ID, nil
			}
		}
	}
	if list, listErr := prov.ListModels(ctx, acc, cred); listErr == nil {
		for _, model := range list {
			if strings.TrimSpace(model.ID) != "" {
				return model.ID, nil
			}
		}
	}
	return "", errors.New("渠道没有可测试的模型")
}

// probeAccountInference 用最小对话请求实测一次推理并汇总返回文本与耗时。
func probeAccountInference(
	ctx context.Context,
	prov core.Provider,
	acc store.ProviderAccount,
	cred core.Credential,
	modelID string,
) (string, int64, error) {
	callCtx, cancel := context.WithTimeout(ctx, accountTestTimeout)
	defer cancel()
	started := time.Now()
	stream, err := prov.Stream(callCtx, acc, cred, llm.ChatRequest{
		Model: modelID,
		Messages: []llm.Message{{
			Role:    llm.RoleUser,
			Content: accountTestPrompt,
		}},
	})
	if err != nil {
		return "", time.Since(started).Milliseconds(), err
	}
	defer func() { _ = stream.Close() }()
	var reply strings.Builder
	for {
		event, nextErr := stream.Next()
		if nextErr != nil {
			if errors.Is(nextErr, io.EOF) {
				break
			}
			return reply.String(), time.Since(started).Milliseconds(), nextErr
		}
		switch event.Type {
		case llm.EventTextDelta:
			reply.WriteString(event.Text)
		case llm.EventDone:
			return strings.TrimSpace(reply.String()), time.Since(started).Milliseconds(), nil
		}
	}
	return strings.TrimSpace(reply.String()), time.Since(started).Milliseconds(), nil
}
