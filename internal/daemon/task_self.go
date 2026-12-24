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
