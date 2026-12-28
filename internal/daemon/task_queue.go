package daemon

import (
	"context"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// queueMaxConcurrent 返回当前配置的队列上限；0 表示不排队。
func (s *dispatchService) queueMaxConcurrent() int {
	return s.d.cfg.Get().Dispatch.MaxConcurrent
}

// advanceQueue 在前序运行回收后按受理顺序推进排队项，直到达到队列上限或队列为空。
// 由收尾路径异步触发：单次最多按上限启动若干条，后续由各自的收尾继续推进。
func (s *dispatchService) advanceQueue(workspacePath string) {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	for {
		select {
		case <-s.stopCh:
			return
		default:
		}
		if limit := s.queueMaxConcurrent(); limit > 0 {
			active, err := s.d.dispatches.CountRunningExcluding(context.Background(), workspacePath, "")
			if err != nil {
				s.logger.Warn("统计活动任务失败，停止推进队列", "workspace", workspacePath, "err", err)
				return
			}
			if active >= limit {
				return
			}
		}
		next, err := s.d.dispatches.NextQueued(context.Background(), workspacePath)
		if err != nil {
			// 队列为空时 NextQueued 返回 ErrNotFound，属正常结束。
			return
		}
		if startErr := s.startQueuedRun(context.Background(), next); startErr != nil {
			s.logger.Warn("推进排队任务失败", "run", next.RunID, "err", startErr)
			return
		}
	}
}

// failReserved 启动失败时还没有执行句柄负责收尾，必须先终结预留记录才能释放队列名额。
func (s *dispatchService) failReserved(rec store.Dispatch, cause error) error {
	finish := store.DispatchFinish{Status: store.DispatchStatusFailed, ExitCode: dispatchExitAbnormal, ErrorMessage: cause.Error(), FinishedAt: time.Now().UnixMilli()}
	failed, updated, err := s.d.dispatches.FinishIfActive(context.Background(), rec.RunID, finish)
	if err != nil {
		s.notifyWaiters(rec.RunID)
		return mapStoreError(err)
	}
	if updated {
		s.publishTaskUpdated(failed)
		s.publishTaskFinished(failed, finish)
		s.triggerQueued(failed.WorkspacePath)
		s.notifyStatus()
	}
	return cause
}
