package daemon

import (
	"context"
	"encoding/json"
	"sync"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/providers/core"
)

type endpointBalanceSnapshot struct {
	updatedAt int64
	result    api.EndpointsBalanceResult
}

func (s *providerService) balances(ctx context.Context, force bool) (api.ProvidersBalancesResult, error) {
	// 仅串行化显式刷新，打开页面不能等待正在联网的探测。
	if force {
		s.balanceRefreshMu.Lock()
		defer s.balanceRefreshMu.Unlock()
	}
	s.mu.Lock()
	pool, registry, endpoints := s.pool, s.registry, s.endpoints
	s.mu.Unlock()
	if pool == nil || registry == nil || endpoints == nil {
		return api.ProvidersBalancesResult{}, providerServiceUnavailable()
	}
	configs, err := pool.ListConfigs(ctx)
	if err != nil {
		return api.ProvidersBalancesResult{}, mapProviderError(err)
	}
	accounts, err := pool.ListAccounts(ctx, "")
	if err != nil {
		return api.ProvidersBalancesResult{}, mapProviderError(err)
	}
	result := api.ProvidersBalancesResult{
		ExpiringWindowDays: core.ExpiringWindowDays(),
		Providers:          make([]api.ProviderBalanceRow, len(configs)),
		Official:           []api.OfficialBalanceRow{},
	}
	sem := make(chan struct{}, 3)
	var wg sync.WaitGroup
	for i, cfg := range configs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()
			row := api.ProviderBalanceRow{Provider: cfg.Provider, Name: registry.DisplayName(cfg.Provider), Enabled: cfg.Enabled, EnabledModels: []string{}, Accounts: []api.ProviderBalanceAccount{}}
			listModels := registry.CachedProviderModels
			if force {
				listModels = registry.ListProviderModels
			}
			models, modelErr := listModels(ctx, cfg.Provider)
			if modelErr != nil {
				row.Error = modelErr.Error()
			}
			if cfg.Enabled {
				for _, model := range models {
					if !model.Disabled && !model.Dead {
						row.EnabledModels = append(row.EnabledModels, model.ID)
					}
				}
			}
			prov, ok := registry.Get(cfg.Provider)
			for _, acc := range accounts {
				if acc.Provider != cfg.Provider {
					continue
				}
				item := api.ProviderBalanceAccount{ID: acc.ID, Status: acc.Status, Nickname: acc.Nickname, Enabled: acc.Enabled, ExpiresAt: acc.ExpiresAt, Refreshable: acc.Refreshable, OrderIndex: acc.OrderIndex, ProxyURL: core.MaskProxyURL(acc.ProxyURL), RateLimits: core.ParseRateLimits(acc.RateLimitsJSON), Quota: acc.QuotaJSON}
				if force && ok {
					quota, err := pool.ProbeAccount(ctx, prov, acc.ID)
					if err != nil {
						item.Error = err.Error()
					} else {
						item.Quota, _ = json.Marshal(quota)
						if acc.Status == core.AccountStatusExpired || acc.Status == core.AccountStatusReauthRequired {
							item.Status = core.AccountStatusOK
						}
					}
				} else if !ok {
					item.Error = "渠道适配器未注册"
				}
				row.Accounts = append(row.Accounts, item)
			}
			result.Providers[i] = row
		}(i)
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return api.ProvidersBalancesResult{}, err
	}
	official, err := endpoints.repo.List(ctx)
	if err != nil {
		return api.ProvidersBalancesResult{}, err
	}
	for _, ep := range official {
		if !ep.Enabled || !ep.SupportsBalance {
			continue
		}
		row := api.OfficialBalanceRow{ID: ep.ID, Name: ep.Name}
		if force {
			balance, err := endpoints.balance(ctx, api.EndpointsBalanceParams{ID: ep.ID})
			if err != nil {
				balance.Error = err.Error()
			}
			row.Result = balance
		} else {
			endpoints.balanceMu.RLock()
			snapshot, ok := endpoints.balances[ep.ID]
			endpoints.balanceMu.RUnlock()
			if ok && snapshot.updatedAt == ep.UpdatedAt {
				row.Result = snapshot.result
			} else {
				row.Unqueried = true
			}
		}
		result.Official = append(result.Official, row)
	}
	if err := ctx.Err(); err != nil {
		return api.ProvidersBalancesResult{}, err
	}
	return result, nil
}
