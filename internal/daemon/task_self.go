package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/executor"
	"github.com/ljx5346-pixel/L-Agent/internal/providers/aggregate"
	pcore "github.com/ljx5346-pixel/L-Agent/internal/providers/core"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// taskExecutorContract 从持久化记录恢复本次执行的结果契约；
// 旧记录未保存结果模式时按 dev-pro 六字段处理，保证旧 CLI 行为不变。
func taskExecutorContract(rec store.Dispatch) (*executor.ResultContract, error) {
	return storedResultContract(rec.ResultMode, rec.ResultSchema)
}

// prepareTaskSelfSession 为一次 self 任务单独创建 executor 会话，并绑定模型与推理强度。
// 显式模型坐标跳过默认档位校验并在创建时持久化选择；档位模式沿用档位解析。
// 若运行携带渠道或账号绑定，则在会话创建前再次复核可用性与身份，避免排队期间状态变化导致串号。
// 会话模式为 executor，执行器不注册 dispatch 工具，因而不会再次下发。
func (s *sessionService) prepareTaskSelfSession(ctx context.Context, opts executorRunOptions) (store.Session, error) {
	if strings.TrimSpace(opts.Prompt) == "" {
		return store.Session{}, rpc.InvalidParams("下发 prompt 不能为空")
	}
	if opts.Dispatch != nil && opts.Dispatch.selected != nil {
		keyCopy := *opts.Dispatch.selected
		if strings.TrimSpace(keyCopy.Provider) != "" || strings.TrimSpace(keyCopy.AccountID) != "" {
			if _, err := s.bindSelfCandidate(ctx, &keyCopy); err != nil {
				return store.Session{}, err
			}
			// 内置渠道直连坐标（<provider>/<model>）直接走 provider 来源，确保路由不跨越到其他渠道。
			if pcore.IsSupportedProvider(keyCopy.Provider) && strings.HasPrefix(keyCopy.ModelID, keyCopy.Provider+"/") {
				if err := s.verifyCatalogModel(api.ModelSourceProvider, keyCopy.ModelID); err != nil {
					return store.Session{}, err
				}
				return s.createSessionWithTask(ctx, api.SessionCreateParams{
					WorkspacePath: opts.WorkspacePath,
					Mode:          api.SessionModeExecutor,
					Title:         opts.Title,
					ModelSource:   api.ModelSourceProvider,
					ModelID:       keyCopy.ModelID,
					Reasoning:     keyCopy.Reasoning,
				}, opts.TaskID)
			}
		}
	}
	binding, err := s.resolveTaskModel(opts.Tier, opts.ModelSource, opts.ModelID, opts.Reasoning)
	if err != nil {
		return store.Session{}, err
	}
	return s.createSessionWithTask(ctx, api.SessionCreateParams{
		WorkspacePath: opts.WorkspacePath,
		Tier:          binding.Tier,
		Mode:          api.SessionModeExecutor,
		Title:         opts.Title,
		ModelSource:   binding.ModelSource,
		ModelID:       binding.ModelID,
		Reasoning:     binding.Reasoning,
	}, opts.TaskID)
}

// selfTierName 目录中的档位名称是榜单展示名，真正路由到本机配置的短名在 self --tier 坐标中。
func selfTierName(name, coord string) (string, error) {
	args := strings.Fields(coord)
	if len(args) == 0 && name != "" {
		return name, nil
	}
	if len(args) > 0 && args[0] == dispatchExecutorSelf {
		args = args[1:]
	}
	if len(args) != 2 || args[0] != "--tier" {
		return "", rpc.TierUnavailable("self 档位坐标无效：" + coord)
	}
	return args[1], nil
}

// bindSelfCandidate 校验内置 self 候选的档位、模型、渠道与账号绑定可用性。
// 当返回 rateLimited=true 时表示候选处于限流冷却，其余错误表示不可用或不支持绑定。
// 为保持与任务计划快照的键一致，不改写 key.Provider 与 key.AccountID。
func (s *sessionService) bindSelfCandidate(ctx context.Context, key *api.ModelCandidateKey) (bool, error) {
	tier, err := selfTierName(key.TierName, key.Coord)
	if err != nil {
		return false, err
	}
	_, resolved, err := s.resolveTier(tier)
	if err != nil {
		return false, err
	}
	provider := strings.TrimSpace(key.Provider)
	accountID := strings.TrimSpace(key.AccountID)
	modelID := strings.TrimSpace(key.ModelID)

	if provider == "" && accountID == "" {
		if modelID != "" && modelID != resolved.Model {
			return false, rpc.TierUnavailable("目录模型或渠道与实际档位不一致")
		}
		key.ModelID = resolved.Model
		if key.Reasoning == "" {
			key.Reasoning = resolved.Reasoning
			if isDeepSeekModelName(key.ModelID) {
				key.Reasoning = defaultDeepSeekReasoningFor(api.SessionModeExecutor, key.Reasoning)
			}
		}
		return false, nil
	}

	// 内置 myagent 端点走渠道中心账号池，允许按渠道与账号绑定；静态 API Key 端点不支持按账号绑定。
	if resolved.Endpoint != store.MyAgentEndpointName {
		if accountID != "" {
			return false, rpc.TierUnavailable(fmt.Sprintf("内置档位 %s 使用静态端点 %s，不支持绑定账号 %s，渠道不可用", tier, resolved.Endpoint, accountID))
		}
		if provider != "" && !strings.EqualFold(provider, resolved.Endpoint) {
			return false, rpc.TierUnavailable("目录模型或渠道与实际档位不一致")
		}
		if modelID != "" && modelID != resolved.Model {
			return false, rpc.TierUnavailable("目录模型或渠道与实际档位不一致")
		}
		key.ModelID = resolved.Model
		if key.Reasoning == "" {
			key.Reasoning = resolved.Reasoning
			if isDeepSeekModelName(key.ModelID) {
				key.Reasoning = defaultDeepSeekReasoningFor(api.SessionModeExecutor, key.Reasoning)
			}
		}
		return false, nil
	}

	// myagent 端点且仅指定端点名本身（未指定账号或渠道中心渠道）沿用原行为。
	if accountID == "" && strings.EqualFold(provider, store.MyAgentEndpointName) {
		if modelID != "" && modelID != resolved.Model {
			return false, rpc.TierUnavailable("目录模型或渠道与实际档位不一致")
		}
		key.ModelID = resolved.Model
		if key.Reasoning == "" {
			key.Reasoning = resolved.Reasoning
			if isDeepSeekModelName(key.ModelID) {
				key.Reasoning = defaultDeepSeekReasoningFor(api.SessionModeExecutor, key.Reasoning)
			}
		}
		return false, nil
	}

	checkModel := modelID
	if checkModel == "" {
		checkModel = resolved.Model
	} else if checkModel != resolved.Model {
		if provider == "" || !pcore.IsSupportedProvider(provider) || !strings.HasPrefix(checkModel, provider+"/") {
			return false, rpc.TierUnavailable("目录模型或渠道与实际档位不一致")
		}
	}

	if rateLimited, bindErr := s.checkSelfChannelBinding(ctx, provider, accountID, checkModel); bindErr != nil {
		return rateLimited, bindErr
	}

	if key.ModelID == "" {
		key.ModelID = resolved.Model
	}
	if key.Reasoning == "" {
		key.Reasoning = resolved.Reasoning
		if isDeepSeekModelName(key.ModelID) {
			key.Reasoning = defaultDeepSeekReasoningFor(api.SessionModeExecutor, key.Reasoning)
		}
	}
	return false, nil
}

// checkSelfChannelBinding 复核渠道中心渠道/账号对目标模型的当前可用性。
// 返回 (rateLimited, err)，错误文案包含可被重选分类识别的限流或渠道不可用说明，且绝不携带凭据。
func (s *sessionService) checkSelfChannelBinding(ctx context.Context, provider, accountID, modelID string) (bool, error) {
	pool := s.providerPool()
	if pool == nil {
		return false, rpc.TierUnavailable("内置渠道账号池尚未就绪，渠道不可用")
	}
	provider = strings.TrimSpace(provider)
	accountID = strings.TrimSpace(accountID)
	modelID = strings.TrimSpace(modelID)

	if provider == "" && accountID != "" {
		acc, err := pool.GetAccount(ctx, accountID)
		if err != nil {
			return false, rpc.TierUnavailable(pcore.FriendlyHintOf(err))
		}
		provider = acc.Provider
	}
	if !pcore.IsSupportedProvider(provider) {
		return false, rpc.TierUnavailable(fmt.Sprintf("渠道 %s 不在内置账号池支持范围内，不支持绑定，渠道不可用", provider))
	}

	if strings.HasPrefix(modelID, provider+"/") {
		realID := strings.TrimPrefix(modelID, provider+"/")
		_, err := pool.CheckAccountBinding(ctx, provider, accountID, realID, false, 0)
		return errors.Is(err, pcore.ErrRateLimited), wrapChannelBindingErr(err)
	}

	if strings.HasPrefix(modelID, aggregate.RoutePrefix+"/") {
		logicalID := strings.TrimPrefix(modelID, aggregate.RoutePrefix+"/")
		if engine := s.aggregateEngine(); engine != nil {
			models, listErr := engine.ListModels(ctx)
			if listErr == nil {
				for _, m := range models {
					if m.ID != logicalID {
						continue
					}
					var matched []aggregate.Candidate
					for _, cand := range m.Candidates {
						if strings.EqualFold(cand.Provider, provider) && (cand.State == "" || cand.State == aggregate.StateAllowed) {
							matched = append(matched, cand)
						}
					}
					if len(matched) == 0 {
						return false, rpc.TierUnavailable(fmt.Sprintf("渠道 %s 当前未提供聚合模型 %s，渠道不可用", pcore.DefaultDisplayName(provider), logicalID))
					}
					var (
						firstErr   error
						rateErr    error
					)
					for _, cand := range matched {
						_, err := pool.CheckAccountBinding(ctx, provider, accountID, cand.RealID, cand.Free, 0)
						if err == nil {
							return false, nil
						}
						if errors.Is(err, pcore.ErrRateLimited) && rateErr == nil {
							rateErr = err
						}
						if firstErr == nil {
							firstErr = err
						}
					}
					if rateErr != nil {
						return true, wrapChannelBindingErr(rateErr)
					}
					return false, wrapChannelBindingErr(firstErr)
				}
			}
		}
		_, err := pool.CheckAccountBinding(ctx, provider, accountID, "", false, 0)
		return errors.Is(err, pcore.ErrRateLimited), wrapChannelBindingErr(err)
	}

	_, err := pool.CheckAccountBinding(ctx, provider, accountID, modelID, false, 0)
	return errors.Is(err, pcore.ErrRateLimited), wrapChannelBindingErr(err)
}

func wrapChannelBindingErr(err error) error {
	if err == nil {
		return nil
	}
	hint := strings.TrimSpace(pcore.FriendlyHintOf(err))
	if hint == "" {
		hint = err.Error()
	}
	if !strings.Contains(hint, "限流") && !strings.Contains(hint, "渠道不可用") {
		hint += "，渠道不可用"
	}
	return rpc.TierUnavailable(hint)
}

func selfModelMatches(resolved resolvedSessionModel, key api.ModelCandidateKey) bool {
	if key.ModelID != "" && resolved.model != key.ModelID {
		return false
	}
	provider := strings.TrimSpace(key.Provider)
	if provider == "" {
		return true
	}
	if pcore.IsSupportedProvider(provider) {
		if resolved.source == api.ModelSourceProvider {
			return strings.EqualFold(resolved.provider, provider)
		}
		if resolved.source == api.ModelSourceTier && resolved.provider == store.MyAgentEndpointName {
			return true
		}
		return false
	}
	return strings.EqualFold(resolved.provider, provider)
}
