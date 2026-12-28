package daemon

import (
	"context"
	"strings"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/executor"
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
// 会话模式为 executor，执行器不注册 dispatch 工具，因而不会再次下发。
func (s *sessionService) prepareTaskSelfSession(ctx context.Context, opts executorRunOptions) (store.Session, error) {
	if strings.TrimSpace(opts.Prompt) == "" {
		return store.Session{}, rpc.InvalidParams("下发 prompt 不能为空")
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

func (s *sessionService) bindSelfCandidate(key *api.ModelCandidateKey) error {
	tier, err := selfTierName(key.TierName, key.Coord)
	if err != nil {
		return err
	}
	_, resolved, err := s.resolveTier(tier)
	if err != nil {
		return err
	}
	if key.ModelID != "" && key.ModelID != resolved.Model || key.Provider != "" && key.Provider != resolved.Endpoint {
		return rpc.TierUnavailable("目录模型或渠道与实际档位不一致")
	}
	key.ModelID = resolved.Model
	if key.Reasoning == "" {
		key.Reasoning = resolved.Reasoning
		if isDeepSeekModelName(key.ModelID) {
			key.Reasoning = defaultDeepSeekReasoningFor(api.SessionModeExecutor, key.Reasoning)
		}
	}
	return nil
}
