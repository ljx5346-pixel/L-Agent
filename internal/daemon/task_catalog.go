package daemon

import (
	"context"
	"fmt"
	"strings"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// taskModelBinding 是一次任务执行在启动前确定的模型坐标：显式模型保留来源、标识与推理强度，
// 档位模式只保留档位名。
type taskModelBinding struct {
	Tier        string
	ModelSource string
	ModelID     string
	Reasoning   string
}

// explicit 表示绑定的是显式模型坐标而非档位。
func (b taskModelBinding) explicit() bool {
	return b.ModelSource != "" && b.ModelSource != store.ModelSourceTier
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

// resolveTaskModel 在启动前确定模型与推理强度：
// 未给显式模型时按档位解析并校验默认档位；显式模型跳过默认档位校验，按会话模型规则解析，
// 不可用时原样返回解析原因，不静默换档。
func (s *sessionService) resolveTaskModel(tier, source, modelID, reasoning string) (taskModelBinding, error) {
	tier = strings.TrimSpace(tier)
	src := strings.TrimSpace(source)
	id := strings.TrimSpace(modelID)
	if src == "" && id == "" {
		// 档位模式：空档位取配置默认档位，默认档位缺失时明确失败。
		if tier == "" {
			tier = strings.TrimSpace(s.d.cfg.Get().LLM.DefaultTier)
		}
		if tier == "" {
			return taskModelBinding{}, rpc.TierUnavailable("未指定模型档位，且配置缺少默认档位 llm.default_tier")
		}
		if _, _, err := s.resolveTier(tier); err != nil {
			return taskModelBinding{}, err
		}
		return taskModelBinding{Tier: tier, ModelSource: store.ModelSourceTier}, nil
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
