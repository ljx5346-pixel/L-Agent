package daemon

import (
	"context"
	"strings"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// taskAnswer 直接命中 self 任务里 ask_user 工具调用正在等待的应答通道
// （sessionRun.resolveQuestion），是 session.answer 桌面端走的同一条路径。
//
// 与 taskMessage 的区别：taskMessage 把补充文本压入 Runner 下一轮 Turn 的输入队列
// （runner.QueueInput），只有当执行器重新进入新 Turn 消费队列时才生效；而 ask_user
// 调用本身阻塞在 pendingQuestion.ch 上，并没有在跑新 Turn，所以 taskMessage 对
// waiting_question 状态的任务完全无效。taskAnswer 绕开 Turn 队列，直接把答案写进
// pendingQuestion.ch，使阻塞中的 ask_user 调用立即返回。
func (s *dispatchService) taskAnswer(ctx context.Context, p api.TaskAnswerParams, sourceSessionID string) (api.TaskAnswerResult, error) {
	var result api.TaskAnswerResult
	if strings.TrimSpace(p.WorkspacePath) == "" || strings.TrimSpace(p.RunID) == "" || strings.TrimSpace(p.RequestID) == "" {
		return result, rpc.InvalidParams("workspacePath、runId 和 requestId 不能为空")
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
		return result, rpc.InvalidParams("外部执行器不支持直接回答提问")
	}
	if rec.Status != store.DispatchStatusRunning || rec.SessionID == "" {
		return result, rpc.InvalidParams("任务尚未启动或已结束，回答未投递")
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
		return result, rpc.InvalidParams("任务已关闭，回答未投递")
	}
	// 只向本次下发持有的运行实例回答，避免旧 runId 命中同一会话的其他挂起提问。
	run.mu.Lock()
	defer run.mu.Unlock()
	if run.reason != "" || run.handle == nil || run.handle.SessionID() != row.ID || run.handle.run.ctx.Err() != nil {
		return result, rpc.InvalidParams("执行会话未就绪或已停止，回答未投递")
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	sessRun := run.handle.run
	if !sessRun.resolveQuestion(p.RequestID, p.Answer) {
		return result, rpc.InvalidParams("提问请求不存在或已失效（可能已被回答、撤回或任务已结束）")
	}
	return api.TaskAnswerResult{RunID: rec.RunID, SessionID: row.ID, RequestID: p.RequestID, Resolved: true}, nil
}
