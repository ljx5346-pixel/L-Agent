// 定时任务模型、错误码、规则求值与编辑语义。
//
// 移植自 DeepSeek Harness（DSH）packages/schedule/schedule/src/types.ts、
// domain.ts、update.ts 与 index.ts（MIT License, Copyright (c) 2026 DeepSeek）。

package schedule

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ljx5346-pixel/L-Agent/internal/schedule/rules"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

const (
	// MaxTitleLength 是任务标题最大字符数，取自原版 MAX_TITLE_LENGTH。
	MaxTitleLength = store.MaxScheduleTitleLength
	// MinEveryIntervalSeconds 是固定间隔下限，取自原版 MIN_EVERY_INTERVAL_SECONDS。
	MinEveryIntervalSeconds = rules.MinEveryIntervalSeconds
	// MinDeliveryInterval 是非 new 目标的最小投递间隔，取自原版 MIN_DELIVERY_INTERVAL_MS。
	MinDeliveryInterval = time.Duration(MinEveryIntervalSeconds) * time.Second

	// DefaultDeliveryHistoryDays 是未配置时的历史保留天数。
	DefaultDeliveryHistoryDays = store.DefaultScheduleHistoryDays
	// DefaultDeliveryHistoryRecords 是未配置时的历史保留条数上限。
	DefaultDeliveryHistoryRecords = store.DefaultScheduleHistoryRecords
	// DefaultNewSessionIntervalSeconds 是每次新建会话目标的默认最小投递间隔（秒）。
	DefaultNewSessionIntervalSeconds = 60
	// MinNewSessionIntervalSeconds 是每次新建会话目标最小投递间隔配置下限（秒）。
	MinNewSessionIntervalSeconds = MinEveryIntervalSeconds
	// MaxNewSessionIntervalSeconds 是每次新建会话目标最小投递间隔配置上限（7 天，秒）。
	MaxNewSessionIntervalSeconds = 604800

	// DefaultListLimit 是列表查询缺省页大小。
	DefaultListLimit = 100
	// MaxListLimit 是列表查询最大页大小。
	MaxListLimit = 500
	// MaxHistoryLimit 是投递历史查询最大页大小。
	MaxHistoryLimit = store.MaxScheduleHistoryLimit
	// MaxTimerDelay 是单次定时器最大等待时长，对应 Node 32 位定时上限。
	MaxTimerDelay = 2147483647 * time.Millisecond

	// RequiredTitleMessage 是标题为空时的稳定错误文案。
	RequiredTitleMessage = "title is required and must be non-empty after trimming."
	// SubagentSessionRefusal 是目标属于子 Agent 路由时的稳定拒绝文案。
	SubagentSessionRefusal = "This Session belongs to subagent routing, which never receives reminder delivery."
	// MessageSourceSchedule 标识由定时任务注入或投递的用户消息来源。
	MessageSourceSchedule = "schedule"
)

// 非变更性查询或拒绝结果码，对应原版 ScheduleViewResult / ScheduleEditResult / ScheduleRunResult / HistoryMiss。
const (
	CodeScheduleNotFound         = "schedule_not_found"
	CodeScheduleConflict         = "schedule_conflict"
	CodeScheduleExecutionPending = "schedule_execution_pending"
	CodeDeliveryCursorNotFound   = "delivery_cursor_not_found"
)

// InputErrorCode 是公开输入校验错误码，与原版 ScheduleInputErrorCode 一致。
type InputErrorCode string

const (
	ErrCodeInvalidPrompt    InputErrorCode = "invalid_prompt"
	ErrCodeInvalidSelector  InputErrorCode = "invalid_selector"
	ErrCodeInvalidRule      InputErrorCode = "invalid_rule"
	ErrCodeInvalidTimeZone  InputErrorCode = "invalid_time_zone"
	ErrCodeNotFuture        InputErrorCode = "not_future"
	ErrCodeTimeOutOfRange   InputErrorCode = "time_out_of_range"
	ErrCodeFrequencyTooHigh InputErrorCode = "frequency_too_high"
	ErrCodeSubagentSession  InputErrorCode = "subagent_session"
	ErrCodeInternalError    InputErrorCode = "internal_error"
)

// InputError 表示任务规则、参数或目标未通过校验，由上层映射为 schedule/input-invalid。
type InputError struct {
	Code    InputErrorCode
	Message string
	Cause   error
}

func (e *InputError) Error() string { return e.Message }
func (e *InputError) Unwrap() error { return e.Cause }

// LogError 表示持久化任务数据违反不变量，对应原版 ScheduleLogError。
type LogError struct {
	Code    string
	Message string
	Cause   error
}

func (e *LogError) Error() string { return e.Message }
func (e *LogError) Unwrap() error { return e.Cause }

// TargetArchivedError 表示投递或立即执行命中已归档会话，由上层映射为 schedule/target-archived。
type TargetArchivedError struct {
	SessionID string
	Message   string
}

func (e *TargetArchivedError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return fmt.Sprintf("Session %s is archived", e.SessionID)
}

var (
	// ErrSessionNotFound 表示预留会话尚未创建，宿主 ActivateSession 应返回包装该错误的错误。
	ErrSessionNotFound = errors.New("schedule: session not found")
	// ErrSessionOwned 表示目标会话已被其他宿主持有写锁，不得另建新会话。
	ErrSessionOwned = errors.New("schedule: session already owned")
	// ErrNoSessionCreator 表示当前宿主不具备创建会话的能力。
	ErrNoSessionCreator = errors.New("schedule: no Session creation provider")
	// ErrServiceStopping 表示调度服务正在停止，不再受理新的写操作。
	ErrServiceStopping = errors.New("Schedule service is stopping")
	// ErrRuntimeStopping 表示调度运行时正在停止，拒绝本次立即执行。
	ErrRuntimeStopping = errors.New("Schedule runtime is stopping")
)

// Config 是定时任务引擎的可选配置；零值使用原版缺省值。
type Config struct {
	// DeliveryHistoryDays 是投递历史保留天数，缺省 30，范围 1..3650。
	DeliveryHistoryDays int
	// DeliveryHistoryRecords 是每任务投递历史条数上限，缺省 200，范围 1..10000。
	DeliveryHistoryRecords int
	// NewSessionIntervalSeconds 是 new 目标最小投递间隔秒数，缺省 60，范围 60..604800。
	NewSessionIntervalSeconds int
	// Logger 为空时使用 slog.Default()。
	Logger *slog.Logger
	// Now 为空时使用 time.Now。
	Now func() time.Time
	// OnChanged 在任务落盘变化或执行空闲后调用，内部 panic 会被捕获并记日志。
	OnChanged func()
	// NewID 可选标识生成器，为空时生成 "<prefix>-<uuid>"。
	NewID func(prefix string) string
	// NewMessageID 可选消息标识生成器，为空时生成 UUID。
	NewMessageID func() string
}

// ValidateConfig 校验并补齐引擎配置，返回运行时生效的保留与间隔限制。
func ValidateConfig(cfg Config) (RuntimeLimits, error) {
	days := cfg.DeliveryHistoryDays
	if days == 0 {
		days = DefaultDeliveryHistoryDays
	}
	if days < store.MinScheduleHistoryDays || days > store.MaxScheduleHistoryDays {
		return RuntimeLimits{}, &InputError{
			Code:    ErrCodeInvalidRule,
			Message: fmt.Sprintf("deliveryHistoryDays must be an integer from %d through %d.", store.MinScheduleHistoryDays, store.MaxScheduleHistoryDays),
		}
	}
	records := cfg.DeliveryHistoryRecords
	if records == 0 {
		records = DefaultDeliveryHistoryRecords
	}
	if records < store.MinScheduleHistoryRecords || records > store.MaxScheduleHistoryRecords {
		return RuntimeLimits{}, &InputError{
			Code:    ErrCodeInvalidRule,
			Message: fmt.Sprintf("deliveryHistoryRecords must be an integer from %d through %d.", store.MinScheduleHistoryRecords, store.MaxScheduleHistoryRecords),
		}
	}
	intervalSec := cfg.NewSessionIntervalSeconds
	if intervalSec == 0 {
		intervalSec = DefaultNewSessionIntervalSeconds
	}
	if intervalSec < MinNewSessionIntervalSeconds || intervalSec > MaxNewSessionIntervalSeconds {
		return RuntimeLimits{}, &InputError{
			Code:    ErrCodeInvalidRule,
			Message: fmt.Sprintf("newSessionIntervalSeconds must be an integer from %d through %d.", MinNewSessionIntervalSeconds, MaxNewSessionIntervalSeconds),
		}
	}
	return RuntimeLimits{
		Retention: store.DeliveryRetentionBounds{
			Days:    days,
			Records: records,
		},
		NewSessionInterval: time.Duration(intervalSec) * time.Second,
	}, nil
}

// DailyInput 是 daily 选择器入参。
type DailyInput struct {
	Time     string `json:"time"`
	TimeZone string `json:"time_zone"`
}

// WeeklyInput 是 weekly 选择器入参。
type WeeklyInput struct {
	Time     string `json:"time"`
	TimeZone string `json:"time_zone"`
	Weekdays []int  `json:"weekdays"`
}

// CronInput 是 cron 选择器入参。
type CronInput struct {
	Expression string `json:"expression"`
	TimeZone   string `json:"time_zone"`
}

// LocalAtInput 是本地日历形式的 at 选择器入参。
type LocalAtInput struct {
	Date     string `json:"date"`
	Time     string `json:"time"`
	TimeZone string `json:"time_zone"`
}

// Timing 表示创建或编辑时传入的时间规则选择器。
// 通过 JSON 反序列化时会保留原始字节，供 rules.Parse 做精确键集合与数值类型校验；
// 也可以通过 New*Timing 构造函数以强类型方式构造。
type Timing struct {
	raw json.RawMessage
}

// UnmarshalJSON 保留原始 JSON 对象字节，延迟到规则求值时按原版严格校验。
func (t *Timing) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return errors.New("empty schedule timing")
	}
	t.raw = slices.Clone(trimmed)
	return nil
}

// MarshalJSON 输出规范或原始的 Timing JSON。
func (t Timing) MarshalJSON() ([]byte, error) {
	if len(t.raw) == 0 {
		return []byte("null"), nil
	}
	return slices.Clone(t.raw), nil
}

// IsZero 返回是否未设置任何规则字节。
func (t Timing) IsZero() bool { return len(t.raw) == 0 }

// Raw 返回原始 JSON 字节副本。
func (t Timing) Raw() json.RawMessage { return slices.Clone(t.raw) }

// RawTiming 直接从原始 JSON 字节构造 Timing。
func RawTiming(raw json.RawMessage) Timing {
	return Timing{raw: slices.Clone(bytes.TrimSpace(raw))}
}

func mustMarshalTiming(v any) Timing {
	data, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("schedule: marshal timing: %v", err))
	}
	return Timing{raw: data}
}

// NewAfterTiming 构造 after 延时一次性规则。
func NewAfterTiming(afterSeconds int64) Timing {
	return mustMarshalTiming(struct {
		Kind         string `json:"kind"`
		AfterSeconds int64  `json:"after_seconds"`
	}{Kind: store.ScheduleKindAfter, AfterSeconds: afterSeconds})
}

// NewAtInstantTiming 构造显式偏移绝对时刻的 at 规则。
func NewAtInstantTiming(at string) Timing {
	return mustMarshalTiming(struct {
		Kind string `json:"kind"`
		At   string `json:"at"`
	}{Kind: store.ScheduleKindAt, At: at})
}

// NewAtLocalTiming 构造本地日历对象的 at 规则。
func NewAtLocalTiming(local LocalAtInput) Timing {
	return mustMarshalTiming(struct {
		Kind string       `json:"kind"`
		At   LocalAtInput `json:"at"`
	}{Kind: store.ScheduleKindAt, At: local})
}

// NewEveryTiming 构造固定间隔的 every 规则。
func NewEveryTiming(everySeconds int64) Timing {
	return mustMarshalTiming(struct {
		Kind         string `json:"kind"`
		EverySeconds int64  `json:"every_seconds"`
	}{Kind: store.ScheduleKindEvery, EverySeconds: everySeconds})
}

// NewDailyTiming 构造每日本地时刻规则。
func NewDailyTiming(input DailyInput) Timing {
	return mustMarshalTiming(struct {
		Kind  string     `json:"kind"`
		Daily DailyInput `json:"daily"`
	}{Kind: store.ScheduleKindDaily, Daily: input})
}

// NewWeeklyTiming 构造每周本地时刻规则。
func NewWeeklyTiming(input WeeklyInput) Timing {
	return mustMarshalTiming(struct {
		Kind   string      `json:"kind"`
		Weekly WeeklyInput `json:"weekly"`
	}{Kind: store.ScheduleKindWeekly, Weekly: input})
}

// NewCronTiming 构造五段 Cron 规则。
func NewCronTiming(input CronInput) Timing {
	return mustMarshalTiming(struct {
		Kind string    `json:"kind"`
		Cron CronInput `json:"cron"`
	}{Kind: store.ScheduleKindCron, Cron: input})
}

// NewRRuleTiming 构造 RFC 5545 DTSTART + RRULE 规则。
func NewRRuleTiming(rrule string) Timing {
	return mustMarshalTiming(struct {
		Kind  string `json:"kind"`
		RRule string `json:"rrule"`
	}{Kind: store.ScheduleKindRRule, RRule: rrule})
}

// SessionCreateSpecInput 是目标新建会话时的入参；指针为 nil 表示省略并沿用宿主默认值，
// 非 nil 但为空串或带首尾空白将被拒绝。
type SessionCreateSpecInput struct {
	Cwd         *string `json:"cwd,omitempty"`
	AgentPreset *string `json:"agentPreset,omitempty"`
}

// TargetRequest 是创建和编辑请求中的投递目标入参。
type TargetRequest struct {
	Kind      string                  `json:"kind"`
	SessionID string                  `json:"sessionId,omitempty"`
	Create    *SessionCreateSpecInput `json:"create,omitempty"`
}

// CreateRequest 是创建定时任务的入参。
type CreateRequest struct {
	Title  string         `json:"title"`
	Prompt string         `json:"prompt"`
	Timing Timing         `json:"timing"`
	Target *TargetRequest `json:"target,omitempty"`
}

// ListRequest 是宿主级任务列表查询入参。
type ListRequest struct {
	Active *bool `json:"active,omitempty"`
	Limit  *int  `json:"limit,omitempty"`
	Offset *int  `json:"offset,omitempty"`
}

// ListResult 是任务列表分页响应。
type ListResult struct {
	Items  []CatalogEntry `json:"items"`
	Shown  int            `json:"shown"`
	Total  int            `json:"total"`
	Limit  int            `json:"limit"`
	Offset int            `json:"offset"`
}

// ViewResult 是单任务查询结果；任务不存在时 Code 为 CodeScheduleNotFound。
type ViewResult struct {
	ID    string        `json:"id,omitempty"`
	Code  string        `json:"code,omitempty"`
	Entry *CatalogEntry `json:"entry,omitempty"`
}

// Patch 是一次原子编辑要修改的字段；nil 字段保留原值。
type Patch struct {
	Title  *string        `json:"title,omitempty"`
	Prompt *string        `json:"prompt,omitempty"`
	Timing *Timing        `json:"timing,omitempty"`
	Target *TargetRequest `json:"target,omitempty"`
	Active *bool          `json:"active,omitempty"`
}

// IsEmpty 返回补丁是否未指定任何待修改字段。
func (p Patch) IsEmpty() bool {
	return p.Title == nil && p.Prompt == nil && p.Timing == nil && p.Target == nil && p.Active == nil
}

// EditAction 表示编辑请求的动作类型。
type EditAction string

const (
	EditActionUpdate EditAction = "update"
	EditActionDelete EditAction = "delete"
)

// RevisionCheck 表示乐观锁期望修订时间：Present 为 false 表示未校验，
// Present 为 true 且 Value 为 nil 表示期望原值缺失（JSON null）。
type RevisionCheck struct {
	Present bool
	Value   *string
}

// ExpectRevision 构造期望匹配指定修订时间的 RevisionCheck。
func ExpectRevision(updatedAt string) RevisionCheck {
	v := updatedAt
	return RevisionCheck{Present: true, Value: &v}
}

// ExpectNilRevision 构造期望原任务无 updatedAt（JSON null）的 RevisionCheck。
func ExpectNilRevision() RevisionCheck {
	return RevisionCheck{Present: true, Value: nil}
}

// UnmarshalJSON 区分省略字段、JSON null 与具体字符串修订值。
func (r *RevisionCheck) UnmarshalJSON(data []byte) error {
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

// EditRequest 是一次更新或删除请求。
type EditRequest struct {
	ID                string        `json:"id"`
	Action            EditAction    `json:"action"`
	Patch             *Patch        `json:"patch,omitempty"`
	ExpectedUpdatedAt RevisionCheck `json:"expectedUpdatedAt"`
}

// EditResult 是编辑结果：更新后条目、删除成功标记，或未找到/修订冲突结果码。
type EditResult struct {
	ID      string        `json:"id"`
	Deleted bool          `json:"deleted,omitempty"`
	Code    string        `json:"code,omitempty"`
	Entry   *CatalogEntry `json:"entry,omitempty"`
}

// RunResult 是手动立即执行结果：投递后的任务条目，或未找到/执行中拒绝码。
type RunResult struct {
	ID    string        `json:"id"`
	Code  string        `json:"code,omitempty"`
	Entry *CatalogEntry `json:"entry,omitempty"`
}

// DeleteInactiveResult 是批量删除已结束任务的结果。
type DeleteInactiveResult struct {
	Deleted int `json:"deleted"`
}

// DeliveryLimits 是对外暴露的有效投递间隔限制。
type DeliveryLimits struct {
	NewSessionIntervalSeconds int `json:"newSessionIntervalSeconds"`
}

// SessionActivityItem 是工作区归档准入检查返回的活动任务摘要。
type SessionActivityItem struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// ChangeKind 是向关联会话播报的任务变更类型。
type ChangeKind string

const (
	ChangeCreated ChangeKind = "created"
	ChangeUpdated ChangeKind = "updated"
	ChangeDeleted ChangeKind = "deleted"
)

// CatalogEntry 是面向客户端与工具的定时任务视图，对应原版 ScheduleCatalogEntry。
type CatalogEntry struct {
	Record              store.ScheduleRecord           `json:"record"`
	Target              store.ScheduleTarget           `json:"target"`
	InvolvedSessionIDs  []string                       `json:"involvedSessionIds"`
	Status              string                         `json:"status"`
	CreatedAt           string                         `json:"createdAt,omitempty"`
	UpdatedAt           string                         `json:"updatedAt,omitempty"`
	ExecutionActive     bool                           `json:"executionActive,omitempty"`
	DeliveryFloorEndsAt string                         `json:"deliveryFloorEndsAt,omitempty"`
	LastDelivery        *store.ScheduleDeliveryReceipt `json:"lastDelivery,omitempty"`
}

// ValidateTitle 校验并裁剪任务标题，对应原版 scheduleTitle。
func ValidateTitle(title string) (string, error) {
	normalized := strings.TrimSpace(title)
	if normalized == "" {
		return "", &InputError{Code: ErrCodeInvalidPrompt, Message: RequiredTitleMessage}
	}
	if utf8.RuneCountInString(normalized) > MaxTitleLength {
		return "", &InputError{
			Code:    ErrCodeInvalidPrompt,
			Message: fmt.Sprintf("title must be at most %d characters.", MaxTitleLength),
		}
	}
	return normalized, nil
}

// ValidatePrompt 校验并裁剪任务提示词。
func ValidatePrompt(prompt string) (string, error) {
	normalized := strings.TrimSpace(prompt)
	if normalized == "" {
		return "", &InputError{Code: ErrCodeInvalidPrompt, Message: "prompt must be non-empty after trimming."}
	}
	return normalized, nil
}

// IsRecurringRecord 判定规则是否属于周期性规则（排除 after 和 at）。
func IsRecurringRecord(rec store.ScheduleRecord) bool {
	switch rec.Kind {
	case store.ScheduleKindEvery, store.ScheduleKindDaily, store.ScheduleKindWeekly, store.ScheduleKindCron, store.ScheduleKindRRule:
		return true
	default:
		return false
	}
}

// TimingFromRecord 把已保存记录转为可编辑 Timing；一次性规则保留已提交的绝对目标时刻。
func TimingFromRecord(rec store.ScheduleRecord) Timing {
	switch rec.Kind {
	case store.ScheduleKindAfter, store.ScheduleKindAt:
		return NewAtInstantTiming(rec.ScheduledAt)
	case store.ScheduleKindEvery:
		return NewEveryTiming(rec.EverySeconds)
	case store.ScheduleKindDaily:
		return NewDailyTiming(DailyInput{Time: rec.Time, TimeZone: rec.TimeZone})
	case store.ScheduleKindWeekly:
		return NewWeeklyTiming(WeeklyInput{Time: rec.Time, TimeZone: rec.TimeZone, Weekdays: slices.Clone(rec.Weekdays)})
	case store.ScheduleKindCron:
		return NewCronTiming(CronInput{Expression: rec.Expression, TimeZone: rec.TimeZone})
	case store.ScheduleKindRRule:
		return NewRRuleTiming(rec.RRule)
	default:
		return Timing{}
	}
}

// StoredTimingFromRecord 把已保存记录编码为与存储形态一致的 Timing JSON，供 rules.ParseStored 校验或求值。
func StoredTimingFromRecord(rec store.ScheduleRecord) ([]byte, error) {
	switch rec.Kind {
	case store.ScheduleKindAfter:
		return NewAfterTiming(rec.AfterSeconds).Raw(), nil
	case store.ScheduleKindAt:
		return NewAtInstantTiming(rec.ScheduledAt).Raw(), nil
	case store.ScheduleKindEvery:
		return NewEveryTiming(rec.EverySeconds).Raw(), nil
	case store.ScheduleKindDaily:
		return NewDailyTiming(DailyInput{Time: rec.Time, TimeZone: rec.TimeZone}).Raw(), nil
	case store.ScheduleKindWeekly:
		return NewWeeklyTiming(WeeklyInput{Time: rec.Time, TimeZone: rec.TimeZone, Weekdays: slices.Clone(rec.Weekdays)}).Raw(), nil
	case store.ScheduleKindCron:
		return NewCronTiming(CronInput{Expression: rec.Expression, TimeZone: rec.TimeZone}).Raw(), nil
	case store.ScheduleKindRRule:
		return NewRRuleTiming(rec.RRule).Raw(), nil
	default:
		return nil, &LogError{
			Code:    "corrupt_schedule_log",
			Message: `schedule kind must be "after", "at", "every", "daily", "weekly", "cron", or "rrule"`,
		}
	}
}

// CreateRecord 校验标题、提示词和规则，并基于 nowMS 计算首个严格晚于当前时刻的发生时间。
func CreateRecord(id, title, prompt string, timing Timing, nowMS int64) (store.ScheduleRecord, error) {
	if timing.IsZero() {
		return store.ScheduleRecord{}, &InputError{
			Code:    ErrCodeInvalidRule,
			Message: "timing must contain exactly kind and its matching selector.",
		}
	}
	parsed, err := rules.Parse(timing.Raw())
	if err != nil {
		return store.ScheduleRecord{}, mapRuleError(err)
	}
	normalizedPrompt, err := ValidatePrompt(prompt)
	if err != nil {
		return store.ScheduleRecord{}, err
	}
	normalizedTitle, err := ValidateTitle(title)
	if err != nil {
		return store.ScheduleRecord{}, err
	}
	scheduledAt, err := parsed.First(nowMS)
	if err != nil {
		return store.ScheduleRecord{}, mapRuleError(err)
	}
	return buildRecordFromRule(id, normalizedTitle, normalizedPrompt, parsed, scheduledAt)
}

// UpdateRecord 按原版 updateScheduleRecord 语义应用描述或规则变更：
// 规则语义等价且未恢复时保持原记录（含时区别名与已提交目标）；规则变化或恢复时重新起算。
func UpdateRecord(current store.ScheduleRecord, patch Patch, nowMS int64, resume bool) (store.ScheduleRecord, error) {
	rawTitle := current.Title
	if patch.Title != nil {
		rawTitle = *patch.Title
	}
	title, err := ValidateTitle(rawTitle)
	if err != nil {
		return store.ScheduleRecord{}, err
	}
	rawPrompt := current.Prompt
	if patch.Prompt != nil {
		rawPrompt = *patch.Prompt
	}
	prompt, err := ValidatePrompt(rawPrompt)
	if err != nil {
		return store.ScheduleRecord{}, err
	}

	currentTiming := TimingFromRecord(current)
	nextTiming := currentTiming
	changed := false
	if patch.Timing != nil {
		nextTiming = *patch.Timing
		if nextTiming.IsZero() {
			return store.ScheduleRecord{}, &InputError{
				Code:    ErrCodeInvalidRule,
				Message: "timing must contain exactly kind and its matching selector.",
			}
		}
		normNext, err := rules.Normalize(nextTiming.Raw())
		if err != nil {
			return store.ScheduleRecord{}, mapRuleError(err)
		}
		normCurrent, err := rules.Normalize(currentTiming.Raw())
		if err != nil {
			return store.ScheduleRecord{}, mapRuleError(err)
		}
		changed = !bytes.Equal(normNext, normCurrent)
	}

	nextKind := peekTimingKind(nextTiming.Raw())
	if current.Kind == store.ScheduleKindRRule && nextKind == store.ScheduleKindRRule {
		updated, err := updateRRuleRecord(current, title, prompt, nextTiming, changed, resume, nowMS)
		if err != nil {
			return store.ScheduleRecord{}, rewriteResumeNotFuture(err, resume, changed)
		}
		return updated, nil
	}

	if changed || resume {
		created, err := CreateRecord(current.ID, title, prompt, nextTiming, nowMS)
		if err != nil {
			return store.ScheduleRecord{}, rewriteResumeNotFuture(err, resume, changed)
		}
		return created, nil
	}

	if title == current.Title && prompt == current.Prompt {
		return CloneRecord(current), nil
	}
	out := CloneRecord(current)
	out.Title = title
	out.Prompt = prompt
	return out, nil
}

func updateRRuleRecord(current store.ScheduleRecord, title, prompt string, timing Timing, changed, resume bool, nowMS int64) (store.ScheduleRecord, error) {
	var parsed *rules.Rule
	var err error
	if changed {
		// 新写入的 RRULE 按新建口径严格校验（拒绝无实际筛选效果的 BYSETPOS）。
		parsed, err = rules.Parse(timing.Raw())
	} else {
		// 未变更的旧 RRULE 沿用存储口径，避免因兼容旧任务导致改标题或恢复失败。
		stored, sErr := StoredTimingFromRecord(current)
		if sErr != nil {
			return store.ScheduleRecord{}, sErr
		}
		parsed, err = rules.ParseStored(stored)
	}
	if err != nil {
		return store.ScheduleRecord{}, mapRuleError(err)
	}
	if changed || resume {
		scheduledAt, err := parsed.First(nowMS)
		if err != nil {
			return store.ScheduleRecord{}, mapRuleError(err)
		}
		return buildRecordFromRule(current.ID, title, prompt, parsed, scheduledAt)
	}
	out := CloneRecord(current)
	out.Title = title
	out.Prompt = prompt
	return out, nil
}

func rewriteResumeNotFuture(err error, resume, changed bool) error {
	var inputErr *InputError
	if resume && !changed && errors.As(err, &inputErr) && inputErr.Code == ErrCodeNotFuture {
		return &InputError{
			Code:    ErrCodeNotFuture,
			Message: "This task has no future occurrence. Set a future schedule before resuming it.",
			Cause:   err,
		}
	}
	return err
}

func peekTimingKind(raw []byte) string {
	var header struct {
		Kind string `json:"kind"`
	}
	if err := json.Unmarshal(raw, &header); err != nil {
		return ""
	}
	return header.Kind
}

func buildRecordFromRule(id, title, prompt string, r *rules.Rule, scheduledAt string) (store.ScheduleRecord, error) {
	var payload struct {
		Kind         string `json:"kind"`
		AfterSeconds int64  `json:"after_seconds"`
		EverySeconds int64  `json:"every_seconds"`
		Daily        *struct {
			Time     string `json:"time"`
			TimeZone string `json:"time_zone"`
		} `json:"daily"`
		Weekly *struct {
			Time     string `json:"time"`
			TimeZone string `json:"time_zone"`
			Weekdays []int  `json:"weekdays"`
		} `json:"weekly"`
		Cron *struct {
			Expression string `json:"expression"`
			TimeZone   string `json:"time_zone"`
		} `json:"cron"`
		RRule string `json:"rrule"`
	}
	if err := json.Unmarshal(r.Timing(), &payload); err != nil {
		return store.ScheduleRecord{}, &InputError{Code: ErrCodeInternalError, Message: "failed to decode normalized timing", Cause: err}
	}
	rec := store.ScheduleRecord{
		ID:          id,
		Kind:        r.Kind(),
		Title:       title,
		Prompt:      prompt,
		ScheduledAt: scheduledAt,
	}
	switch r.Kind() {
	case store.ScheduleKindAfter:
		rec.AfterSeconds = payload.AfterSeconds
	case store.ScheduleKindAt:
	case store.ScheduleKindEvery:
		rec.EverySeconds = payload.EverySeconds
	case store.ScheduleKindDaily:
		if payload.Daily != nil {
			rec.Time = payload.Daily.Time
			rec.TimeZone = payload.Daily.TimeZone
		}
	case store.ScheduleKindWeekly:
		if payload.Weekly != nil {
			rec.Time = payload.Weekly.Time
			rec.TimeZone = payload.Weekly.TimeZone
			rec.Weekdays = slices.Clone(payload.Weekly.Weekdays)
		}
	case store.ScheduleKindCron:
		if payload.Cron != nil {
			rec.Expression = payload.Cron.Expression
			rec.TimeZone = payload.Cron.TimeZone
		}
	case store.ScheduleKindRRule:
		rec.RRule = payload.RRule
	}
	return rec, nil
}

// ResolveRecurringOccurrence 解析到期周期规则截至 acceptedMS 的最新应触发时刻与下一次发生时刻。
func ResolveRecurringOccurrence(rec store.ScheduleRecord, acceptedMS int64) (rules.Occurrence, error) {
	raw, err := StoredTimingFromRecord(rec)
	if err != nil {
		return rules.Occurrence{}, err
	}
	parsed, err := rules.ParseStored(raw)
	if err != nil {
		return rules.Occurrence{}, mapRuleError(err)
	}
	occ, err := parsed.Resolve(rec.ScheduledAt, acceptedMS)
	if err != nil {
		return rules.Occurrence{}, mapRuleError(err)
	}
	return occ, nil
}

// FormatScheduleLocalTime 按规则所属时区格式化 UTC 时刻（精度到秒，附带数字偏移）；
// 延时与绝对时刻规则使用 UTC。
func FormatScheduleLocalTime(rec store.ScheduleRecord, instant string) (string, error) {
	ms, err := rules.ParseInstant(instant)
	if err != nil {
		return "", mapRuleError(err)
	}
	raw, err := StoredTimingFromRecord(rec)
	if err != nil {
		return "", err
	}
	parsed, err := rules.ParseStored(raw)
	if err != nil {
		return "", mapRuleError(err)
	}
	return parsed.FormatLocalTime(ms), nil
}

// CompareEntries 复现原版 compareEntries 排序：活动任务在前按 ScheduledAt、ID 升序；
// 非活动任务按最近时间（最近投递 > 更新 > 创建 > 计划时间）倒序，再按 ID 升序。
func CompareEntries(left, right CatalogEntry) int {
	leftActive := left.Status == store.ScheduleStatusActive
	rightActive := right.Status == store.ScheduleStatusActive
	if leftActive != rightActive {
		if leftActive {
			return -1
		}
		return 1
	}
	if leftActive {
		if left.Record.ScheduledAt != right.Record.ScheduledAt {
			return strings.Compare(left.Record.ScheduledAt, right.Record.ScheduledAt)
		}
		return strings.Compare(left.Record.ID, right.Record.ID)
	}
	leftRecent := entryRecent(left)
	rightRecent := entryRecent(right)
	if leftRecent != rightRecent {
		return strings.Compare(rightRecent, leftRecent)
	}
	return strings.Compare(left.Record.ID, right.Record.ID)
}

func entryRecent(e CatalogEntry) string {
	if e.LastDelivery != nil && e.LastDelivery.DeliveredAt != "" {
		return e.LastDelivery.DeliveredAt
	}
	if e.UpdatedAt != "" {
		return e.UpdatedAt
	}
	if e.CreatedAt != "" {
		return e.CreatedAt
	}
	return e.Record.ScheduledAt
}

// CloneRecord 深拷贝任务规则记录。
func CloneRecord(rec store.ScheduleRecord) store.ScheduleRecord {
	out := rec
	if rec.Weekdays != nil {
		out.Weekdays = slices.Clone(rec.Weekdays)
	}
	return out
}

// CloneTarget 拷贝投递目标值。
func CloneTarget(target store.ScheduleTarget) store.ScheduleTarget {
	return target
}

// CloneTask 深拷贝任务及其投递历史，防止读写并发共享底层切片或指针。
func CloneTask(task store.ScheduleTask) store.ScheduleTask {
	out := task
	out.Record = CloneRecord(task.Record)
	out.Target = CloneTarget(task.Target)
	if task.InvolvedSessionIDs != nil {
		out.InvolvedSessionIDs = slices.Clone(task.InvolvedSessionIDs)
	} else {
		out.InvolvedSessionIDs = []string{}
	}
	if task.LastDelivery != nil {
		cp := *task.LastDelivery
		out.LastDelivery = &cp
	}
	if task.PendingDelivery != nil {
		cp := *task.PendingDelivery
		out.PendingDelivery = &cp
	}
	records := make([]store.ScheduleDeliveryRecord, len(task.DeliveryHistory.Records))
	for i, rec := range task.DeliveryHistory.Records {
		records[i] = rec
		if rec.Prompt != nil {
			p := *rec.Prompt
			records[i].Prompt = &p
		}
	}
	out.DeliveryHistory.Records = records
	return out
}

func mapRuleError(err error) error {
	if err == nil {
		return nil
	}
	var rErr *rules.Error
	if !errors.As(err, &rErr) {
		return err
	}
	if rErr.Code == "corrupt_schedule_log" {
		return &LogError{Code: rErr.Code, Message: rErr.Message, Cause: err}
	}
	return &InputError{Code: InputErrorCode(rErr.Code), Message: rErr.Message, Cause: err}
}

// newUUID 使用 crypto/rand 生成 RFC 4122 v4 UUID，避免引入外部依赖。
func newUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(fmt.Sprintf("schedule: generate uuid: %v", err))
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// jsonString 按 JS JSON.stringify 语义编码值，不转义 <、>、&。
func jsonString(v any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		panic(fmt.Sprintf("schedule: json encode: %v", err))
	}
	return strings.TrimSuffix(buf.String(), "\n")
}
