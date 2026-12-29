package daemon

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// taskMessage 的发起会话只能来自原生工具绑定。桌面按工作区、运行记录和执行句柄交叉核对目标。
func (s *dispatchService) taskMessage(ctx context.Context, p api.TaskMessageParams, sourceSessionID string) (api.TaskMessageResult, error) {
	var result api.TaskMessageResult
	if strings.TrimSpace(p.WorkspacePath) == "" || strings.TrimSpace(p.RunID) == "" || strings.TrimSpace(p.Content) == "" {
		return result, rpc.InvalidParams("workspacePath、runId 和补充指令不能为空")
	}
	if utf8.RuneCountInString(p.Content) > api.TaskMaxPromptLen {
		return result, rpc.InvalidParams(fmt.Sprintf("补充指令不能超过 %d 字", api.TaskMaxPromptLen))
	}
	rec, err := s.d.dispatches.Get(ctx, p.RunID)
	if err != nil {
		return result, mapDispatchGetError(err, p.RunID)
	}
	// 原生会话按运行归属定位跨项目任务，外部调用仍须提供对应目标目录。
	if sourceSessionID == "" {
		if err := checkWorkspaceScope(p.WorkspacePath, rec.WorkspacePath); err != nil {
			return result, err
		}
	}
	if err := checkTaskSessionScope(sourceSessionID, rec); err != nil {
		return result, err
	}
	if rec.Executor != dispatchExecutorSelf {
		return result, rpc.InvalidParams("外部执行器不支持补充指令")
	}
	if rec.Status != store.DispatchStatusRunning || rec.SessionID == "" {
		return result, rpc.InvalidParams("任务尚未启动或已结束，补充指令未投递")
	}
	if p.SessionID != "" && p.SessionID != rec.SessionID {
		return result, rpc.InvalidParams("执行会话与任务不匹配")
	}
	row, err := s.d.sessions.Get(ctx, rec.SessionID)
	if err != nil {
		return result, mapStoreError(err)
	}
	if row.Mode != store.SessionModeExecutor || !strings.EqualFold(row.WorkspacePath, rec.WorkspacePath) {
		return result, rpc.InvalidParams("任务与执行会话的模式或工作区不匹配")
	}

	s.mu.Lock()
	run := s.runs[rec.RunID]
	s.mu.Unlock()
	if run == nil {
		return result, rpc.InvalidParams("任务已关闭，补充指令未投递")
	}
	// 只向本次下发持有的运行实例投递，避免旧 runId 命中同一会话的手动续聊。
	run.mu.Lock()
	defer run.mu.Unlock()
	if run.reason != "" || run.handle == nil || run.handle.SessionID() != row.ID || run.handle.run.ctx.Err() != nil {
		return result, rpc.InvalidParams("执行会话未就绪或已停止，补充指令未投递")
	}
	runner := run.handle.run.currentRunner()
	if runner == nil {
		return result, rpc.InvalidParams("执行会话尚未就绪，补充指令未投递")
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	id, err := runner.QueueInput(p.Content)
	if err != nil {
		return result, rpc.InvalidParams(err.Error())
	}
	return api.TaskMessageResult{RunID: rec.RunID, SessionID: row.ID, InputID: id, Queued: true}, nil
}
