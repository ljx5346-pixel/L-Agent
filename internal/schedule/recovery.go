// 启动校验、未落定会话复用与重启后在途提醒恢复。
//
// 移植自 DeepSeek Harness（DSH）packages/schedule/schedule/src/index.ts、
// runtime.ts 与 storage.ts（MIT License, Copyright (c) 2026 DeepSeek）。

package schedule

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/ljx5346-pixel/L-Agent/internal/schedule/rules"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// loadAndValidateTasks 启动时一次性载入并校验全部持久任务，不写入任何修改也不激活任何会话。
// 任意一条记录损坏时拒绝启动，避免静默丢弃或改写持久化数据。
func loadAndValidateTasks(ctx context.Context, repo store.ScheduleRepo) (map[string]store.ScheduleTask, error) {
	list, err := repo.List(ctx)
	if err != nil {
		if errors.Is(err, store.ErrCorruptSchedule) {
			return nil, &LogError{Code: "corrupt_schedule_log", Message: err.Error(), Cause: err}
		}
		return nil, err
	}
	tasks := make(map[string]store.ScheduleTask, len(list))
	for _, task := range list {
		if err := validateStoredTask(task); err != nil {
			return nil, err
		}
		if _, dup := tasks[task.Record.ID]; dup {
			return nil, &LogError{
				Code:    "corrupt_schedule_log",
				Message: fmt.Sprintf("duplicate stored schedule task id %q", task.Record.ID),
			}
		}
		tasks[task.Record.ID] = CloneTask(task)
	}
	return tasks, nil
}

// validateStoredTask 使用 rules.ParseStored 与 rules.ParseInstant 校验持久任务规则，
// 保持已保存的时区别名与兼容旧 RRULE 规则而不改写原值。
func validateStoredTask(task store.ScheduleTask) error {
	if _, err := rules.ParseInstant(task.Record.ScheduledAt); err != nil {
		return mapRuleError(err)
	}
	raw, err := StoredTimingFromRecord(task.Record)
	if err != nil {
		return err
	}
	if _, err := rules.ParseStored(raw); err != nil {
		return mapRuleError(err)
	}
	return nil
}

// recoverOutstandingExecution 在重启后检查任务最近一次已确认投递的消息是否仍停留在目标收件箱中：
// 若仍在且目标会话处于空闲，则以同一消息标识重新排队并等待持久化确认，避免重复创建或重复投递；
// 对共享同一批次消息的非 new 任务一并占槽并监听至目标 Agent 整体空闲。
func (r *Runtime) recoverOutstandingExecution(ctx context.Context, task store.ScheduleTask) (bool, error) {
	if r.IsExecutionActive(task.Record.ID) {
		return true, nil
	}
	receipt := task.LastDelivery
	// 目标会话已归档时，重排后的提醒无法被驱动执行，直接跳过恢复。
	if receipt == nil || r.archived(receipt.TargetSessionID) {
		return false, nil
	}
	if r.host == nil {
		return false, nil
	}
	agent, err := r.host.ActivateSession(ctx, receipt.TargetSessionID)
	if err != nil {
		r.warnf("schedule: could not restore the last delivery's Session for task %q: %v", task.Record.ID, err)
		return false, nil
	}

	var matched *InboxMessage
	for _, candidate := range agent.PendingInbox() {
		if candidate.ID == receipt.MessageID {
			cp := candidate
			matched = &cp
			break
		}
	}
	if matched == nil {
		return false, nil
	}

	var held []string
	for _, candidate := range r.tasks() {
		if candidate.Target.Kind == store.ScheduleTargetNew || candidate.LastDelivery == nil {
			continue
		}
		if candidate.LastDelivery.MessageID == receipt.MessageID &&
			candidate.LastDelivery.TargetSessionID == receipt.TargetSessionID {
			held = append(held, candidate.Record.ID)
		}
	}
	r.addExecuting(held)

	if agent.Status() == AgentStatusIdle {
		// 重启恢复后的收件箱不会自动唤醒空闲 Agent；移除并用原消息标识重新入队，
		// 触发驱动而不产生第二次逻辑投递或新会话。
		agent.RemoveInbox(matched.ID)
		if err := agent.Followup(ScheduleMessage{
			ID:         matched.ID,
			Text:       matched.Text,
			SourceKind: matched.SourceKind,
		}); err != nil {
			r.deleteExecuting(held)
			return false, err
		}
		var execution <-chan struct{}
		if len(held) > 0 {
			execution = agent.WhenIdle()
		}
		flushed, err := agent.Flush(ctx)
		if err != nil {
			r.deleteExecuting(held)
			return false, err
		}
		if !flushed {
			r.deleteExecuting(held)
			return false, errors.New("Session persistence did not acknowledge the recovered reminder")
		}
		if execution != nil {
			r.watchExecution(held, execution)
		}
	} else if len(held) > 0 {
		r.watchExecution(held, agent.WhenIdle())
	}

	return slices.Contains(held, task.Record.ID), nil
}

// reservedAgent 尝试激活预留会话标识对应的 LiveAgent；
// 仅当会话不存在（ErrSessionNotFound）时返回 nil, nil，其它错误（如写锁冲突）原样上抛以免创建重复会话。
func (r *Runtime) reservedAgent(ctx context.Context, sessionID string) (LiveAgent, error) {
	agent, err := r.host.ActivateSession(ctx, sessionID)
	if err != nil {
		if errors.Is(err, ErrSessionNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return agent, nil
}
