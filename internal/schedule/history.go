// 定时任务投递历史裁剪与游标分页查询。
//
// 移植自 DeepSeek Harness（DSH）packages/schedule/schedule/src/delivery-history.ts 与
// index.ts（MIT License, Copyright (c) 2026 DeepSeek）。

package schedule

import (
	"context"
	"errors"

	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// HistoryRequest 是按追加顺序倒序分页读取投递历史的入参。
type HistoryRequest struct {
	ID     string `json:"id"`
	Limit  int    `json:"limit"`
	Before string `json:"before,omitempty"`
}

// HistoryResult 是投递历史分页响应；任务或游标不存在时返回对应非变更错误码。
type HistoryResult struct {
	ID   string                     `json:"id,omitempty"`
	Code string                     `json:"code,omitempty"`
	Page *store.ScheduleHistoryPage `json:"page,omitempty"`
}

// AppendDelivery 在任务投递落盘前追加一条已确认回执并附带发送时的提示词快照，
// 按保留天数窗口与最大条数从最早记录开始裁剪。
func AppendDelivery(
	task store.ScheduleTask,
	receipt store.ScheduleDeliveryReceipt,
	bounds store.DeliveryRetentionBounds,
) (store.ScheduleDeliveryReceipt, store.ScheduleDeliveryHistory, error) {
	return store.AppendScheduleDelivery(task, receipt, bounds)
}

// PageHistory 从已选定的任务中读取一页最新在前的投递历史，不触发会话激活。
func PageHistory(task store.ScheduleTask, req HistoryRequest, bounds store.DeliveryRetentionBounds) (HistoryResult, error) {
	if req.Limit < 1 || req.Limit > MaxHistoryLimit {
		return HistoryResult{}, &InputError{
			Code:    ErrCodeInvalidRule,
			Message: "Delivery history limit must be a safe integer from 1 through 100.",
		}
	}
	page, err := store.PageScheduleHistory(task, store.ScheduleHistoryRequest{
		ID:     req.ID,
		Limit:  req.Limit,
		Before: req.Before,
	}, bounds)
	if err != nil {
		if errors.Is(err, store.ErrScheduleCursorNotFound) {
			return HistoryResult{ID: req.ID, Code: CodeDeliveryCursorNotFound}, nil
		}
		if errors.Is(err, store.ErrScheduleInput) {
			return HistoryResult{}, &InputError{Code: ErrCodeInvalidRule, Message: err.Error(), Cause: err}
		}
		return HistoryResult{}, err
	}
	return HistoryResult{ID: req.ID, Page: &page}, nil
}

// History 读取单个任务的投递历史分页；仅读已落盘的调度状态，不激活或读取目标会话。
func (e *Engine) History(ctx context.Context, req HistoryRequest) (HistoryResult, error) {
	if req.Limit < 1 || req.Limit > MaxHistoryLimit {
		return HistoryResult{}, &InputError{
			Code:    ErrCodeInvalidRule,
			Message: "Delivery history limit must be a safe integer from 1 through 100.",
		}
	}
	if err := e.ensureStarted(); err != nil {
		return HistoryResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return HistoryResult{}, err
	}
	task, ok := e.getTask(req.ID)
	if !ok {
		return HistoryResult{ID: req.ID, Code: CodeScheduleNotFound}, nil
	}
	return PageHistory(task, req, e.limits.Retention)
}
