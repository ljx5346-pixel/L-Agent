package daemon

import (
	"context"
	"fmt"
	"strings"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/executor"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
	"github.com/ljx5346-pixel/L-Agent/internal/selection"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// taskModelBinding 在档位模式下只传档位和推理强度，避免会话把校验用的模型标识当成显式路由。
type taskModelBinding struct {
	Tier        string
	ModelSource string
	ModelID     string
	Reasoning   string
}

// normalizeModelCoordinate 校验显式模型坐标的格式与推理强度，返回规范化后的取值。
// 与 session.set_model 共用同一套取值规则，覆盖聚合、指定渠道与官方端点。
func normalizeModelCoordinate(source, modelID, reasoning string) (string, string, string, error) {
	src := strings.ToLower(strings.TrimSpace(source))
	id := strings.TrimSpace(modelID)
	r := strings.TrimSpace(reasoning)
	switch src {
	case api.ModelSourceAggregate:
		if !strings.HasPrefix(id, "aggregate/") || len(id) <= len("aggregate/") {
			return "", "", "", rpc.InvalidParams("aggregate 来源的 modelId 须形如 aggregate/<模型>")
		}
	case api.ModelSourceProvider:
		prefix, rest, ok := strings.Cut(id, "/")
		if !ok || strings.TrimSpace(prefix) == "" || strings.TrimSpace(rest) == "" {
			return "", "", "", rpc.InvalidParams("provider 来源的 modelId 须形如 <渠道>/<模型>")
		}
	case api.ModelSourceOfficial:
		if !strings.HasPrefix(id, "official:") {
			return "", "", "", rpc.InvalidParams("official 来源的 modelId 须形如 official:<端点ID>/<模型>")
		}
	case api.ModelSourceTier:
		return "", "", "", rpc.InvalidParams("显式模型坐标不接受 tier 来源，档位模式请省略 modelSource 与 modelId")
	default:
		return "", "", "", rpc.InvalidParams(fmt.Sprintf("modelSource 只接受 aggregate、provider 或 official，实际为 %q", source))
	}
	if r != "" {
		switch r {
		case "low", "medium", "high", "max":
		default:
			return "", "", "", rpc.InvalidParams(fmt.Sprintf("reasoning 只接受 low、medium、high 或 max，实际为 %q", reasoning))
		}
	}
	return src, id, r, nil
}

// resolveTaskModel 仅解析已经受理的模型。新任务绑定具体档位，旧任务仍可携带显式模型。
func (s *sessionService) resolveTaskModel(tier, source, modelID, reasoning string) (taskModelBinding, error) {
	tier = strings.TrimSpace(tier)
	src := strings.TrimSpace(source)
	id := strings.TrimSpace(modelID)
	if src == store.ModelSourceTier || src == "" && id == "" {
		if tier == "" {
			return taskModelBinding{}, rpc.TierUnavailable("任务缺少已受理档位")
		}
		_, target, err := s.resolveTier(tier)
		if err != nil {
			return taskModelBinding{}, err
		}
		if id != "" && id != target.Model {
			return taskModelBinding{}, rpc.TierUnavailable("已受理档位的模型已发生变化")
		}
		return taskModelBinding{Tier: tier, ModelSource: store.ModelSourceTier, Reasoning: reasoning}, nil
	}
	if tier != "" {
		return taskModelBinding{}, rpc.InvalidParams("tier 与 modelSource/modelId 只能二选一")
	}
	if src == "" || id == "" {
		return taskModelBinding{}, rpc.InvalidParams("显式模型坐标须同时提供 modelSource 与 modelId")
	}
	normalizedSource, normalizedID, normalizedReasoning, err := normalizeModelCoordinate(src, id, reasoning)
	if err != nil {
		return taskModelBinding{}, err
	}
	probe := store.Session{
		Tier:        tier,
		ModelSource: normalizedSource,
		ModelID:     normalizedID,
		Reasoning:   normalizedReasoning,
	}
	resolved, err := s.resolveSessionTarget(probe)
	if err != nil {
		return taskModelBinding{}, err
	}
	if err := s.verifyCatalogModel(normalizedSource, normalizedID); err != nil {
		return taskModelBinding{}, err
	}
	reasoningOut := normalizedReasoning
	if reasoningOut == "" {
		reasoningOut = strings.TrimSpace(resolved.reasoning)
	}
	return taskModelBinding{
		Tier:        tier,
		ModelSource: normalizedSource,
		ModelID:     normalizedID,
		Reasoning:   reasoningOut,
	}, nil
}

// verifyCatalogModel 复用 sessionModels 的模型目录确认显式模型确实可选；
// 目录缺失时返回模型不可用原因，避免启动后才发现模型不存在。
func (s *sessionService) verifyCatalogModel(source, modelID string) error {
	res, err := s.sessionModels(context.Background())
	if err != nil {
		return mapStoreError(err)
	}
	switch source {
	case api.ModelSourceAggregate:
		for _, m := range res.Aggregate {
			if m.ID == modelID {
				return nil
			}
		}
		return rpc.TierUnavailable(fmt.Sprintf("聚合模型 %q 当前不可用：未出现在聚合模型目录中", modelID))
	case api.ModelSourceProvider:
		provider, _, _ := strings.Cut(modelID, "/")
		for _, p := range res.Providers {
			if p.Provider != provider {
				continue
			}
			if p.HealthyAccounts == 0 {
				return rpc.TierUnavailable(fmt.Sprintf("渠道 %q 当前没有可用账号", provider))
			}
			for _, m := range p.Models {
				if m.ID == modelID {
					return nil
				}
			}
			return rpc.TierUnavailable(fmt.Sprintf("渠道 %q 的模型 %q 当前不可用：未出现在可用模型目录中", provider, modelID))
		}
		return rpc.TierUnavailable(fmt.Sprintf("渠道 %q 当前不可用：未启用或不存在", provider))
	case api.ModelSourceOfficial:
		rest := strings.TrimPrefix(modelID, "official:")
		endpointID, _, ok := strings.Cut(rest, "/")
		if !ok {
			return rpc.TierUnavailable(fmt.Sprintf("官方模型标识 %q 不合法", modelID))
		}
		for _, ep := range res.Official {
			if ep.EndpointID != endpointID {
				continue
			}
			for _, m := range ep.Models {
				if m.ID == modelID {
					return nil
				}
			}
			return rpc.TierUnavailable(fmt.Sprintf("官方端点 %q 的模型 %q 当前不可用：未出现在可用模型目录中", endpointID, modelID))
		}
		return rpc.TierUnavailable(fmt.Sprintf("官方端点 %q 当前不可用：未启用、不存在或未配置 API Key", endpointID))
	}
	return rpc.TierUnavailable(fmt.Sprintf("模型来源 %q 不受支持", source))
}

// selectionCatalog 按策略版本取分数与成本，实时核对目录可用性。self 没有外部模板行。
func (s *dispatchService) selectionCatalog(ctx context.Context, profiles []store.SelectionCostProfile, policy api.SelectionPolicyConfig) ([]selection.CandidateInput, map[string]executor.Template, error) {
	rows, err := s.d.executors.ListTemplates(ctx)
	if err != nil {
		return nil, nil, mapStoreError(err)
	}
	templates := make(map[string]executor.Template, len(rows))
	for _, row := range rows {
		if row.HostKind == store.ExecutorHostExternalCLI {
			templates[row.Name] = executor.TemplateFromStore(row)
		}
	}
	scores, err := s.d.executors.ListScores(ctx, "")
	if err != nil {
		return nil, nil, mapStoreError(err)
	}
	availability := make(map[store.SelectionProfileKey]string, len(scores))
	for _, score := range scores {
		availability[store.SelectionProfileKey{TemplateName: score.TemplateName, TierName: score.TierName}] = score.Readiness
	}
	inputs := make([]selection.CandidateInput, 0, len(profiles))
	for _, p := range profiles {
		profile := api.SelectionCostProfile{
			Executor: p.TemplateName, TierName: p.TierName, Provider: p.Provider, AccountID: p.AccountID,
			ModelFamily: p.ModelFamily, ModelID: p.ModelID, Version: p.Version, Reasoning: p.Reasoning,
			RelativeCost: api.RelativeCost{Amount: p.RelativeCost, Known: p.RelativeCost != nil, LegacyPrice: p.LegacyPrice, Source: p.CostSource},
			Capabilities: p.Capabilities, Readiness: p.Readiness, MetricScores: make(map[string]api.MetricValue, len(p.MetricScores)),
		}
		for name, m := range p.MetricScores {
			profile.MetricScores[name] = api.MetricValue{Known: m.Value != nil, Value: m.Value, Source: m.Source, SourceNote: m.SourceNote}
		}
		input := selection.CandidateFromCostProfile(profile, p.Coord, policy.LegacyPriceMap)
		base := store.SelectionProfileKey{TemplateName: p.TemplateName, TierName: p.TierName}
		if state := availability[base]; state != store.ScoreReadinessReady {
			input.Readiness = state
		}
		input.Readiness = strings.ToLower(input.Readiness)
		if input.Readiness == selection.ReadinessReady {
			var (
				unavailable error
				rateLimited bool
			)
			switch {
			case p.TemplateName == dispatchExecutorSelf:
				rateLimited, unavailable = s.sessions.bindSelfCandidate(ctx, &input.Key)
			default:
				tpl, ok := templates[p.TemplateName]
				if !ok {
					unavailable = fmt.Errorf("执行器模板不存在")
				} else {
					unavailable = validateExternalCandidate(tpl, input.Key)
					if unavailable == nil && (p.Provider != "" || p.AccountID != "") {
						unavailable = checkExternalAccountBinding(ctx, s.d, tpl, input.Key, "")
					}
				}
			}
			if rateLimited {
				input.RateLimited = true
				if unavailable != nil {
					input.ExcludedByPolicy = true
					input.ExcludedByPolicyNote = unavailable.Error()
				}
			} else if unavailable != nil {
				input.Readiness = api.ExclusionReasonNotReady
				input.ExcludedByPolicy = true
				input.ExcludedByPolicyNote = unavailable.Error()
			}
		}
		inputs = append(inputs, input)
	}
	return inputs, templates, nil
}
