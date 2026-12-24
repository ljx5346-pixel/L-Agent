package daemon

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/providers/core"
	"github.com/ljx5346-pixel/L-Agent/internal/providers/ledger"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

func (s *providerService) checkin(ctx context.Context, params api.ProvidersCheckinParams) (api.ProvidersCheckinResult, error) {
	s.mu.Lock()
	pool, registry := s.pool, s.registry
	s.mu.Unlock()
	if pool == nil || registry == nil {
		return api.ProvidersCheckinResult{}, providerServiceUnavailable()
	}
	if params.Provider != "" && !core.SupportsDailyCheckin(params.Provider) {
		return api.ProvidersCheckinResult{}, rpc.InvalidParams("该渠道不支持签到")
	}
	accounts, err := pool.ListAccounts(ctx, params.Provider)
	if err != nil {
		return api.ProvidersCheckinResult{}, mapProviderError(err)
	}
	if params.AccountID != "" {
		acc, err := pool.GetAccount(ctx, params.AccountID)
		if err != nil {
			return api.ProvidersCheckinResult{}, mapProviderError(err)
		}
		if params.Provider != "" && params.Provider != acc.Provider {
			return api.ProvidersCheckinResult{}, rpc.InvalidParams("账号不属于指定渠道")
		}
		if !core.SupportsDailyCheckin(acc.Provider) {
			return api.ProvidersCheckinResult{}, rpc.InvalidParams("该渠道不支持签到")
		}
		accounts = []store.ProviderAccount{acc}
	}
	result := api.ProvidersCheckinResult{Items: []api.ProviderCheckinItem{}, Totals: map[string]float64{}}
	for _, acc := range accounts {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		if !core.SupportsDailyCheckin(acc.Provider) {
			continue
		}
		enabled, err := pool.IsProviderEnabled(ctx, acc.Provider)
		if err != nil {
			return result, err
		}
		if !enabled && params.Provider == "" && params.AccountID == "" {
			continue
		}
		item := api.ProviderCheckinItem{Provider: acc.Provider, AccountID: acc.ID}
		prov, ok := registry.Get(acc.Provider)
		if !ok {
			item.Error = "渠道适配器未注册"
		} else if checker, ok := prov.(core.CheckinProvider); !ok {
			item.Error = "渠道签到尚未实现"
		} else if cred, err := pool.LoadCredential(acc); err != nil {
			item.Error = err.Error()
		} else if outcome, err := checker.DailyCheckin(ctx, acc, cred); err != nil {
			item.Error = err.Error()
		} else if outcome == nil {
			item.Error = "签到未返回结果"
		} else {
			item.Claimed, item.AlreadyClaimed, item.Amount, item.Unit, item.Message = outcome.Claimed, outcome.AlreadyClaimed, outcome.Amount, outcome.Unit, outcome.Message
			if outcome.Claimed {
				result.Totals[outcome.Unit] += outcome.Amount
				// 登记到账：任务对账器把本次领取所在采样区间内的余额上升直接认定为到账，
				// 避免同一区间既有消耗又有到账时净变化把消耗吃掉。
				ledger.RecordCreditClaim(acc.Provider, acc.ID, outcome.Amount, time.Now().UnixMilli())
			}
			if outcome.Claimed || outcome.AlreadyClaimed {
				if _, err := pool.ProbeAccount(ctx, prov, acc.ID); err != nil {
					item.Message += fmt.Sprintf("；余额刷新失败：%v", err)
				}
			}
		}
		status := core.LogStatusOK
		if item.Error != "" {
			status = core.LogStatusFailed
		}
		pool.RecordRefreshLog(ctx, store.RefreshLog{Provider: acc.Provider, AccountID: acc.ID, Action: core.ActionCheckin, Status: status, Summary: item.Message, Detail: item.Error})
		result.Items = append(result.Items, item)
	}
	return result, nil
}

// claimOnboarding 领取渠道一次性新手/登录奖励。
func (s *providerService) claimOnboarding(ctx context.Context, p api.ProvidersOnboardingClaimParams) (api.ProvidersOnboardingClaimResult, error) {
	s.mu.Lock()
	pool, registry := s.pool, s.registry
	s.mu.Unlock()
	if pool == nil || registry == nil {
		return api.ProvidersOnboardingClaimResult{}, providerServiceUnavailable()
	}
	accountID := strings.TrimSpace(p.AccountID)
	if accountID == "" {
		return api.ProvidersOnboardingClaimResult{}, rpc.InvalidParams("accountId 不能为空")
	}
	acc, err := pool.GetAccount(ctx, accountID)
	if err != nil {
		return api.ProvidersOnboardingClaimResult{}, mapProviderError(err)
	}
	if provider := strings.TrimSpace(p.Provider); provider != "" && provider != acc.Provider {
		return api.ProvidersOnboardingClaimResult{}, rpc.InvalidParams("账号不属于指定渠道")
	}
	if !core.SupportsOnboarding(acc.Provider) {
		return api.ProvidersOnboardingClaimResult{}, rpc.InvalidParams("该渠道不支持领取新手/登录奖励")
	}
	prov, ok := registry.Get(acc.Provider)
	if !ok {
		return api.ProvidersOnboardingClaimResult{}, providerNotFound(acc.Provider)
	}
	claimer, ok := prov.(core.OnboardingProvider)
	if !ok {
		return api.ProvidersOnboardingClaimResult{}, rpc.InvalidParams("该渠道尚未实现新手奖励领取")
	}
	cred, err := pool.LoadCredential(acc)
	if err != nil {
		return api.ProvidersOnboardingClaimResult{}, mapProviderError(err)
	}
	outcome, err := claimer.ClaimOnboarding(ctx, acc, cred)
	if err != nil {
		return api.ProvidersOnboardingClaimResult{}, mapProviderError(err)
	}
	res := api.ProvidersOnboardingClaimResult{
		Provider:  acc.Provider,
		AccountID: acc.ID,
		Unit:      "积分",
	}
	if outcome != nil {
		res.Claimed, res.AlreadyClaimed = outcome.Claimed, outcome.AlreadyClaimed
		res.Amount, res.Unit, res.Message = outcome.Amount, outcome.Unit, outcome.Message
		if res.Claimed {
			// 登记到账：新手奖励同样会让余额上升，对账器据此不把上升算成负消耗。
			ledger.RecordCreditClaim(acc.Provider, acc.ID, res.Amount, time.Now().UnixMilli())
		}
	}
	if res.Claimed || res.AlreadyClaimed {
		_, _ = pool.ProbeAccount(ctx, prov, acc.ID)
	}
	status := core.LogStatusOK
	pool.RecordRefreshLog(ctx, store.RefreshLog{
		Provider:  acc.Provider,
		AccountID: acc.ID,
		Action:    core.ActionOnboarding,
		Status:    status,
		Summary:   res.Message,
	})
	s.publishProvidersChanged()
	return res, nil
}
