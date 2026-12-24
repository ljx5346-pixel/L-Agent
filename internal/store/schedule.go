// 定时任务、投递记录与恢复状态的持久化层。
//
// 翻译/借鉴自 DSH（MIT License, Copyright (c) 2026 DeepSeek）的
// packages/schedule/schedule/src/storage.ts、delivery-history.ts 与 types.ts：
// 保留原版的规则字段、三种投递目标、修订时间、历史裁剪与游标分页语义。
// 本文件只负责落盘与还原，下一次发生时间的计算由 internal/schedule 负责。

package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// 规则种类取值，对应 schedule_tasks.kind 的约束与原版 ScheduleRecord 的七种分支。
const (
	ScheduleKindAfter  = "after"
	ScheduleKindAt     = "at"
	ScheduleKindEvery  = "every"
	ScheduleKindDaily  = "daily"
	ScheduleKindWeekly = "weekly"
	ScheduleKindCron   = "cron"
	ScheduleKindRRule  = "rrule"
)

// 任务状态取值，对应 schedule_tasks.status。只有 active 有定时义务，paused 与 ended 仍保留展示。
const (
	ScheduleStatusActive = "active"
	ScheduleStatusPaused = "paused"
	ScheduleStatusEnded  = "ended"
)

// 投递目标种类取值，对应 schedule_tasks.target_kind。
const (
	// ScheduleTargetSession 每次投递到同一个已有会话。
	ScheduleTargetSession = "session"
	// ScheduleTargetNewOnce 首次投递创建会话，之后复用该会话。
	ScheduleTargetNewOnce = "new_once"
	// ScheduleTargetNew 每次投递新建会话。
	ScheduleTargetNew = "new"
)

const (
	// MaxScheduleTitleLength 是任务名长度上限，取自原版 MAX_TITLE_LENGTH。
	MaxScheduleTitleLength = 120
	// MinEveryIntervalSeconds 是固定间隔下限，取自原版 MIN_EVERY_INTERVAL_SECONDS。
	MinEveryIntervalSeconds = 60
	// MaxScheduleHistoryLimit 是投递历史单页条数上限，原版 history 请求校验为 1 到 100。
	MaxScheduleHistoryLimit = 100
	// DefaultScheduleHistoryDays 与 DefaultScheduleHistoryRecords 是未配置时的保留窗口与条数上限。
	DefaultScheduleHistoryDays    = 30
	DefaultScheduleHistoryRecords = 200
	MinScheduleHistoryDays        = 1
	MaxScheduleHistoryDays        = 3650
	MinScheduleHistoryRecords     = 1
	MaxScheduleHistoryRecords     = 10000
	// maxScheduleSafeInteger 是原版校验使用的 JS 安全整数上限 2^53-1。
	maxScheduleSafeInteger = 1<<53 - 1
	// scheduleHistoryDay 是保留窗口的天数单位毫秒。
	scheduleHistoryDay = 24 * time.Hour
)

var (
	// ErrCorruptSchedule 表示库中任务或投递记录违反原版持久化边界约束。
	ErrCorruptSchedule = errors.New("定时任务持久数据不合法")
	// ErrScheduleInput 表示定时任务入参未通过原版校验，daemon 层映射为 schedule/input-invalid。
	ErrScheduleInput = errors.New("定时任务入参非法")
	// ErrScheduleCursorNotFound 表示投递历史游标不是该任务已保存的消息标识。
	ErrScheduleCursorNotFound = errors.New("投递历史游标不存在")
)

// scheduleInstantLayout 是规范四位年 UTC 时刻的形状：毫秒固定三位、Z 结尾。
const scheduleInstantLayout = "2006-01-02T15:04:05.000Z"

// scheduleClockPattern 匹配归一为 HH:mm:ss.SSS 的本地时刻，原版不允许闰秒与 24:00。
var scheduleClockPattern = regexp.MustCompile(`^(?:[01]\d|2[0-3]):[0-5]\d:[0-5]\d\.\d{3}$`)

// ScheduleSessionCreateSpec 是目标需要新建会话时的创建参数；空串表示沿用宿主默认值。
type ScheduleSessionCreateSpec struct {
	Cwd         string
	AgentPreset string
}

// ScheduleTarget 是任务的投递目的地，独立于管理该任务的会话。
type ScheduleTarget struct {
	// Kind 取 ScheduleTarget* 之一。
	Kind string
	// SessionID 在 session 下是接收会话，在 new_once 下是创建时预留的会话标识；new 下为空。
	SessionID string
	// Create 仅在 Kind 为 new_once 或 new 时有效。
	Create ScheduleSessionCreateSpec
}

// ScheduleRecord 是任务的规则与已提交的下一次发生时间；只有 Kind 对应的字段有值。
type ScheduleRecord struct {
	ID     string
	Kind   string
	Title  string
	Prompt string
	// AfterSeconds 仅 Kind 为 after 时有效，正的安全整数。
	AfterSeconds int64
	// EverySeconds 仅 Kind 为 every 时有效，不小于 MinEveryIntervalSeconds。
	EverySeconds int64
	// Time 是 daily 与 weekly 的本地时刻，已归一为 HH:mm:ss.SSS。
	Time string
	// TimeZone 是 daily、weekly 与 cron 的 IANA 时区名，canonical 化由 internal/schedule 负责。
	TimeZone string
	// Weekdays 是 weekly 的唯一升序 ISO 星期序号，周一为 1、周日为 7。
	Weekdays []int
	// Expression 是 cron 的五段表达式。
	Expression string
	// RRule 是 rrule 的 DTSTART 与 RRULE 两行。
	RRule string
	// ScheduledAt 是提交的下一次发生时间，活动任务为下一次，结束任务为最后一次。
	ScheduledAt string
}

// ScheduleDeliveryReceipt 是一次已落盘投递的回执，只表示消息被会话接受，不代表模型执行完成。
type ScheduleDeliveryReceipt struct {
	ScheduledAt string
	DeliveredAt string
	// MessageID 是被投递消息的标识，同一任务的回执中唯一，也是历史分页游标。
	MessageID string
	// TargetSessionID 是持久接受该消息的会话。
	TargetSessionID string
}

// ScheduleDeliveryRecord 是保存的回执连同本宿主记录的发送时提示词快照。
type ScheduleDeliveryRecord struct {
	ScheduleDeliveryReceipt
	// Prompt 为空指针表示旧回执没有记录提示词；非空后不再改写。
	Prompt *string
}

// ScheduleDeliveryHistory 是任务保存的投递历史，按追加顺序排列。
type ScheduleDeliveryHistory struct {
	Records []ScheduleDeliveryRecord
	// EarlierRecordsUnavailable 表示保存记录之前可能还有投递，宿主不会重建。
	EarlierRecordsUnavailable bool
	// EarlierRecordsPruned 表示有记录因保留上限被移除。
	EarlierRecordsPruned bool
}

// SchedulePendingDelivery 是 new 目标在一次投递前预留的会话标识；投递失败后重试仍用同一会话。
type SchedulePendingDelivery struct {
	TargetSessionID string
}

// ScheduleTask 是一条持久化的定时任务，对应原版 scheduleTaskSchema 解析后的值。
type ScheduleTask struct {
	Record ScheduleRecord
	Target ScheduleTarget
	// InvolvedSessionIDs 是变更通知涉及的会话：创建与编辑方以及已有或预留的目标会话，不含 new 目标新建的会话。
	InvolvedSessionIDs []string
	// Status 取 ScheduleStatus* 之一。
	Status string
	// CreatedAt 与 UpdatedAt 是规范 UTC 时刻；UpdatedAt 是编辑请求 expectedUpdatedAt 的比对值。
	CreatedAt string
	UpdatedAt string
	// LastDelivery 是最近一次投递回执，必须与投递历史末条一致。
	LastDelivery    *ScheduleDeliveryReceipt
	DeliveryHistory ScheduleDeliveryHistory
	// PendingDelivery 非空表示 new 目标已预留会话标识但该次投递尚未落定。
	PendingDelivery *SchedulePendingDelivery
}

// DeliveryRetentionBounds 是追加投递回执时应用的保留窗口与条数上限，取值域与原版 Config 一致。
type DeliveryRetentionBounds struct {
	// Days 是从本次回执投递时间往前计算的保留天数。
	Days int
	// Records 是每任务最多保留的条数，最新的保留。
	Records int
}

// DefaultDeliveryRetentionBounds 返回原版缺省的保留窗口与条数上限。
func DefaultDeliveryRetentionBounds() DeliveryRetentionBounds {
	return DeliveryRetentionBounds{Days: DefaultScheduleHistoryDays, Records: DefaultScheduleHistoryRecords}
}

// ScheduleHistoryRequest 是投递历史分页请求：Limit 取 1 到 MaxScheduleHistoryLimit，
// Before 是上一页最旧记录的消息标识，为空表示取最新一页。
type ScheduleHistoryRequest struct {
	ID     string
	Limit  int
	Before string
}

// ScheduleHistoryPage 是投递历史的一页，Records 按追加顺序倒序排列（最新在前）。
type ScheduleHistoryPage struct {
	ID                        string
	Records                   []ScheduleDeliveryRecord
	EarlierRecordsUnavailable bool
	EarlierRecordsPruned      bool
	Retention                 DeliveryRetentionBounds
	// NextBefore 是继续读取更早记录时的游标，仅在还有更早的保存记录时非空。
	NextBefore string
}

// ScheduleImportLink 是迁移导入草稿与定时任务的关联记录。
type ScheduleImportLink struct {
	// ImportedID 是 imported_automations.id，TaskID 是 schedule_tasks.id。
	ImportedID string
	TaskID     string
	// LinkedAt 是建立映射的时间，Unix 毫秒。
	LinkedAt int64
}

// ScheduleRepo 管理 schedule_tasks、schedule_deliveries 与 schedule_import_links。
// 记录不存在返回 ErrNotFound，修订不一致返回 ErrConflict，持久数据违反原版约束返回 ErrCorruptSchedule。
type ScheduleRepo interface {
	// Create 写入一条新任务；同一 ID 已存在时返回包装 ErrConflict 的错误。
	Create(ctx context.Context, task ScheduleTask) (ScheduleTask, error)
	// Get 读取一条任务及其投递历史。
	Get(ctx context.Context, id string) (ScheduleTask, error)
	// List 按原版排序返回全部任务：活动任务在前并按 ScheduledAt 升序，其余按最近投递或更新时间倒序，
	// 同序按 ID 升序。投递历史一并载入，与原版启动时整表载入一致。
	List(ctx context.Context) ([]ScheduleTask, error)
	// Save 写入任务及其投递历史；expectedUpdatedAt 非空时要求与库中修订一致，
	// 不一致返回 ErrConflict，记录不存在返回 ErrNotFound。为 nil 时不校验修订，按 put 语义覆盖写入。
	Save(ctx context.Context, task ScheduleTask, expectedUpdatedAt *string) (ScheduleTask, error)
	// Delete 删除任务及其投递历史与导入映射；expectedUpdatedAt 语义同 Save，任务不存在返回 ErrNotFound。
	Delete(ctx context.Context, id string, expectedUpdatedAt *string) error
	// DeleteEnded 删除全部已结束任务及其投递历史与导入映射，返回删除的任务数。
	DeleteEnded(ctx context.Context) (int, error)
	// History 按追加顺序倒序分页读取任务的投递历史；任务不存在返回 ErrNotFound，
	// 游标不存在返回 ErrScheduleCursorNotFound，Limit 越界返回 ErrScheduleInput。
	History(ctx context.Context, req ScheduleHistoryRequest, bounds DeliveryRetentionBounds) (ScheduleHistoryPage, error)
	// LinkImportedAutomation 把迁移导入的自动化草稿关联到定时任务；只记录映射，
	// 不改草稿、不补执行目标、不激活草稿。草稿或任务不存在返回 ErrNotFound。
	LinkImportedAutomation(ctx context.Context, importedID, taskID string) (ScheduleImportLink, error)
	// ImportedAutomationLink 读取导入草稿与定时任务的关联；未建立映射返回 ErrNotFound。
	ImportedAutomationLink(ctx context.Context, importedID string) (ScheduleImportLink, error)
}

// Schedule 返回定时任务与投递记录仓库；仓库不持有额外状态，可重复调用。
func (d *DB) Schedule() ScheduleRepo { return NewScheduleRepo(d) }

// NewScheduleRepo 基于已迁移的 DB 创建仓库。
func NewScheduleRepo(db *DB) ScheduleRepo {
	return &scheduleRepo{db: db.sql}
}

type scheduleRepo struct {
	db *sql.DB
}

// scheduleTaskColumnNames 是 schedule_tasks 的列清单，所有 SELECT、写入与扫描都按此顺序。
var scheduleTaskColumnNames = []string{
	"id", "kind", "title", "prompt", "after_seconds", "every_seconds", "local_time", "time_zone",
	"weekdays", "expression", "rrule", "scheduled_at", "target_kind", "target_session_id",
	"create_cwd", "create_agent_preset", "involved_session_ids", "status", "created_at", "updated_at",
	"last_scheduled_at", "last_delivered_at", "last_message_id", "last_target_session_id",
	"earlier_records_unavailable", "earlier_records_pruned", "pending_target_session_id",
}

var scheduleTaskColumns = strings.Join(scheduleTaskColumnNames, ", ")

// scheduleTaskUpsertSQL 返回覆盖写入任务行的语句：主键冲突时更新除主键外的全部列。
func scheduleTaskUpsertSQL() string {
	updates := make([]string, 0, len(scheduleTaskColumnNames))
	for _, name := range scheduleTaskColumnNames {
		if name == "id" {
			continue
		}
		updates = append(updates, name+" = excluded."+name)
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?, ", len(scheduleTaskColumnNames)), ", ")
	return `INSERT INTO schedule_tasks (` + scheduleTaskColumns + `) VALUES (` + placeholders +
		`) ON CONFLICT(id) DO UPDATE SET ` + strings.Join(updates, ", ")
}

var scheduleTaskUpsert = scheduleTaskUpsertSQL()

// scheduleTaskInsertSQL 返回新增任务行的语句：主键冲突交由唯一约束报错，由调用方转为 ErrConflict。
func scheduleTaskInsertSQL() string {
	placeholders := strings.TrimSuffix(strings.Repeat("?, ", len(scheduleTaskColumnNames)), ", ")
	return `INSERT INTO schedule_tasks (` + scheduleTaskColumns + `) VALUES (` + placeholders + `)`
}

var scheduleTaskInsert = scheduleTaskInsertSQL()

// scheduleTaskArgs 按 scheduleTaskColumnNames 的顺序生成任务行的绑定参数。
func scheduleTaskArgs(task ScheduleTask) []any {
	var lastScheduled, lastDelivered, lastMessage, lastTarget, pending string
	if task.LastDelivery != nil {
		lastScheduled = task.LastDelivery.ScheduledAt
		lastDelivered = task.LastDelivery.DeliveredAt
		lastMessage = task.LastDelivery.MessageID
		lastTarget = task.LastDelivery.TargetSessionID
	}
	if task.PendingDelivery != nil {
		pending = task.PendingDelivery.TargetSessionID
	}
	return []any{
		task.Record.ID, task.Record.Kind, task.Record.Title, task.Record.Prompt,
		task.Record.AfterSeconds, task.Record.EverySeconds, task.Record.Time, task.Record.TimeZone,
		marshalScheduleInts(task.Record.Weekdays), task.Record.Expression, task.Record.RRule, task.Record.ScheduledAt,
		task.Target.Kind, task.Target.SessionID, task.Target.Create.Cwd, task.Target.Create.AgentPreset,
		marshalScheduleStrings(task.InvolvedSessionIDs), task.Status, task.CreatedAt, task.UpdatedAt,
		lastScheduled, lastDelivered, lastMessage, lastTarget,
		boolInt(task.DeliveryHistory.EarlierRecordsUnavailable), boolInt(task.DeliveryHistory.EarlierRecordsPruned),
		pending,
	}
}

// marshalScheduleInts 把整数数组写成 JSON；空数组写 "[]"，避免与 nil 混淆。
func marshalScheduleInts(list []int) string {
	if len(list) == 0 {
		return "[]"
	}
	body, err := json.Marshal(list)
	if err != nil {
		return "[]"
	}
	return string(body)
}

// marshalScheduleStrings 把字符串数组写成 JSON；空数组写 "[]"。
func marshalScheduleStrings(list []string) string {
	if len(list) == 0 {
		return "[]"
	}
	body, err := json.Marshal(list)
	if err != nil {
		return "[]"
	}
	return string(body)
}

// decodeScheduleInts 解析整数数组列；空串与 null 视为空数组。
func decodeScheduleInts(raw, field string) ([]int, error) {
	if raw == "" || raw == "null" {
		return []int{}, nil
	}
	var list []int
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		return nil, fmt.Errorf("%s 不是合法 JSON 整数数组: %w", field, err)
	}
	if list == nil {
		list = []int{}
	}
	return list, nil
}

// decodeScheduleStrings 解析字符串数组列；空串与 null 视为空数组。
func decodeScheduleStrings(raw, field string) ([]string, error) {
	if raw == "" || raw == "null" {
		return []string{}, nil
	}
	var list []string
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		return nil, fmt.Errorf("%s 不是合法 JSON 字符串数组: %w", field, err)
	}
	if list == nil {
		list = []string{}
	}
	return list, nil
}

// parseScheduleInstant 解析规范四位年 UTC 时刻；不符合原版 instantSchema 的取值返回 false。
func parseScheduleInstant(value string) (time.Time, bool) {
	// 原版拒绝 0000 年，而 Go 的 time 包接受它，须显式排除。
	if strings.HasPrefix(value, "0000-") {
		return time.Time{}, false
	}
	t, err := time.Parse(scheduleInstantLayout, value)
	if err != nil {
		return time.Time{}, false
	}
	t = t.UTC()
	// 往返格式化拒绝未补零、非毫秒精度与非 Z 结尾等形状差异。
	if t.Format(scheduleInstantLayout) != value {
		return time.Time{}, false
	}
	return t, true
}

// validateScheduleID 校验任务标识、会话标识与消息标识：非空且首尾无空白。
func validateScheduleID(value, field string) error {
	if value == "" || strings.TrimSpace(value) != value {
		return fmt.Errorf("%s 必须是非空且首尾无空白的字符串", field)
	}
	return nil
}

// validateScheduleTitle 校验落库任务名：已去首尾空白、非空且不超过长度上限。
func validateScheduleTitle(value string) error {
	if strings.TrimSpace(value) == "" {
		return errors.New("title 必须是非空字符串")
	}
	if strings.TrimSpace(value) != value {
		return errors.New("title 必须已去首尾空白")
	}
	if utf8.RuneCountInString(value) > MaxScheduleTitleLength {
		return fmt.Errorf("title 不得超过 %d 个字符", MaxScheduleTitleLength)
	}
	return nil
}

// validateSchedulePrompt 校验落库提示词：已去首尾空白且非空。
func validateSchedulePrompt(value string) error {
	if value == "" || strings.TrimSpace(value) != value {
		return errors.New("prompt 必须是非空且已去首尾空白的字符串")
	}
	return nil
}

// scheduleExtraFields 返回记录中不属于该 kind 却带值的字段名，对应原版的精确键集合检查。
func scheduleExtraFields(rec ScheduleRecord, kind string) []string {
	var extra []string
	if kind != ScheduleKindAfter && rec.AfterSeconds != 0 {
		extra = append(extra, "afterSeconds")
	}
	if kind != ScheduleKindEvery && rec.EverySeconds != 0 {
		extra = append(extra, "everySeconds")
	}
	if kind != ScheduleKindDaily && kind != ScheduleKindWeekly && rec.Time != "" {
		extra = append(extra, "time")
	}
	if kind != ScheduleKindDaily && kind != ScheduleKindWeekly && kind != ScheduleKindCron && rec.TimeZone != "" {
		extra = append(extra, "timeZone")
	}
	if kind != ScheduleKindWeekly && len(rec.Weekdays) != 0 {
		extra = append(extra, "weekdays")
	}
	if kind != ScheduleKindCron && rec.Expression != "" {
		extra = append(extra, "expression")
	}
	if kind != ScheduleKindRRule && rec.RRule != "" {
		extra = append(extra, "rrule")
	}
	return extra
}

// validateScheduleRecord 校验规则字段与当前 kind 的一致性。
func validateScheduleRecord(rec ScheduleRecord) error {
	switch rec.Kind {
	case ScheduleKindAfter:
		if rec.AfterSeconds <= 0 || rec.AfterSeconds > maxScheduleSafeInteger {
			return errors.New("afterSeconds 必须是正的安全整数")
		}
	case ScheduleKindAt:
	case ScheduleKindEvery:
		if rec.EverySeconds < MinEveryIntervalSeconds || rec.EverySeconds > maxScheduleSafeInteger/1000 {
			return fmt.Errorf("everySeconds 必须是不小于 %d 且毫秒间隔仍为安全整数的值", MinEveryIntervalSeconds)
		}
	case ScheduleKindDaily:
		if !scheduleClockPattern.MatchString(rec.Time) {
			return errors.New("time 必须是归一为 HH:mm:ss.SSS 的本地时刻")
		}
		if strings.TrimSpace(rec.TimeZone) == "" {
			return errors.New("timeZone 不能为空")
		}
	case ScheduleKindWeekly:
		if !scheduleClockPattern.MatchString(rec.Time) {
			return errors.New("time 必须是归一为 HH:mm:ss.SSS 的本地时刻")
		}
		if strings.TrimSpace(rec.TimeZone) == "" {
			return errors.New("timeZone 不能为空")
		}
		if len(rec.Weekdays) == 0 {
			return errors.New("weekdays 不能为空")
		}
		previous := 0
		for _, day := range rec.Weekdays {
			if day < 1 || day > 7 {
				return errors.New("weekdays 每项必须是 1 到 7 的 ISO 星期序号")
			}
			if day <= previous {
				return errors.New("weekdays 必须是唯一升序的 ISO 星期序号")
			}
			previous = day
		}
	case ScheduleKindCron:
		if strings.TrimSpace(rec.Expression) == "" {
			return errors.New("expression 不能为空")
		}
		if strings.TrimSpace(rec.TimeZone) == "" {
			return errors.New("timeZone 不能为空")
		}
	case ScheduleKindRRule:
		if strings.TrimSpace(rec.RRule) == "" {
			return errors.New("rrule 不能为空")
		}
	default:
		return fmt.Errorf("规则种类 %q 不在支持范围内", rec.Kind)
	}
	if extra := scheduleExtraFields(rec, rec.Kind); len(extra) > 0 {
		return fmt.Errorf("%s 规则不能带字段 %s", rec.Kind, strings.Join(extra, ", "))
	}
	return nil
}

// validateScheduleCreateSpec 校验新建会话参数：空串表示沿用宿主默认值，非空时不得带首尾空白。
func validateScheduleCreateSpec(spec ScheduleSessionCreateSpec) error {
	if spec.Cwd != "" && strings.TrimSpace(spec.Cwd) != spec.Cwd {
		return errors.New("create.cwd 不能带首尾空白")
	}
	if spec.AgentPreset != "" && strings.TrimSpace(spec.AgentPreset) != spec.AgentPreset {
		return errors.New("create.agentPreset 不能带首尾空白")
	}
	return nil
}

// validateScheduleTarget 校验投递目标：种类合法、会话标识与创建参数匹配该种类。
func validateScheduleTarget(target ScheduleTarget) error {
	switch target.Kind {
	case ScheduleTargetSession:
		if err := validateScheduleID(target.SessionID, "target.sessionId"); err != nil {
			return err
		}
		if target.Create.Cwd != "" || target.Create.AgentPreset != "" {
			return errors.New("session 目标不带 create 参数")
		}
	case ScheduleTargetNewOnce:
		if err := validateScheduleID(target.SessionID, "target.sessionId"); err != nil {
			return err
		}
		if err := validateScheduleCreateSpec(target.Create); err != nil {
			return err
		}
	case ScheduleTargetNew:
		if target.SessionID != "" {
			return errors.New("new 目标不带预留会话标识")
		}
		if err := validateScheduleCreateSpec(target.Create); err != nil {
			return err
		}
	default:
		return fmt.Errorf("目标种类 %q 不在支持范围内", target.Kind)
	}
	return nil
}

// validateScheduleReceipt 校验一条投递回执；hasReceiptTarget 为假时回执必须写明目标会话。
func validateScheduleReceipt(r ScheduleDeliveryReceipt, hasReceiptTarget bool) error {
	if _, ok := parseScheduleInstant(r.ScheduledAt); !ok {
		return errors.New("回执 scheduledAt 必须是规范四位年 UTC 时刻")
	}
	if _, ok := parseScheduleInstant(r.DeliveredAt); !ok {
		return errors.New("回执 deliveredAt 必须是规范四位年 UTC 时刻")
	}
	if err := validateScheduleID(r.MessageID, "messageId"); err != nil {
		return err
	}
	if r.TargetSessionID == "" {
		if !hasReceiptTarget {
			return errors.New("没有已有目标的回执必须写明 targetSessionId")
		}
		return nil
	}
	return validateScheduleID(r.TargetSessionID, "targetSessionId")
}

// validateScheduleDeliveries 校验最近回执与投递历史：消息标识在任务内唯一，最近回执等于历史末条。
func validateScheduleDeliveries(task ScheduleTask) error {
	hasReceiptTarget := task.Target.Kind != ScheduleTargetNew && task.Target.SessionID != ""
	seen := make(map[string]bool, len(task.DeliveryHistory.Records))
	for _, rec := range task.DeliveryHistory.Records {
		if err := validateScheduleReceipt(rec.ScheduleDeliveryReceipt, hasReceiptTarget); err != nil {
			return err
		}
		if seen[rec.MessageID] {
			return fmt.Errorf("投递历史消息标识 %s 在同一任务内重复", rec.MessageID)
		}
		seen[rec.MessageID] = true
	}
	if task.LastDelivery != nil {
		if err := validateScheduleReceipt(*task.LastDelivery, hasReceiptTarget); err != nil {
			return err
		}
	}
	records := task.DeliveryHistory.Records
	if len(records) == 0 {
		if task.LastDelivery != nil {
			return errors.New("最近回执必须与投递历史末条一致")
		}
		return nil
	}
	latest := records[len(records)-1]
	if task.LastDelivery == nil || *task.LastDelivery != latest.ScheduleDeliveryReceipt {
		return errors.New("最近回执必须与投递历史末条一致")
	}
	return nil
}

// validateScheduleTask 校验任务值是否满足原版持久化边界，写入前与解码后共用同一套判定。
func validateScheduleTask(task ScheduleTask) error {
	rec := task.Record
	if err := validateScheduleID(rec.ID, "id"); err != nil {
		return err
	}
	if err := validateScheduleTitle(rec.Title); err != nil {
		return err
	}
	if err := validateSchedulePrompt(rec.Prompt); err != nil {
		return err
	}
	if _, ok := parseScheduleInstant(rec.ScheduledAt); !ok {
		return errors.New("scheduledAt 必须是规范四位年 UTC 时刻")
	}
	if err := validateScheduleRecord(rec); err != nil {
		return err
	}
	if err := validateScheduleTarget(task.Target); err != nil {
		return err
	}
	for _, id := range task.InvolvedSessionIDs {
		if err := validateScheduleID(id, "involvedSessionIds"); err != nil {
			return err
		}
	}
	if task.Status != ScheduleStatusActive && task.Status != ScheduleStatusPaused && task.Status != ScheduleStatusEnded {
		return fmt.Errorf("任务状态 %q 不在支持范围内", task.Status)
	}
	if _, ok := parseScheduleInstant(task.CreatedAt); !ok {
		return errors.New("createdAt 必须是规范四位年 UTC 时刻")
	}
	if _, ok := parseScheduleInstant(task.UpdatedAt); !ok {
		return errors.New("updatedAt 必须是规范四位年 UTC 时刻")
	}
	if task.PendingDelivery != nil {
		if err := validateScheduleID(task.PendingDelivery.TargetSessionID, "pendingDelivery.targetSessionId"); err != nil {
			return err
		}
	}
	return validateScheduleDeliveries(task)
}

// defaultScheduleSessionID 返回未指定目标时预留的稳定会话标识，与原版 defaultSessionId 的 sha256 派生一致。
func defaultScheduleSessionID(id string) string {
	sum := sha256.Sum256([]byte(id))
	return "session-schedule-" + hex.EncodeToString(sum[:])
}

// normalizeScheduleTask 按原版 scheduleTaskSchema 的 transform 补齐缺省值：
// new_once 未带预留会话标识时用由任务标识派生的稳定会话标识。
func normalizeScheduleTask(task *ScheduleTask) {
	if task.Target.Kind == ScheduleTargetNewOnce && task.Target.SessionID == "" {
		task.Target.SessionID = defaultScheduleSessionID(task.Record.ID)
	}
	if task.DeliveryHistory.Records == nil {
		task.DeliveryHistory.Records = []ScheduleDeliveryRecord{}
	}
}

// scanScheduleTask 读取任务行并还原任务值；投递历史由调用方另行载入后经 assembleScheduleTask 装配。
func scanScheduleTask(sc rowScanner) (ScheduleTask, error) {
	var (
		task                                                  ScheduleTask
		weekdaysJSON, involvedJSON                            string
		earlierUnavailable, earlierPruned                     int
		lastScheduled, lastDelivered, lastMessage, lastTarget string
		pending                                               string
	)
	if err := sc.Scan(
		&task.Record.ID, &task.Record.Kind, &task.Record.Title, &task.Record.Prompt,
		&task.Record.AfterSeconds, &task.Record.EverySeconds, &task.Record.Time, &task.Record.TimeZone,
		&weekdaysJSON, &task.Record.Expression, &task.Record.RRule, &task.Record.ScheduledAt,
		&task.Target.Kind, &task.Target.SessionID, &task.Target.Create.Cwd, &task.Target.Create.AgentPreset,
		&involvedJSON, &task.Status, &task.CreatedAt, &task.UpdatedAt,
		&lastScheduled, &lastDelivered, &lastMessage, &lastTarget,
		&earlierUnavailable, &earlierPruned, &pending,
	); err != nil {
		return ScheduleTask{}, err
	}
	weekdays, err := decodeScheduleInts(weekdaysJSON, "weekdays")
	if err != nil {
		return ScheduleTask{}, fmt.Errorf("%w: 任务 %s: %v", ErrCorruptSchedule, task.Record.ID, err)
	}
	task.Record.Weekdays = weekdays
	involved, err := decodeScheduleStrings(involvedJSON, "involvedSessionIds")
	if err != nil {
		return ScheduleTask{}, fmt.Errorf("%w: 任务 %s: %v", ErrCorruptSchedule, task.Record.ID, err)
	}
	task.InvolvedSessionIDs = involved
	task.DeliveryHistory.EarlierRecordsUnavailable = earlierUnavailable != 0
	task.DeliveryHistory.EarlierRecordsPruned = earlierPruned != 0
	if lastMessage != "" {
		task.LastDelivery = &ScheduleDeliveryReceipt{
			ScheduledAt: lastScheduled, DeliveredAt: lastDelivered,
			MessageID: lastMessage, TargetSessionID: lastTarget,
		}
	} else if lastScheduled != "" || lastDelivered != "" || lastTarget != "" {
		return ScheduleTask{}, fmt.Errorf("%w: 任务 %s 的最近回执缺少消息标识", ErrCorruptSchedule, task.Record.ID)
	}
	if pending != "" {
		task.PendingDelivery = &SchedulePendingDelivery{TargetSessionID: pending}
	}
	return task, nil
}

// assembleScheduleTask 装配投递历史、补齐缺省值并校验解码结果；违反原版约束返回 ErrCorruptSchedule。
func assembleScheduleTask(task ScheduleTask, records []ScheduleDeliveryRecord) (ScheduleTask, error) {
	task.DeliveryHistory.Records = records
	normalizeScheduleTask(&task)
	if err := validateScheduleTask(task); err != nil {
		return ScheduleTask{}, fmt.Errorf("%w: 任务 %s: %v", ErrCorruptSchedule, task.Record.ID, err)
	}
	return task, nil
}

// loadScheduleDeliveries 按追加顺序读取任务的投递历史。
func loadScheduleDeliveries(ctx context.Context, db *sql.DB, taskID string) ([]ScheduleDeliveryRecord, error) {
	rows, err := db.QueryContext(ctx,
		`SELECT message_id, scheduled_at, delivered_at, target_session_id, prompt, has_prompt
		 FROM schedule_deliveries WHERE task_id = ? ORDER BY seq`, taskID)
	if err != nil {
		return nil, fmt.Errorf("查询任务 %s 的投递记录: %w", taskID, err)
	}
	defer rows.Close()
	list := []ScheduleDeliveryRecord{}
	for rows.Next() {
		var (
			rec       ScheduleDeliveryRecord
			prompt    string
			hasPrompt int
		)
		if err := rows.Scan(&rec.MessageID, &rec.ScheduledAt, &rec.DeliveredAt, &rec.TargetSessionID,
			&prompt, &hasPrompt); err != nil {
			return nil, fmt.Errorf("读取任务 %s 的投递记录: %w", taskID, err)
		}
		if hasPrompt != 0 {
			snapshot := prompt
			rec.Prompt = &snapshot
		}
		list = append(list, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("读取任务 %s 的投递记录: %w", taskID, err)
	}
	return list, nil
}

// syncScheduleDeliveries 把任务的投递历史同步到 schedule_deliveries：历史只在末尾追加、
// 只在开头裁剪，因此已有行是新历史的前缀时只追加尾部；不是前缀时重写该任务的全部记录。
func syncScheduleDeliveries(ctx context.Context, tx *sql.Tx, taskID string, records []ScheduleDeliveryRecord) error {
	rows, err := tx.QueryContext(ctx,
		`SELECT message_id FROM schedule_deliveries WHERE task_id = ? ORDER BY seq`, taskID)
	if err != nil {
		return fmt.Errorf("查询任务 %s 的投递记录: %w", taskID, err)
	}
	var existing []string
	for rows.Next() {
		var messageID string
		if err := rows.Scan(&messageID); err != nil {
			rows.Close()
			return fmt.Errorf("读取任务 %s 的投递记录: %w", taskID, err)
		}
		existing = append(existing, messageID)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("读取任务 %s 的投递记录: %w", taskID, err)
	}
	rows.Close()

	prefix := len(existing) <= len(records)
	for i := 0; prefix && i < len(existing); i++ {
		prefix = existing[i] == records[i].MessageID
	}
	if prefix {
		return insertScheduleDeliveries(ctx, tx, taskID, records[len(existing):])
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM schedule_deliveries WHERE task_id = ?`, taskID); err != nil {
		return fmt.Errorf("清理任务 %s 的投递记录: %w", taskID, err)
	}
	return insertScheduleDeliveries(ctx, tx, taskID, records)
}

// insertScheduleDeliveries 按追加顺序写入投递记录；seq 由主键自增维持追加次序。
func insertScheduleDeliveries(ctx context.Context, tx *sql.Tx, taskID string, records []ScheduleDeliveryRecord) error {
	if len(records) == 0 {
		return nil
	}
	stmt, err := tx.PrepareContext(ctx,
		`INSERT INTO schedule_deliveries (task_id, message_id, scheduled_at, delivered_at, target_session_id, prompt, has_prompt)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return fmt.Errorf("写入任务 %s 的投递记录: %w", taskID, err)
	}
	defer stmt.Close()
	for _, rec := range records {
		prompt, hasPrompt := "", 0
		if rec.Prompt != nil {
			prompt, hasPrompt = *rec.Prompt, 1
		}
		if _, err := stmt.ExecContext(ctx, taskID, rec.MessageID, rec.ScheduledAt, rec.DeliveredAt,
			rec.TargetSessionID, prompt, hasPrompt); err != nil {
			if strings.Contains(err.Error(), "UNIQUE constraint failed") {
				return fmt.Errorf("%w: 任务 %s 的投递消息 %s 已存在", ErrConflict, taskID, rec.MessageID)
			}
			return fmt.Errorf("写入任务 %s 的投递记录: %w", taskID, err)
		}
	}
	return nil
}

func (r *scheduleRepo) Create(ctx context.Context, task ScheduleTask) (ScheduleTask, error) {
	normalizeScheduleTask(&task)
	if err := validateScheduleTask(task); err != nil {
		return ScheduleTask{}, fmt.Errorf("%w: %v", ErrScheduleInput, err)
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return ScheduleTask{}, fmt.Errorf("开启定时任务事务: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, scheduleTaskInsert, scheduleTaskArgs(task)...); err != nil {
		if strings.Contains(err.Error(), "UNIQUE constraint failed") {
			return ScheduleTask{}, fmt.Errorf("%w: 定时任务 %s 已存在", ErrConflict, task.Record.ID)
		}
		return ScheduleTask{}, fmt.Errorf("写入定时任务 %s: %w", task.Record.ID, err)
	}
	if err := syncScheduleDeliveries(ctx, tx, task.Record.ID, task.DeliveryHistory.Records); err != nil {
		return ScheduleTask{}, err
	}
	if err := tx.Commit(); err != nil {
		return ScheduleTask{}, fmt.Errorf("提交定时任务事务: %w", err)
	}
	return task, nil
}

func (r *scheduleRepo) Get(ctx context.Context, id string) (ScheduleTask, error) {
	row := r.db.QueryRowContext(ctx, `SELECT `+scheduleTaskColumns+` FROM schedule_tasks WHERE id = ?`, id)
	task, err := scanScheduleTask(row)
	if errors.Is(err, sql.ErrNoRows) {
		return ScheduleTask{}, fmt.Errorf("%w: 定时任务 %s", ErrNotFound, id)
	}
	if err != nil {
		return ScheduleTask{}, err
	}
	records, err := loadScheduleDeliveries(ctx, r.db, id)
	if err != nil {
		return ScheduleTask{}, err
	}
	return assembleScheduleTask(task, records)
}

func (r *scheduleRepo) List(ctx context.Context) ([]ScheduleTask, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT `+scheduleTaskColumns+` FROM schedule_tasks`)
	if err != nil {
		return nil, fmt.Errorf("查询定时任务: %w", err)
	}
	var tasks []ScheduleTask
	for rows.Next() {
		task, err := scanScheduleTask(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		tasks = append(tasks, task)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("读取定时任务: %w", err)
	}
	// 连接池只留一个连接，必须先关闭任务行集再逐个载入投递历史。
	rows.Close()

	for i := range tasks {
		records, err := loadScheduleDeliveries(ctx, r.db, tasks[i].Record.ID)
		if err != nil {
			return nil, err
		}
		tasks[i], err = assembleScheduleTask(tasks[i], records)
		if err != nil {
			return nil, err
		}
	}
	sort.SliceStable(tasks, func(i, j int) bool { return scheduleTaskLess(tasks[i], tasks[j]) })
	return tasks, nil
}

// scheduleTaskLess 复现原版 compareEntries：活动任务在前并按 ScheduledAt、ID 升序；
// 非活动任务按最近时间倒序再按 ID 升序，保证分页在相同时间戳下仍然稳定。
func scheduleTaskLess(left, right ScheduleTask) bool {
	leftActive := left.Status == ScheduleStatusActive
	rightActive := right.Status == ScheduleStatusActive
	if leftActive != rightActive {
		return leftActive
	}
	if leftActive {
		if left.Record.ScheduledAt != right.Record.ScheduledAt {
			return left.Record.ScheduledAt < right.Record.ScheduledAt
		}
		return left.Record.ID < right.Record.ID
	}
	leftRecent, rightRecent := scheduleTaskRecent(left), scheduleTaskRecent(right)
	if leftRecent != rightRecent {
		return leftRecent > rightRecent
	}
	return left.Record.ID < right.Record.ID
}

// scheduleTaskRecent 取非活动任务排序用的最近时间：最近投递时间优先，其次更新时间、创建时间与下一次发生时间。
func scheduleTaskRecent(task ScheduleTask) string {
	if task.LastDelivery != nil {
		return task.LastDelivery.DeliveredAt
	}
	if task.UpdatedAt != "" {
		return task.UpdatedAt
	}
	if task.CreatedAt != "" {
		return task.CreatedAt
	}
	return task.Record.ScheduledAt
}

func (r *scheduleRepo) Save(ctx context.Context, task ScheduleTask, expectedUpdatedAt *string) (ScheduleTask, error) {
	normalizeScheduleTask(&task)
	if err := validateScheduleTask(task); err != nil {
		return ScheduleTask{}, fmt.Errorf("%w: %v", ErrScheduleInput, err)
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return ScheduleTask{}, fmt.Errorf("开启定时任务事务: %w", err)
	}
	defer tx.Rollback()

	// 修订校验与写入放在同一事务内，避免并发编辑读到同一个旧修订后互相覆盖。
	var stored string
	scanErr := tx.QueryRowContext(ctx, `SELECT updated_at FROM schedule_tasks WHERE id = ?`, task.Record.ID).Scan(&stored)
	exists := scanErr == nil
	if scanErr != nil && !errors.Is(scanErr, sql.ErrNoRows) {
		return ScheduleTask{}, fmt.Errorf("查询定时任务 %s 的修订: %w", task.Record.ID, scanErr)
	}
	if expectedUpdatedAt != nil {
		if !exists {
			return ScheduleTask{}, fmt.Errorf("%w: 定时任务 %s", ErrNotFound, task.Record.ID)
		}
		if stored != *expectedUpdatedAt {
			return ScheduleTask{}, fmt.Errorf("%w: 定时任务 %s 已被修改", ErrConflict, task.Record.ID)
		}
	}
	if _, err := tx.ExecContext(ctx, scheduleTaskUpsert, scheduleTaskArgs(task)...); err != nil {
		if strings.Contains(err.Error(), "UNIQUE constraint failed") {
			return ScheduleTask{}, fmt.Errorf("%w: 定时任务 %s 写入冲突", ErrConflict, task.Record.ID)
		}
		return ScheduleTask{}, fmt.Errorf("写入定时任务 %s: %w", task.Record.ID, err)
	}
	if err := syncScheduleDeliveries(ctx, tx, task.Record.ID, task.DeliveryHistory.Records); err != nil {
		return ScheduleTask{}, err
	}
	if err := tx.Commit(); err != nil {
		return ScheduleTask{}, fmt.Errorf("提交定时任务事务: %w", err)
	}
	return task, nil
}

func (r *scheduleRepo) Delete(ctx context.Context, id string, expectedUpdatedAt *string) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("开启定时任务事务: %w", err)
	}
	defer tx.Rollback()
	var stored string
	scanErr := tx.QueryRowContext(ctx, `SELECT updated_at FROM schedule_tasks WHERE id = ?`, id).Scan(&stored)
	if errors.Is(scanErr, sql.ErrNoRows) {
		return fmt.Errorf("%w: 定时任务 %s", ErrNotFound, id)
	}
	if scanErr != nil {
		return fmt.Errorf("查询定时任务 %s 的修订: %w", id, scanErr)
	}
	if expectedUpdatedAt != nil && stored != *expectedUpdatedAt {
		return fmt.Errorf("%w: 定时任务 %s 已被修改", ErrConflict, id)
	}
	if err := deleteScheduleTaskRows(ctx, tx, id); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("提交定时任务事务: %w", err)
	}
	return nil
}

// deleteScheduleTaskRows 删除任务本体、投递记录与指向该任务的导入映射。
func deleteScheduleTaskRows(ctx context.Context, tx *sql.Tx, id string) error {
	for _, query := range []string{
		`DELETE FROM schedule_deliveries WHERE task_id = ?`,
		`DELETE FROM schedule_import_links WHERE task_id = ?`,
		`DELETE FROM schedule_tasks WHERE id = ?`,
	} {
		if _, err := tx.ExecContext(ctx, query, id); err != nil {
			return fmt.Errorf("删除定时任务 %s: %w", id, err)
		}
	}
	return nil
}

func (r *scheduleRepo) DeleteEnded(ctx context.Context) (int, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("开启定时任务事务: %w", err)
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT id FROM schedule_tasks WHERE status = ?`, ScheduleStatusEnded)
	if err != nil {
		return 0, fmt.Errorf("查询已结束定时任务: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, fmt.Errorf("读取已结束定时任务: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, fmt.Errorf("读取已结束定时任务: %w", err)
	}
	rows.Close()
	for _, id := range ids {
		if err := deleteScheduleTaskRows(ctx, tx, id); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("提交定时任务事务: %w", err)
	}
	return len(ids), nil
}

func (r *scheduleRepo) History(ctx context.Context, req ScheduleHistoryRequest, bounds DeliveryRetentionBounds) (ScheduleHistoryPage, error) {
	if err := validateScheduleHistoryLimit(req.Limit); err != nil {
		return ScheduleHistoryPage{}, err
	}
	if err := validateRetentionBounds(bounds); err != nil {
		return ScheduleHistoryPage{}, err
	}
	task, err := r.Get(ctx, req.ID)
	if err != nil {
		return ScheduleHistoryPage{}, err
	}
	return PageScheduleHistory(task, req, bounds)
}

// validateScheduleHistoryLimit 校验投递历史单页条数，原版要求 1 到 100 的整数。
func validateScheduleHistoryLimit(limit int) error {
	if limit < 1 || limit > MaxScheduleHistoryLimit {
		return fmt.Errorf("%w: 投递历史 limit 必须为 1 到 %d", ErrScheduleInput, MaxScheduleHistoryLimit)
	}
	return nil
}

// validateRetentionBounds 校验保留窗口与条数上限，取值域与原版 Config 的校验一致。
func validateRetentionBounds(bounds DeliveryRetentionBounds) error {
	if bounds.Days < MinScheduleHistoryDays || bounds.Days > MaxScheduleHistoryDays {
		return fmt.Errorf("%w: 投递历史保留天数必须为 %d 到 %d", ErrScheduleInput, MinScheduleHistoryDays, MaxScheduleHistoryDays)
	}
	if bounds.Records < MinScheduleHistoryRecords || bounds.Records > MaxScheduleHistoryRecords {
		return fmt.Errorf("%w: 投递历史保留条数必须为 %d 到 %d", ErrScheduleInput, MinScheduleHistoryRecords, MaxScheduleHistoryRecords)
	}
	return nil
}

// AppendScheduleDelivery 按原版 appendDelivery 语义准备一次投递落盘所需的最近回执与历史：
// 追加本次回执并带上任务当前提示词快照，按保留窗口与条数上限从最早记录开始裁剪；
// 有记录被裁掉时同时置位历史失效与裁剪标志。调用方在任务写入成功后发布返回值。
func AppendScheduleDelivery(task ScheduleTask, receipt ScheduleDeliveryReceipt, bounds DeliveryRetentionBounds) (ScheduleDeliveryReceipt, ScheduleDeliveryHistory, error) {
	if err := validateRetentionBounds(bounds); err != nil {
		return ScheduleDeliveryReceipt{}, ScheduleDeliveryHistory{}, err
	}
	deliveredAt, ok := parseScheduleInstant(receipt.DeliveredAt)
	if !ok {
		return ScheduleDeliveryReceipt{}, ScheduleDeliveryHistory{}, fmt.Errorf("%w: deliveredAt 必须是规范四位年 UTC 时刻", ErrScheduleInput)
	}
	history := task.DeliveryHistory
	prompt := task.Record.Prompt
	appended := make([]ScheduleDeliveryRecord, 0, len(history.Records)+1)
	appended = append(appended, history.Records...)
	appended = append(appended, ScheduleDeliveryRecord{ScheduleDeliveryReceipt: receipt, Prompt: &prompt})

	floor := deliveredAt.Add(-time.Duration(bounds.Days) * scheduleHistoryDay)
	retained := make([]ScheduleDeliveryRecord, 0, len(appended))
	for _, rec := range appended {
		at, ok := parseScheduleInstant(rec.DeliveredAt)
		// 无法解析的投递时间在数值比较中为假，与原版一样不进入保留结果。
		if !ok || at.Before(floor) {
			continue
		}
		retained = append(retained, rec)
	}
	if len(retained) > bounds.Records {
		retained = retained[len(retained)-bounds.Records:]
	}
	pruned := len(retained) != len(appended)
	return receipt, ScheduleDeliveryHistory{
		Records:                   retained,
		EarlierRecordsUnavailable: history.EarlierRecordsUnavailable || pruned,
		EarlierRecordsPruned:      history.EarlierRecordsPruned || pruned,
	}, nil
}

// PageScheduleHistory 按原版 deliveryHistoryPage 语义读取一页：按追加顺序倒序，
// 游标为上一页最旧记录的消息标识且从本页排除，只在还有更早保存记录时给出下一页游标。
// 游标不是该任务已保存的消息标识时返回 ErrScheduleCursorNotFound，Limit 越界返回 ErrScheduleInput。
func PageScheduleHistory(task ScheduleTask, req ScheduleHistoryRequest, bounds DeliveryRetentionBounds) (ScheduleHistoryPage, error) {
	if err := validateScheduleHistoryLimit(req.Limit); err != nil {
		return ScheduleHistoryPage{}, err
	}
	if err := validateRetentionBounds(bounds); err != nil {
		return ScheduleHistoryPage{}, err
	}
	records := task.DeliveryHistory.Records
	end := len(records)
	if req.Before != "" {
		end = -1
		for i, rec := range records {
			if rec.MessageID == req.Before {
				end = i
				break
			}
		}
		if end < 0 {
			return ScheduleHistoryPage{}, fmt.Errorf("%w: 任务 %s 无消息 %s", ErrScheduleCursorNotFound, task.Record.ID, req.Before)
		}
	}
	start := end - req.Limit
	if start < 0 {
		start = 0
	}
	page := make([]ScheduleDeliveryRecord, 0, end-start)
	for i := end - 1; i >= start; i-- {
		page = append(page, cloneScheduleDeliveryRecord(records[i]))
	}
	out := ScheduleHistoryPage{
		ID:                        task.Record.ID,
		Records:                   page,
		EarlierRecordsUnavailable: task.DeliveryHistory.EarlierRecordsUnavailable,
		EarlierRecordsPruned:      task.DeliveryHistory.EarlierRecordsPruned,
		Retention:                 bounds,
	}
	// 本页最旧记录之后还有更早的保存记录时，用它的消息标识作为下一页游标。
	if len(page) > 0 && start > 0 {
		out.NextBefore = page[len(page)-1].MessageID
	}
	return out, nil
}

// cloneScheduleDeliveryRecord 复制一条投递记录，避免调用方改写返回值时影响任务内存值。
func cloneScheduleDeliveryRecord(rec ScheduleDeliveryRecord) ScheduleDeliveryRecord {
	out := rec
	if rec.Prompt != nil {
		snapshot := *rec.Prompt
		out.Prompt = &snapshot
	}
	return out
}

func (r *scheduleRepo) LinkImportedAutomation(ctx context.Context, importedID, taskID string) (ScheduleImportLink, error) {
	if importedID == "" || taskID == "" {
		return ScheduleImportLink{}, fmt.Errorf("%w: 导入草稿标识与任务标识都不能为空", ErrScheduleInput)
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return ScheduleImportLink{}, fmt.Errorf("开启定时任务事务: %w", err)
	}
	defer tx.Rollback()
	// 只衔接已有映射：草稿与任务都必须已存在，不新建草稿、不补执行目标、不激活草稿。
	var marker int
	if err := tx.QueryRowContext(ctx,
		`SELECT 1 FROM imported_automations WHERE id = ?`, importedID).Scan(&marker); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ScheduleImportLink{}, fmt.Errorf("%w: 导入草稿 %s", ErrNotFound, importedID)
		}
		return ScheduleImportLink{}, fmt.Errorf("查询导入草稿 %s: %w", importedID, err)
	}
	if err := tx.QueryRowContext(ctx,
		`SELECT 1 FROM schedule_tasks WHERE id = ?`, taskID).Scan(&marker); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ScheduleImportLink{}, fmt.Errorf("%w: 定时任务 %s", ErrNotFound, taskID)
		}
		return ScheduleImportLink{}, fmt.Errorf("查询定时任务 %s: %w", taskID, err)
	}
	link := ScheduleImportLink{ImportedID: importedID, TaskID: taskID, LinkedAt: time.Now().UnixMilli()}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO schedule_import_links (imported_id, task_id, linked_at) VALUES (?, ?, ?)
		 ON CONFLICT(imported_id) DO UPDATE SET task_id = excluded.task_id, linked_at = excluded.linked_at`,
		link.ImportedID, link.TaskID, link.LinkedAt); err != nil {
		return ScheduleImportLink{}, fmt.Errorf("写入导入草稿 %s 的映射: %w", importedID, err)
	}
	if err := tx.Commit(); err != nil {
		return ScheduleImportLink{}, fmt.Errorf("提交定时任务事务: %w", err)
	}
	return link, nil
}

func (r *scheduleRepo) ImportedAutomationLink(ctx context.Context, importedID string) (ScheduleImportLink, error) {
	var link ScheduleImportLink
	err := r.db.QueryRowContext(ctx,
		`SELECT imported_id, task_id, linked_at FROM schedule_import_links WHERE imported_id = ?`, importedID).
		Scan(&link.ImportedID, &link.TaskID, &link.LinkedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ScheduleImportLink{}, fmt.Errorf("%w: 导入草稿 %s 的定时任务映射", ErrNotFound, importedID)
	}
	if err != nil {
		return ScheduleImportLink{}, fmt.Errorf("查询导入草稿 %s 的映射: %w", importedID, err)
	}
	return link, nil
}
