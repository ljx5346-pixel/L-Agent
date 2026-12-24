package daemon

import (
	"context"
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
