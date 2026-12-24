// 模型侧定时任务工具：schedule_create、schedule_list、schedule_view 与 schedule_edit。
//
// 移植自 DeepSeek Harness（DSH）packages/schedule/tool-schedule/src/index.ts
//（MIT License, Copyright (c) 2026 DeepSeek）。
// 仅在宿主与预设显式开放时注册，不因通用工具注册而默认暴露给所有 Agent。
package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/ljx5346-pixel/L-Agent/internal/core"
)

// 定时任务内置工具名常量。
const (
	ToolScheduleCreate = "schedule_create"
	ToolScheduleList   = "schedule_list"
	ToolScheduleView   = "schedule_view"
	ToolScheduleEdit   = "schedule_edit"
)

// ScheduleManagementAuthorization 是开放 schedule_create 或 schedule_edit 时注入的系统提示约束。
const ScheduleManagementAuthorization = "Only create or modify scheduled tasks at the user's explicit request; " +
	"prior explicit user authorization for the running scheduled task remains valid."

const (
	scheduleMaxTitleLength     = 120
	scheduleMinEverySeconds    = 60
	scheduleDefaultListLimit   = 100
	scheduleMaxListLimit       = 500
	scheduleInternalErrorText  = "The schedule operation failed."
	scheduleSubagentErrorText  = "A delegated subagent cannot use scheduled tasks."
	scheduleCreateDescription  = "Create a scheduled task. At each occurrence of rrule, prompt is delivered to the target session as a scheduled message from the user. The result includes the task id and the next occurrence as scheduledAt in UTC and scheduledAtLocal in the zone of rrule. After downtime, only the latest missed occurrence is delivered. Delivery can repeat after a crash."
	scheduleListDescription    = "List scheduled tasks, including tasks created from other sessions. Active tasks come first, ordered by scheduledAt."
	scheduleViewDescription    = "View one scheduled task by id."
	scheduleEditDescription    = "Update, pause, resume, or delete one scheduled task by id. Deleting does not retract queued messages."
	scheduleTitleHelp          = "Task name of at most 120 characters in the user's language: action plus object. Omit timing, status, ids, and bracketed suffixes."
	scheduleRRuleHelp          = "Supported RFC 5545 subset: one DTSTART line, a newline, and one RRULE line. DTSTART ends in Z for UTC or carries TZID with an IANA time zone; a fixed offset such as UTC+5 is Etc/GMT-5, with the sign reversed. DTSTART must name an existing local time. A TZID rule keeps local clock time across daylight-saving changes; generated nonexistent local times are skipped, and repeated ones occur once, at the earlier instant. DTSTART may be in the past; delivery starts with the first occurrence after creation. A one-time delivery is RRULE:FREQ=DAILY;COUNT=1. No SECONDLY; BYSECOND takes one value. COUNT is at most 1000; use UNTIL for longer rules. MINUTELY and HOURLY accept no BY parts, so select clock times with DAILY or WEEKLY plus BYHOUR and BYMINUTE. BYMONTHDAY and ordinal BYDAY require MONTHLY or YEARLY; BYYEARDAY and BYWEEKNO require YEARLY. Ordinal BYDAY cannot combine with BYWEEKNO. Each FREQ period allows at most 10080 candidates before BYSETPOS, which accepts at most 31 values. UNTIL is a UTC instant ending in Z. Example: \"DTSTART;TZID=Asia/Singapore:20260901T080000\\nRRULE:FREQ=MONTHLY;BYDAY=MO,TU,WE,TH,FR;BYSETPOS=-1\""
)

var (
	scheduleCallerErrors = []string{"subagent_session", "internal_error"}
	scheduleCreateErrors = []string{"invalid_prompt", "invalid_rule", "invalid_time_zone", "not_future", "frequency_too_high", "subagent_session", "internal_error"}
	scheduleListErrors   = []string{"invalid_rule", "subagent_session", "internal_error"}
	scheduleEditErrors   = []string{"invalid_selector", "invalid_prompt", "invalid_rule", "invalid_time_zone", "not_future", "frequency_too_high", "subagent_session", "internal_error"}
)

var builtinScheduleToolSet = map[string]struct{}{
	ToolScheduleCreate: {},
	ToolScheduleList:   {},
	ToolScheduleView:   {},
	ToolScheduleEdit:   {},
}

// IsScheduleToolName 判断工具名是否属于定时任务内置工具集。
func IsScheduleToolName(name string) bool {
	_, ok := builtinScheduleToolSet[strings.ToLower(strings.TrimSpace(name))]
	return ok
}

// ScheduleContext 保存调用定时任务工具的 Agent 执行上下文，由宿主注入并用于鉴权与目标解析。
type ScheduleContext struct {
	SessionID       string
	DelegationDepth int
	CWD             string
	AgentPreset     string
}

type scheduleContextKey struct{}

// WithScheduleContext 将调用方会话上下文绑定到工具执行 ctx。
func WithScheduleContext(ctx context.Context, sc ScheduleContext) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, scheduleContextKey{}, ScheduleContext{
		SessionID:       strings.TrimSpace(sc.SessionID),
		DelegationDepth: sc.DelegationDepth,
		CWD:             strings.TrimSpace(sc.CWD),
		AgentPreset:     strings.TrimSpace(sc.AgentPreset),
	})
}

// ScheduleContextFrom 从工具执行 ctx 提取绑定的调用方会话上下文。
func ScheduleContextFrom(ctx context.Context) (ScheduleContext, bool) {
	if ctx == nil {
		return ScheduleContext{}, false
	}
	sc, ok := ctx.Value(scheduleContextKey{}).(ScheduleContext)
	if !ok {
		return ScheduleContext{}, false
	}
	return sc, sc.SessionID != "" || sc.DelegationDepth > 0
}

// ScheduleInputError 是定时任务后端返回给工具层的稳定输入错误，携带原版错误码。
type ScheduleInputError struct {
	Code    string
	Message string
}

func (e *ScheduleInputError) Error() string { return e.Message }

// ScheduleCreateSpec 描述新会话投递目标的可选创建参数。
type ScheduleCreateSpec struct {
	Cwd         string `json:"cwd,omitempty"`
	AgentPreset string `json:"agentPreset,omitempty"`
}

// ScheduleTargetInfo 是任务视图与请求共用的投递目标结构。
type ScheduleTargetInfo struct {
	Kind      string              `json:"kind"`
	SessionID string              `json:"sessionId,omitempty"`
	Create    *ScheduleCreateSpec `json:"create,omitempty"`
}

// ScheduleDeliverySummary 是面向模型的最近投递摘要（不含宿主内部 messageId 与 prompt）。
type ScheduleDeliverySummary struct {
	ScheduledAt     string `json:"scheduledAt"`
	DeliveredAt     string `json:"deliveredAt"`
	TargetSessionID string `json:"targetSessionId"`
}

// ScheduleModelTask 是返回给模型的权威定时任务视图，剥离宿主内部簿记字段。
type ScheduleModelTask struct {
	ID               string                   `json:"id"`
	Kind             string                   `json:"kind"`
	Title            string                   `json:"title"`
	Prompt           string                   `json:"prompt"`
	AfterSeconds     *int64                   `json:"afterSeconds,omitempty"`
	EverySeconds     *int64                   `json:"everySeconds,omitempty"`
	Time             string                   `json:"time,omitempty"`
	TimeZone         string                   `json:"timeZone,omitempty"`
	Weekdays         []int                    `json:"weekdays,omitempty"`
	Expression       string                   `json:"expression,omitempty"`
	RRule            string                   `json:"rrule,omitempty"`
	ScheduledAt      string                   `json:"scheduledAt"`
	ScheduledAtLocal string                   `json:"scheduledAtLocal"`
	Target           ScheduleTargetInfo       `json:"target"`
	Status           string                   `json:"status"`
	UpdatedAt        string                   `json:"updatedAt,omitempty"`
	LastDelivery     *ScheduleDeliverySummary `json:"lastDelivery,omitempty"`
}

// ScheduleCreateRequest 是 schedule_create 传给后端的参数。
type ScheduleCreateRequest struct {
	Title  string
	Prompt string
	RRule  string
	Target ScheduleTargetInfo
}

// ScheduleListRequest 是宿主级 schedule_list 传给后端的分页过滤参数。
type ScheduleListRequest struct {
	Active *bool
	Limit  *int
	Offset *int
}

// ScheduleListResponse 是 schedule_list 返回给模型的分页结果。
type ScheduleListResponse struct {
	Items  []ScheduleModelTask `json:"items"`
	Shown  int                 `json:"shown"`
	Total  int                 `json:"total"`
	Limit  int                 `json:"limit"`
	Offset int                 `json:"offset"`
}

// ScheduleViewResponse 是 schedule_view 的结果：命中时 Task 非空，未找到时 Code 为 schedule_not_found。
type ScheduleViewResponse struct {
	Task *ScheduleModelTask
	ID   string
	Code string
}

// ScheduleRevisionCheck 区分 expectedUpdatedAt 省略、JSON null 与字符串值。
type ScheduleRevisionCheck struct {
	Present bool
	Value   *string
}

// ScheduleEditPatch 是 schedule_edit update 动作的字段补丁。
type ScheduleEditPatch struct {
	Title  *string
	Prompt *string
	RRule  *string
	Target *ScheduleTargetInfo
	Active *bool
}

// ScheduleEditRequest 是 schedule_edit 传给后端的请求。
type ScheduleEditRequest struct {
	ID                string
	Action            string
	Patch             *ScheduleEditPatch
	ExpectedUpdatedAt ScheduleRevisionCheck
}

// ScheduleEditResponse 是 schedule_edit 的结果。
type ScheduleEditResponse struct {
	Task    *ScheduleModelTask
	ID      string
	Deleted bool
	Code    string
}

// ScheduleBackend 抽象定时任务工具所需的宿主能力，由 daemon 装配实现。
type ScheduleBackend interface {
	NewSessionIntervalSeconds() int
	CreateTask(ctx context.Context, req ScheduleCreateRequest, actorSessionID string) (ScheduleModelTask, error)
	ListTasks(ctx context.Context, req ScheduleListRequest) (ScheduleListResponse, error)
	ViewTask(ctx context.Context, id string) (ScheduleViewResponse, error)
	EditTask(ctx context.Context, req ScheduleEditRequest, actorSessionID string) (ScheduleEditResponse, error)
}

type scheduleToolError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func scheduleErrorJSON(code, message string) string {
	data, _ := json.Marshal(scheduleToolError{Code: code, Message: message})
	return string(data)
}

func scheduleValueJSON(v any) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return scheduleErrorJSON("internal_error", scheduleInternalErrorText), nil
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}

func scheduleTargetHelp(intervalSeconds int) string {
	spacing := ""
	if intervalSeconds > scheduleMinEverySeconds {
		if intervalSeconds%60 == 0 {
			spacing = fmt.Sprintf(", at most once every %d minutes", intervalSeconds/60)
		} else {
			spacing = fmt.Sprintf(", at most once every %d seconds", intervalSeconds)
		}
	}
	return "this_session delivers to this session; " +
		"new_once delivers to the same new session every time, opened at the first delivery; " +
		"new opens a different new session for every delivery" + spacing + ". " +
		"New sessions use this session's working directory and preset. " +
		"With this_session or new_once, a delivery waits until the previous one finishes, and only the latest occurrence that passed meanwhile is delivered. " +
		"Use this_session for reminders and for follow-ups to this conversation; use new_once or new for independent work, such as a recurring report, and whenever the user asks for a new conversation."
}

func scheduleTools(ts *toolset) []core.Tool {
	targetDesc := scheduleTargetHelp(ts.opts.Schedule.NewSessionIntervalSeconds())
	return []core.Tool{
		&scheduleCreateTool{ts: ts, targetDesc: targetDesc},
		&scheduleListTool{ts: ts},
		&scheduleViewTool{ts: ts},
		&scheduleEditTool{ts: ts},
	}
}

func (t *toolset) scheduleCaller(ctx context.Context) (ScheduleContext, bool) {
	if sc, ok := ScheduleContextFrom(ctx); ok {
		return sc, true
	}
	sid := strings.TrimSpace(t.opts.SessionID)
	if sid == "" {
		return ScheduleContext{}, false
	}
	return ScheduleContext{
		SessionID:       sid,
		DelegationDepth: boolToDepth(t.opts.SubagentMode),
		CWD:             t.cwd,
	}, true
}

func boolToDepth(subagent bool) int {
	if subagent {
		return 1
	}
	return 0
}

func runScheduleForCaller(
	ctx context.Context,
	ts *toolset,
	codes []string,
	op func(caller ScheduleContext) (any, error),
) (string, error) {
	if ts.opts.Schedule == nil {
		return scheduleErrorJSON("internal_error", scheduleInternalErrorText), nil
	}
	caller, ok := ts.scheduleCaller(ctx)
	if !ok || caller.SessionID == "" {
		return scheduleErrorJSON("internal_error", scheduleInternalErrorText), nil
	}
	if caller.DelegationDepth > 0 {
		return scheduleErrorJSON("subagent_session", scheduleSubagentErrorText), nil
	}
	val, err := op(caller)
	if err != nil {
		var inErr *ScheduleInputError
		if errors.As(err, &inErr) && slices.Contains(codes, inErr.Code) {
			return scheduleErrorJSON(inErr.Code, inErr.Message), nil
		}
		return scheduleErrorJSON("internal_error", scheduleInternalErrorText), nil
	}
	return scheduleValueJSON(val)
}

func resolveScheduleTarget(caller ScheduleContext, choice string) (ScheduleTargetInfo, error) {
	switch choice {
	case "this_session":
		return ScheduleTargetInfo{Kind: "session", SessionID: caller.SessionID}, nil
	case "new_once", "new":
		var create *ScheduleCreateSpec
		spec := ScheduleCreateSpec{
			Cwd:         strings.TrimSpace(caller.CWD),
			AgentPreset: strings.TrimSpace(caller.AgentPreset),
		}
		create = &spec
		return ScheduleTargetInfo{Kind: choice, Create: create}, nil
	default:
		return ScheduleTargetInfo{}, &ScheduleInputError{
			Code:    "invalid_rule",
			Message: fmt.Sprintf("target must be one of this_session, new_once, or new, got %q.", choice),
		}
	}
}

func decodeScheduleObject(raw json.RawMessage) (map[string]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return map[string]json.RawMessage{}, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return nil, err
	}
	return obj, nil
}

func decodeRequiredString(obj map[string]json.RawMessage, key string) (string, error) {
	raw, ok := obj[key]
	if !ok {
		return "", fmt.Errorf("missing required string parameter %q.", key)
	}
	var s string
	if err := json.Unmarshal(bytes.TrimSpace(raw), &s); err != nil {
		return "", fmt.Errorf("parameter %q must be a string.", key)
	}
	return s, nil
}

func decodeOptionalString(obj map[string]json.RawMessage, key string) (*string, bool, error) {
	raw, ok := obj[key]
	if !ok {
		return nil, false, nil
	}
	trimmed := bytes.TrimSpace(raw)
	if bytes.Equal(trimmed, []byte("null")) {
		return nil, false, nil
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err != nil {
		return nil, true, fmt.Errorf("parameter %q must be a string.", key)
	}
	return &s, true, nil
}

func decodeOptionalBool(obj map[string]json.RawMessage, key string) (*bool, bool, error) {
	raw, ok := obj[key]
	if !ok {
		return nil, false, nil
	}
	trimmed := bytes.TrimSpace(raw)
	if bytes.Equal(trimmed, []byte("null")) {
		return nil, false, nil
	}
	var b bool
	if err := json.Unmarshal(trimmed, &b); err != nil {
		return nil, true, fmt.Errorf("parameter %q must be a boolean.", key)
	}
	return &b, true, nil
}

func decodeOptionalInt(obj map[string]json.RawMessage, key string) (*int, error) {
	raw, ok := obj[key]
	if !ok {
		return nil, nil
	}
	trimmed := bytes.TrimSpace(raw)
	if bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	if bytes.ContainsAny(trimmed, ".eE") {
		return nil, fmt.Errorf("parameter %q must be an integer.", key)
	}
	var n int
	if err := json.Unmarshal(trimmed, &n); err != nil {
		return nil, fmt.Errorf("parameter %q must be an integer.", key)
	}
	return &n, nil
}

type scheduleCreateTool struct {
	ts         *toolset
	targetDesc string
}

func (t *scheduleCreateTool) Name() string        { return ToolScheduleCreate }
func (t *scheduleCreateTool) Description() string { return scheduleCreateDescription }
func (t *scheduleCreateTool) Parameters() json.RawMessage {
	schema := map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"required":             []string{"title", "prompt", "rrule", "target"},
		"properties": map[string]any{
			"title":  map[string]any{"type": "string", "description": scheduleTitleHelp},
			"prompt": map[string]any{"type": "string", "description": "Instruction delivered at each occurrence."},
			"rrule":  map[string]any{"type": "string", "description": scheduleRRuleHelp},
			"target": map[string]any{"type": "string", "enum": []string{"this_session", "new_once", "new"}, "description": t.targetDesc},
		},
	}
	data, _ := json.Marshal(schema)
	return data
}

func (t *scheduleCreateTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	return runScheduleForCaller(ctx, t.ts, scheduleCreateErrors, func(caller ScheduleContext) (any, error) {
		obj, err := decodeScheduleObject(raw)
		if err != nil {
			return nil, &ScheduleInputError{Code: "invalid_rule", Message: "arguments must be a JSON object."}
		}
		title, err := decodeRequiredString(obj, "title")
		if err != nil {
			return nil, &ScheduleInputError{Code: "invalid_prompt", Message: err.Error()}
		}
		prompt, err := decodeRequiredString(obj, "prompt")
		if err != nil {
			return nil, &ScheduleInputError{Code: "invalid_prompt", Message: err.Error()}
		}
		rrule, err := decodeRequiredString(obj, "rrule")
		if err != nil {
			return nil, &ScheduleInputError{Code: "invalid_rule", Message: err.Error()}
		}
		targetChoice, err := decodeRequiredString(obj, "target")
		if err != nil {
			return nil, &ScheduleInputError{Code: "invalid_rule", Message: err.Error()}
		}
		target, err := resolveScheduleTarget(caller, targetChoice)
		if err != nil {
			return nil, err
		}
		return t.ts.opts.Schedule.CreateTask(ctx, ScheduleCreateRequest{
			Title:  title,
			Prompt: prompt,
			RRule:  rrule,
			Target: target,
		}, caller.SessionID)
	})
}

type scheduleListTool struct {
	ts *toolset
}

func (t *scheduleListTool) Name() string        { return ToolScheduleList }
func (t *scheduleListTool) Description() string { return scheduleListDescription }
func (t *scheduleListTool) Parameters() json.RawMessage {
	schema := map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"properties": map[string]any{
			"active": map[string]any{"type": "boolean", "description": "true for active tasks only; false for paused and ended tasks only; omitted for all tasks."},
			"limit":  map[string]any{"type": "integer", "description": fmt.Sprintf("Page size from 1 to %d; defaults to %d.", scheduleMaxListLimit, scheduleDefaultListLimit)},
			"offset": map[string]any{"type": "integer", "description": "Number of tasks to skip; defaults to 0."},
		},
	}
	data, _ := json.Marshal(schema)
	return data
}

func (t *scheduleListTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	return runScheduleForCaller(ctx, t.ts, scheduleListErrors, func(ScheduleContext) (any, error) {
		obj, err := decodeScheduleObject(raw)
		if err != nil {
			return nil, &ScheduleInputError{Code: "invalid_rule", Message: "arguments must be a JSON object."}
		}
		active, _, err := decodeOptionalBool(obj, "active")
		if err != nil {
			return nil, &ScheduleInputError{Code: "invalid_rule", Message: err.Error()}
		}
		limit, err := decodeOptionalInt(obj, "limit")
		if err != nil {
			return nil, &ScheduleInputError{Code: "invalid_rule", Message: err.Error()}
		}
		offset, err := decodeOptionalInt(obj, "offset")
		if err != nil {
			return nil, &ScheduleInputError{Code: "invalid_rule", Message: err.Error()}
		}
		return t.ts.opts.Schedule.ListTasks(ctx, ScheduleListRequest{
			Active: active,
			Limit:  limit,
			Offset: offset,
		})
	})
}

type scheduleViewTool struct {
	ts *toolset
}

func (t *scheduleViewTool) Name() string        { return ToolScheduleView }
func (t *scheduleViewTool) Description() string { return scheduleViewDescription }
func (t *scheduleViewTool) Parameters() json.RawMessage {
	schema := map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"required":             []string{"id"},
		"properties": map[string]any{
			"id": map[string]any{"type": "string", "description": "Task id."},
		},
	}
	data, _ := json.Marshal(schema)
	return data
}

func (t *scheduleViewTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	return runScheduleForCaller(ctx, t.ts, scheduleCallerErrors, func(ScheduleContext) (any, error) {
		obj, err := decodeScheduleObject(raw)
		if err != nil {
			return nil, &ScheduleInputError{Code: "internal_error", Message: scheduleInternalErrorText}
		}
		id, err := decodeRequiredString(obj, "id")
		if err != nil {
			return nil, &ScheduleInputError{Code: "internal_error", Message: scheduleInternalErrorText}
		}
		res, err := t.ts.opts.Schedule.ViewTask(ctx, id)
		if err != nil {
			return nil, err
		}
		if res.Task != nil {
			return res.Task, nil
		}
		return map[string]string{
			"id":   res.ID,
			"code": res.Code,
		}, nil
	})
}

type scheduleEditTool struct {
	ts *toolset
}

func (t *scheduleEditTool) Name() string        { return ToolScheduleEdit }
func (t *scheduleEditTool) Description() string { return scheduleEditDescription }
func (t *scheduleEditTool) Parameters() json.RawMessage {
	schema := map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"required":             []string{"id", "action"},
		"properties": map[string]any{
			"id":                map[string]any{"type": "string", "description": "Task id."},
			"action":            map[string]any{"type": "string", "enum": []string{"update", "delete"}, "description": "update applies the provided fields, at least one; delete removes the task."},
			"title":             map[string]any{"type": "string", "description": scheduleTitleHelp},
			"prompt":            map[string]any{"type": "string", "description": "New instruction delivered at each occurrence."},
			"rrule":             map[string]any{"type": "string", "description": "New recurrence in the schedule_create rrule format."},
			"target":            map[string]any{"type": "string", "enum": []string{"this_session", "new_once", "new"}, "description": "Omit to retain the destination and its creation settings. Providing target replaces them; new_once reserves a different Session. New targets capture this Session's working directory and preset. Choices are the same as schedule_create."},
			"active":            map[string]any{"type": "boolean", "description": "false pauses the task; true resumes only if its timing has a future occurrence. Otherwise provide a new rrule."},
			"expectedUpdatedAt": map[string]any{"type": "string", "description": "updatedAt from the latest result that returned this task; if the task changed after that result, the result is schedule_conflict and nothing changes."},
		},
	}
	data, _ := json.Marshal(schema)
	return data
}

func (t *scheduleEditTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	return runScheduleForCaller(ctx, t.ts, scheduleEditErrors, func(caller ScheduleContext) (any, error) {
		obj, err := decodeScheduleObject(raw)
		if err != nil {
			return nil, &ScheduleInputError{Code: "invalid_selector", Message: "arguments must be a JSON object."}
		}
		id, err := decodeRequiredString(obj, "id")
		if err != nil {
			return nil, &ScheduleInputError{Code: "invalid_selector", Message: err.Error()}
		}
		action, err := decodeRequiredString(obj, "action")
		if err != nil {
			return nil, &ScheduleInputError{Code: "invalid_selector", Message: err.Error()}
		}
		if action != "update" && action != "delete" {
			return nil, &ScheduleInputError{Code: "invalid_selector", Message: "action must be update or delete."}
		}

		var expected ScheduleRevisionCheck
		if expRaw, hasExp := obj["expectedUpdatedAt"]; hasExp {
			trimmed := bytes.TrimSpace(expRaw)
			expected.Present = true
			if bytes.Equal(trimmed, []byte("null")) {
				expected.Value = nil
			} else {
				var s string
				if err := json.Unmarshal(trimmed, &s); err != nil {
					return nil, &ScheduleInputError{Code: "invalid_selector", Message: "parameter \"expectedUpdatedAt\" must be a string."}
				}
				expected.Value = &s
			}
		}

		title, hasTitle, err := decodeOptionalString(obj, "title")
		if err != nil {
			return nil, &ScheduleInputError{Code: "invalid_prompt", Message: err.Error()}
		}
		prompt, hasPrompt, err := decodeOptionalString(obj, "prompt")
		if err != nil {
			return nil, &ScheduleInputError{Code: "invalid_prompt", Message: err.Error()}
		}
		rrule, hasRRule, err := decodeOptionalString(obj, "rrule")
		if err != nil {
			return nil, &ScheduleInputError{Code: "invalid_rule", Message: err.Error()}
		}
		targetChoice, hasTarget, err := decodeOptionalString(obj, "target")
		if err != nil {
			return nil, &ScheduleInputError{Code: "invalid_rule", Message: err.Error()}
		}
		active, hasActive, err := decodeOptionalBool(obj, "active")
		if err != nil {
			return nil, &ScheduleInputError{Code: "invalid_rule", Message: err.Error()}
		}

		var req ScheduleEditRequest
		if action == "delete" {
			if hasTitle || hasPrompt || hasRRule || hasTarget || hasActive {
				return nil, &ScheduleInputError{
					Code:    "invalid_selector",
					Message: "delete accepts only id, action, and expectedUpdatedAt.",
				}
			}
			req = ScheduleEditRequest{
				ID:                id,
				Action:            "delete",
				ExpectedUpdatedAt: expected,
			}
		} else {
			if title == nil && prompt == nil && rrule == nil && targetChoice == nil && active == nil {
				return nil, &ScheduleInputError{
					Code:    "invalid_selector",
					Message: "update requires at least one of title, prompt, rrule, target, or active.",
				}
			}
			patch := &ScheduleEditPatch{
				Title:  title,
				Prompt: prompt,
				RRule:  rrule,
				Active: active,
			}
			if targetChoice != nil {
				target, err := resolveScheduleTarget(caller, *targetChoice)
				if err != nil {
					return nil, err
				}
				patch.Target = &target
			}
			req = ScheduleEditRequest{
				ID:                id,
				Action:            "update",
				Patch:             patch,
				ExpectedUpdatedAt: expected,
			}
		}

		res, err := t.ts.opts.Schedule.EditTask(ctx, req, caller.SessionID)
		if err != nil {
			return nil, err
		}
		if res.Task != nil {
			return res.Task, nil
		}
		if res.Deleted {
			return map[string]any{
				"id":      res.ID,
				"deleted": true,
			}, nil
		}
		return map[string]string{
			"id":   res.ID,
			"code": res.Code,
		}, nil
	})
}
