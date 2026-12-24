// 定时任务 RPC 契约、事件主题与错误码定义。
//
// 移植自 DeepSeek Harness（DSH）packages/schedule/schedule/src/types.ts、
// client.ts 与 index.ts（MIT License, Copyright (c) 2026 DeepSeek）。
package api

import (
	"bytes"
	"encoding/json"
)

// 定时任务规则种类取值，与原版 ScheduleRecord 的七种分支一致。
const (
	ScheduleKindAfter  = "after"
	ScheduleKindAt     = "at"
	ScheduleKindEvery  = "every"
	ScheduleKindDaily  = "daily"
	ScheduleKindWeekly = "weekly"
	ScheduleKindCron   = "cron"
	ScheduleKindRRule  = "rrule"
)

// 定时任务状态取值。
const (
	ScheduleStatusActive = "active"
	ScheduleStatusPaused = "paused"
	ScheduleStatusEnded  = "ended"
)

// 投递目标种类取值。
const (
	ScheduleTargetSession = "session"
	ScheduleTargetNewOnce = "new_once"
	ScheduleTargetNew     = "new"
)

// 非变更性查询或拒绝结果码，与原版判别联合一致。
const (
	ScheduleCodeNotFound         = "schedule_not_found"
	ScheduleCodeConflict         = "schedule_conflict"
	ScheduleCodeExecutionPending = "schedule_execution_pending"
	ScheduleCodeCursorNotFound   = "delivery_cursor_not_found"
)

// 定时任务 RPC 错误码，对应原版 RemoteError 的 schedule/input-invalid 与 schedule/target-archived。
const (
	ErrScheduleInputInvalid   = -32080
	ErrScheduleTargetArchived = -32081
)

// 定时任务事件主题。
const (
	TopicScheduleChanged = "schedule.changed"
)

// 定时任务 RPC 方法描述符。
var (
	ScheduleDeliveryLimits = Method[Empty, ScheduleDeliveryLimitsResult]{"schedule.deliveryLimits"}
	ScheduleCreate         = Method[ScheduleCreateParams, ScheduleCatalogEntry]{"schedule.create"}
	ScheduleList           = Method[ScheduleListParams, ScheduleListResult]{"schedule.list"}
	ScheduleCatalog        = Method[Empty, ScheduleCatalogResult]{"schedule.catalog"}
	ScheduleView           = Method[ScheduleViewParams, ScheduleViewResult]{"schedule.view"}
	ScheduleHistory        = Method[ScheduleHistoryParams, ScheduleHistoryResult]{"schedule.history"}
	ScheduleRun            = Method[ScheduleRunParams, ScheduleRunResult]{"schedule.run"}
	ScheduleDeleteInactive = Method[Empty, ScheduleDeleteInactiveResult]{"schedule.deleteInactive"}
	ScheduleEdit           = Method[ScheduleEditParams, ScheduleEditResult]{"schedule.edit"}
	ScheduleTargets        = Method[Empty, ScheduleTargetsResult]{"schedule.targets"}
)

// ScheduleInputErrorData 是 ErrScheduleInputInvalid 的附带错误详情。
type ScheduleInputErrorData struct {
	Code string `json:"code"`
}

// ScheduleTargetArchivedData 是 ErrScheduleTargetArchived 的附带错误详情。
type ScheduleTargetArchivedData struct {
	SessionID string `json:"sessionId"`
}

// ScheduleDeliveryLimitsResult 返回当前生效的新建会话最小投递间隔（秒）。
type ScheduleDeliveryLimitsResult struct {
	NewSessionIntervalSeconds int `json:"newSessionIntervalSeconds"`
}

// ScheduleSessionCreateSpec 是新建会话目标的可选创建参数。
type ScheduleSessionCreateSpec struct {
	Cwd         string `json:"cwd,omitempty"`
	AgentPreset string `json:"agentPreset,omitempty"`
}

// ScheduleSessionCreateSpecInput 区分省略与显式传入空串，以便服务端按原版口径拒绝空值。
type ScheduleSessionCreateSpecInput struct {
	Cwd         *string `json:"cwd,omitempty"`
	AgentPreset *string `json:"agentPreset,omitempty"`
}

// ScheduleTarget 是任务落盘后的投递目标。
type ScheduleTarget struct {
	Kind      string                     `json:"kind"`
	SessionID string                     `json:"sessionId,omitempty"`
	Create    *ScheduleSessionCreateSpec `json:"create,omitempty"`
}

// ScheduleTargetRequest 是创建与编辑请求中的投递目标入参。
type ScheduleTargetRequest struct {
	Kind      string                          `json:"kind"`
	SessionID string                          `json:"sessionId,omitempty"`
	Create    *ScheduleSessionCreateSpecInput `json:"create,omitempty"`
}

// ScheduleDeliveryReceipt 是单次已确认的收件箱投递回执。
type ScheduleDeliveryReceipt struct {
	ScheduledAt     string `json:"scheduledAt"`
	DeliveredAt     string `json:"deliveredAt"`
	MessageID       string `json:"messageId"`
	TargetSessionID string `json:"targetSessionId"`
}

// ScheduleDeliveryRecord 是投递历史中的单条记录（附带发送时提示词快照）。
type ScheduleDeliveryRecord struct {
	ScheduledAt     string `json:"scheduledAt"`
	DeliveredAt     string `json:"deliveredAt"`
	MessageID       string `json:"messageId"`
	TargetSessionID string `json:"targetSessionId"`
	Prompt          string `json:"prompt,omitempty"`
}

// ScheduleDeliveryRetention 是投递历史保留窗口配置。
type ScheduleDeliveryRetention struct {
	Days    int `json:"days"`
	Records int `json:"records"`
}

// ScheduleCatalogEntry 是面向桌面端与工具的扁平定时任务视图，字段与原版 ScheduleCatalogEntry 对齐。
type ScheduleCatalogEntry struct {
	ID                  string                   `json:"id"`
	Kind                string                   `json:"kind"`
	Title               string                   `json:"title"`
	Prompt              string                   `json:"prompt"`
	AfterSeconds        *int64                   `json:"afterSeconds,omitempty"`
	EverySeconds        *int64                   `json:"everySeconds,omitempty"`
	Time                string                   `json:"time,omitempty"`
	TimeZone            string                   `json:"timeZone,omitempty"`
	Weekdays            []int                    `json:"weekdays,omitempty"`
	Expression          string                   `json:"expression,omitempty"`
	RRule               string                   `json:"rrule,omitempty"`
	ScheduledAt         string                   `json:"scheduledAt"`
	Target              ScheduleTarget           `json:"target"`
	InvolvedSessionIDs  []string                 `json:"involvedSessionIds"`
	Status              string                   `json:"status"`
	CreatedAt           string                   `json:"createdAt,omitempty"`
	UpdatedAt           string                   `json:"updatedAt,omitempty"`
	ExecutionActive     bool                     `json:"executionActive,omitempty"`
	DeliveryFloorEndsAt string                   `json:"deliveryFloorEndsAt,omitempty"`
	LastDelivery        *ScheduleDeliveryReceipt `json:"lastDelivery,omitempty"`
}

// ScheduleCreateParams 是 schedule.create 的入参。
type ScheduleCreateParams struct {
	Title  string                 `json:"title"`
	Prompt string                 `json:"prompt"`
	Timing json.RawMessage        `json:"timing"`
	Target *ScheduleTargetRequest `json:"target,omitempty"`
}

// ScheduleListParams 是 schedule.list 的宿主级分页过滤入参。
type ScheduleListParams struct {
	Active *bool `json:"active,omitempty"`
	Limit  *int  `json:"limit,omitempty"`
	Offset *int  `json:"offset,omitempty"`
}

// ScheduleListResult 是 schedule.list 的分页响应。
type ScheduleListResult struct {
	Items  []ScheduleCatalogEntry `json:"items"`
	Shown  int                    `json:"shown"`
	Total  int                    `json:"total"`
	Limit  int                    `json:"limit"`
	Offset int                    `json:"offset"`
}

// ScheduleCatalogResult 是 schedule.catalog 的全量目录响应。
type ScheduleCatalogResult struct {
	Items []ScheduleCatalogEntry `json:"items"`
}

// ScheduleViewParams 是 schedule.view 的入参。
type ScheduleViewParams struct {
	ID string `json:"id"`
}

// ScheduleViewResult 表示单任务查询结果：命中时直接展开任务字段，未找到时输出 {id, code}。
type ScheduleViewResult struct {
	Entry *ScheduleCatalogEntry
	ID    string
	Code  string
}

func (r ScheduleViewResult) MarshalJSON() ([]byte, error) {
	if r.Entry != nil {
		return json.Marshal(r.Entry)
	}
	return json.Marshal(struct {
		ID   string `json:"id"`
		Code string `json:"code"`
	}{ID: r.ID, Code: r.Code})
}

func (r *ScheduleViewResult) UnmarshalJSON(data []byte) error {
	var head struct {
		ID   string `json:"id"`
		Code string `json:"code"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return err
	}
	if head.Code != "" {
		*r = ScheduleViewResult{ID: head.ID, Code: head.Code}
		return nil
	}
	var entry ScheduleCatalogEntry
	if err := json.Unmarshal(data, &entry); err != nil {
		return err
	}
	*r = ScheduleViewResult{Entry: &entry, ID: entry.ID}
	return nil
}

// ScheduleHistoryParams 是 schedule.history 的游标分页入参。
type ScheduleHistoryParams struct {
	ID     string `json:"id"`
	Limit  int    `json:"limit"`
	Before string `json:"before,omitempty"`
}

// ScheduleHistoryPage 是一页最新在前的投递历史记录。
type ScheduleHistoryPage struct {
	ID                        string                    `json:"id"`
	Records                   []ScheduleDeliveryRecord  `json:"records"`
	EarlierRecordsUnavailable bool                      `json:"earlierRecordsUnavailable"`
	EarlierRecordsPruned      bool                      `json:"earlierRecordsPruned"`
	Retention                 ScheduleDeliveryRetention `json:"retention"`
	NextBefore                string                    `json:"nextBefore,omitempty"`
}

// ScheduleHistoryResult 表示历史分页查询结果或非变更未找到/游标缺失。
type ScheduleHistoryResult struct {
	Page *ScheduleHistoryPage
	ID   string
	Code string
}

func (r ScheduleHistoryResult) MarshalJSON() ([]byte, error) {
	if r.Page != nil {
		return json.Marshal(r.Page)
	}
	return json.Marshal(struct {
		ID   string `json:"id"`
		Code string `json:"code"`
	}{ID: r.ID, Code: r.Code})
}

func (r *ScheduleHistoryResult) UnmarshalJSON(data []byte) error {
	var head struct {
		ID   string `json:"id"`
		Code string `json:"code"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return err
	}
	if head.Code != "" {
		*r = ScheduleHistoryResult{ID: head.ID, Code: head.Code}
		return nil
	}
	var page ScheduleHistoryPage
	if err := json.Unmarshal(data, &page); err != nil {
		return err
	}
	*r = ScheduleHistoryResult{Page: &page, ID: page.ID}
	return nil
}

// ScheduleRunParams 是 schedule.run 的入参。
type ScheduleRunParams struct {
	ID string `json:"id"`
}

// ScheduleRunResult 表示立即执行结果：成功时展开任务字段，否则输出 {id, code}。
type ScheduleRunResult struct {
	Entry *ScheduleCatalogEntry
	ID    string
	Code  string
}

func (r ScheduleRunResult) MarshalJSON() ([]byte, error) {
	if r.Entry != nil {
		return json.Marshal(r.Entry)
	}
	return json.Marshal(struct {
		ID   string `json:"id"`
		Code string `json:"code"`
	}{ID: r.ID, Code: r.Code})
}

func (r *ScheduleRunResult) UnmarshalJSON(data []byte) error {
	var head struct {
		ID   string `json:"id"`
		Code string `json:"code"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return err
	}
	if head.Code != "" {
		*r = ScheduleRunResult{ID: head.ID, Code: head.Code}
		return nil
	}
	var entry ScheduleCatalogEntry
	if err := json.Unmarshal(data, &entry); err != nil {
		return err
	}
	*r = ScheduleRunResult{Entry: &entry, ID: entry.ID}
	return nil
}

// ScheduleDeleteInactiveResult 是批量删除已结束任务的结果。
type ScheduleDeleteInactiveResult struct {
	Deleted int `json:"deleted"`
}

// SchedulePatch 是原子更新的可选字段集合。
type SchedulePatch struct {
	Title  *string                `json:"title,omitempty"`
	Prompt *string                `json:"prompt,omitempty"`
	Timing json.RawMessage        `json:"timing,omitempty"`
	Target *ScheduleTargetRequest `json:"target,omitempty"`
	Active *bool                  `json:"active,omitempty"`
}

// ScheduleRevisionCheck 区分省略、JSON null 与具体修订字符串。
type ScheduleRevisionCheck struct {
	Present bool
	Value   *string
}

func (r ScheduleRevisionCheck) MarshalJSON() ([]byte, error) {
	if !r.Present || r.Value == nil {
		return []byte("null"), nil
	}
	return json.Marshal(*r.Value)
}

func (r *ScheduleRevisionCheck) UnmarshalJSON(data []byte) error {
	r.Present = true
	trimmed := bytes.TrimSpace(data)
	if bytes.Equal(trimmed, []byte("null")) {
		r.Value = nil
		return nil
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err != nil {
		return err
	}
	r.Value = &s
	return nil
}

func (r ScheduleRevisionCheck) IsZero() bool { return !r.Present }

// ScheduleEditParams 是 schedule.edit 的入参。
type ScheduleEditParams struct {
	ID                string                `json:"id"`
	Action            string                `json:"action"`
	Patch             *SchedulePatch        `json:"patch,omitempty"`
	ExpectedUpdatedAt ScheduleRevisionCheck `json:"expectedUpdatedAt,omitzero"`
}

// ScheduleEditResult 表示编辑结果：更新后展开任务字段，删除成功输出 {id, deleted: true}，
// 未找到或修订冲突输出 {id, code}。
type ScheduleEditResult struct {
	Entry   *ScheduleCatalogEntry
	ID      string
	Deleted bool
	Code    string
}

func (r ScheduleEditResult) MarshalJSON() ([]byte, error) {
	if r.Entry != nil {
		return json.Marshal(r.Entry)
	}
	if r.Deleted {
		return json.Marshal(struct {
			ID      string `json:"id"`
			Deleted bool   `json:"deleted"`
		}{ID: r.ID, Deleted: true})
	}
	return json.Marshal(struct {
		ID   string `json:"id"`
		Code string `json:"code"`
	}{ID: r.ID, Code: r.Code})
}

func (r *ScheduleEditResult) UnmarshalJSON(data []byte) error {
	var head struct {
		ID      string `json:"id"`
		Deleted bool   `json:"deleted"`
		Code    string `json:"code"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return err
	}
	if head.Deleted {
		*r = ScheduleEditResult{ID: head.ID, Deleted: true}
		return nil
	}
	if head.Code != "" {
		*r = ScheduleEditResult{ID: head.ID, Code: head.Code}
		return nil
	}
	var entry ScheduleCatalogEntry
	if err := json.Unmarshal(data, &entry); err != nil {
		return err
	}
	*r = ScheduleEditResult{Entry: &entry, ID: entry.ID}
	return nil
}

// ScheduleTargetSessionInfo 描述一个可接收定时投递的已有会话。
type ScheduleTargetSessionInfo struct {
	ID            string `json:"id"`
	WorkspacePath string `json:"workspacePath"`
	Title         string `json:"title"`
	Mode          string `json:"mode"`
	Status        string `json:"status"`
	UpdatedAt     int64  `json:"updatedAt"`
}

// ScheduleTargetsResult 返回宿主当前支持的可用投递目标信息。
type ScheduleTargetsResult struct {
	CanCreateSession bool                        `json:"canCreateSession"`
	Sessions         []ScheduleTargetSessionInfo `json:"sessions"`
}
