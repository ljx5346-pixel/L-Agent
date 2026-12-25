package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// dispatch 原生工具的 action 取值；保留原 submit/status/cancel，新增 catalog/get/list/wait。
// 补充消息动作由 S06 接入。
const (
	DispatchActionCatalog = "catalog"
	DispatchActionSubmit  = "submit"
	DispatchActionGet     = "get"
	DispatchActionStatus  = "status"
	DispatchActionList    = "list"
	DispatchActionWait    = "wait"
	DispatchActionCancel  = "cancel"
	DispatchActionAnswer  = "answer"
)

// DispatchSubmitRequest 是 dispatch 工具 submit 动作的入参；
// 工作区与发起会话通过工具上下文传入并由服务端强制核对。
type DispatchSubmitRequest struct {
	// Executor 是执行器模板名，取 self、claude、agy、agy-wsl、codex、kimi 或自定义模板；空串按 self 处理。
	Executor string
	Tier     string
	// ModelSource、ModelID 与 Reasoning 显式指定 self 模型坐标，与 Tier 二选一。
	ModelSource string
	ModelID     string
	Reasoning   string
	// Coord 是整段执行坐标（如 `--model xxx`），按空白切分后并入命令行。
	Coord   string
	ListID  string
	SliceID string
	// Project 可选；若显式传入必须与当前绑定工作区一致，跨工作区将被服务端拒绝。
	Project string
	// Prompt 与 PromptFile 二选一。
	Prompt     string
	PromptFile string
	Title      string
	// Scratchpad 留空时由后端按工作区与运行标识隔离补齐。
	Scratchpad string
	TimeoutSec int
	// RequestID 是重试受理用的幂等键，省略时每次新建运行。
	RequestID string
	// ResultMode 取 text（默认）、dev-pro 或 json_schema。
	ResultMode string
	// ResultSchema 是 json_schema 模式下的自定义 JSON Schema。
	ResultSchema json.RawMessage
	// Metadata 是可选业务元数据对象；禁止包含服务端受保护字段。
	Metadata json.RawMessage
}

// DispatchStatus 是一条下发运行的摘要，供工具把结果回给发起会话。
type DispatchStatus struct {
	RunID        string
	Title        string
	Executor     string
	Tier         string
	SessionID    string
	ListID       string
	SliceID      string
	RequestID    string
	Seq          int64
	Reused       bool
	Status       string
	ResultStatus string
	ExitCode     int
	FilesChanged int
	LogPath      string
	ResultPath   string
	ErrorMessage string
	ElapsedSec   float64
	// Final 表示该运行已进入终态，可据 ResultStatus 或 ResultJSON 判定交付结果。
	Final bool
	// ResultJSON 是结果文件原文，未产出结果时为空。
	ResultJSON string
	// Health 是 wait/status 内置活性探测给出的诊断信息，与 task_wait/task_get 的
	// TaskHealth 对齐；未探测或任务非活跃时为 nil。
	Health *DispatchHealth
}

// DispatchQuestion 描述一条挂起中的 ask_user 提问。
type DispatchQuestion struct {
	RequestID string
	Question  string
	Options   []string
}

// DispatchHealth 是一条活动任务的实时活性诊断，字段与 api.TaskHealth 对齐。
type DispatchHealth struct {
	State          string
	Phase          string
	IdleSec        int
	LastLogSnippet string
	Detail         string
	// Question 在 Phase 为 waiting_question 时携带挂起提问原文、选项与 requestId，
	// 可直接用 dispatch(action="answer") 或 task_answer 回答，无需打开桌面端提问卡片。
	Question *DispatchQuestion
}

// DispatchExecutorInfo 描述一个可下发的执行器目录条目。
type DispatchExecutorInfo struct {
	Name           string
	Kind           string
	Command        string
	PromptMode     string
	LogFormat      string
	ResultMode     string
	RequireSchema  bool
	WSL            bool
	IdleTimeoutSec int
}

// DispatchTierInfo 描述一个内置模型档位。
type DispatchTierInfo struct {
	Name          string
	Endpoint      string
	Channel       string
	Model         string
	Reasoning     string
	ContextWindow int
}

// DispatchProviderModels 描述某渠道的可用模型与健康账号数。
type DispatchProviderModels struct {
	Provider        string
	DisplayName     string
	HealthyAccounts int
	Models          []string
}

// DispatchOfficialModels 描述某官方端点的可用模型。
type DispatchOfficialModels struct {
	EndpointID string
	Name       string
	Models     []string
}

// DispatchCatalog 是 catalog 动作返回的执行器与模型能力目录。
type DispatchCatalog struct {
	DefaultExecutor   string
	DefaultTier       string
	DefaultTimeoutSec int
	MaxConcurrent     int
	ResultModes       []string
	Executors         []DispatchExecutorInfo
	Tiers             []DispatchTierInfo
	AggregateModels   []string
	ProviderModels    []DispatchProviderModels
	OfficialModels    []DispatchOfficialModels
}

// DispatchListRequest 是 list 动作的过滤与分页参数。
type DispatchListRequest struct {
	Status    string
	RequestID string
	Offset    int
	Limit     int
}

// DispatchListResult 是 list 动作的分页结果。
type DispatchListResult struct {
	Items  []DispatchStatus
	Total  int
	Offset int
	Limit  int
}

// DispatchWaitRequest 是 wait 动作的入参，支持单条、批量、any/all 及限时返回。
type DispatchWaitRequest struct {
	RunID         string
	RunIDs        []string
	Mode          string
	TimeoutSec    int
	IncludeResult *bool
}

// DispatchWaitResult 是 wait 动作的结果，区分已完成和未完成集合。
type DispatchWaitResult struct {
	Mode      string
	Completed []DispatchStatus
	Pending   []DispatchStatus
	TimedOut  bool
}

// DispatchBackend 是 dispatch 工具依赖的后端下发能力。
// 由调用方注入实现，避免 tools 反向 import daemon；未注入或非交互会话时不注册该工具。
type DispatchBackend interface {
	// CatalogDispatch 返回可用的执行器目录、档位与模型选项。
	CatalogDispatch(ctx context.Context) (DispatchCatalog, error)
	// SubmitDispatch 提交一次下发并立即返回受理后的摘要。
	SubmitDispatch(ctx context.Context, req DispatchSubmitRequest) (DispatchStatus, error)
	// GetDispatch 按 runId 获取绑定范围内的任务详情。
	GetDispatch(ctx context.Context, runID string, includeResult bool) (DispatchStatus, error)
	// ListDispatches 列出绑定范围内的任务分页列表。
	ListDispatches(ctx context.Context, req DispatchListRequest) (DispatchListResult, error)
	// WaitDispatches 等待单条或多条任务进入终态，支持 any、all 及限时返回。
	WaitDispatches(ctx context.Context, req DispatchWaitRequest) (DispatchWaitResult, error)
	// QueryDispatch 保留旧 status 动作：查询或阻塞等待一条下发进入终态。
	QueryDispatch(ctx context.Context, runID string, wait bool) (DispatchStatus, error)
	// CancelDispatch 取消绑定范围内的一条活动下发并返回其当前摘要。
	CancelDispatch(ctx context.Context, runID string) (DispatchStatus, error)
	// AnswerDispatch 按 requestId 直接回答一条运行中 self 任务挂起的 ask_user 提问；
	// 与 task_message 不同，这是 ask_user 真正等待的应答通道，能唤醒 waiting_question 状态的任务。
	AnswerDispatch(ctx context.Context, runID, requestID, answer string) (DispatchStatus, error)
}

// dispatchTool 是统一任务下发的原生工具，仅对交互主会话开放，执行器和子会话不得递归分发。
type dispatchTool struct{ ts *toolset }

func (t *dispatchTool) Name() string { return ToolDispatch }

func (t *dispatchTool) Description() string {
	return "向统一执行器框架下发与回收任务（自动绑定当前工作区与发起会话）：" +
		"catalog 查看可用执行器与模型目录；submit 提交普通或切片任务（默认 text 结果模式，支持 dev-pro / json_schema 与 request_id 幂等键）；" +
		"get 按 run_id 查询详情；list 列出本会话任务；wait 按 all 或 any 挂起等待单条或多条任务（支持限时，不轮询模型、不占执行名额）；" +
		"status 兼容单条查询/等待；cancel 取消活动任务；answer 按 request_id 直接回答运行中 self 任务挂起的 ask_user 提问" +
		"（request_id 从 get/status/wait 返回摘要的 health.question 中获取，与 task_message 不同，它才是 ask_user 真正等待的应答通道）。"
}

func (t *dispatchTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "properties": {
    "action": {
      "type": "string",
      "enum": ["catalog", "submit", "get", "status", "list", "wait", "cancel", "answer"],
      "description": "要执行的动作"
    },
    "executor": { "type": "string", "description": "submit：执行器名，取 self、claude、agy、agy-wsl、codex、kimi 或自定义模板名，省略按 self 处理" },
    "tier": { "type": "string", "description": "submit：self 执行器档位，与 model_source/model_id 二选一，省略取配置默认档位" },
    "model_source": { "type": "string", "enum": ["aggregate", "provider", "official"], "description": "submit：self 显式模型来源，须与 model_id 同时提供" },
    "model_id": { "type": "string", "description": "submit：self 显式模型标识（如 aggregate/deepseek-v4-1-flash），或外部执行器默认模型名" },
    "reasoning": { "type": "string", "enum": ["low", "medium", "high", "max"], "description": "submit：推理强度" },
    "coord": { "type": "string", "description": "submit：外部执行器整段执行坐标，如 --model xxx；按空白切分后并入命令行" },
    "project": { "type": "string", "description": "submit：可选项目根路径；若提供必须与当前会话工作区一致" },
    "prompt": { "type": "string", "description": "submit：任务提示词正文，与 prompt_file 二选一" },
    "prompt_file": { "type": "string", "description": "submit：任务提示词文件路径（相对当前工作区或绝对路径），与 prompt 二选一" },
    "title": { "type": "string", "description": "submit：任务标题，省略按切片描述或提示词首行生成" },
    "list": { "type": "string", "description": "submit：可选切片清单编号（如 T013），须与 slice 同时提供或同时省略" },
    "slice": { "type": "string", "description": "submit：可选切片编号（如 S05），须与 list 同时提供或同时省略" },
    "request_id": { "type": "string", "description": "submit 的幂等键、list 的请求键过滤条件，或 answer 待回答的提问 requestId（取自 health.question.requestId）" },
    "result_mode": { "type": "string", "enum": ["text", "dev-pro", "json_schema"], "description": "submit：结果模式，默认 text；dev-pro 要求六字段 JSON，json_schema 配合 result_schema 使用" },
    "result_schema": { "type": "object", "description": "submit：result_mode 为 json_schema 时的自定义 JSON Schema" },
    "metadata": { "type": "object", "description": "submit：可选业务元数据对象" },
    "timeout": { "type": "integer", "description": "submit 为空闲超时秒数；wait/status 为等待限时秒数（0 表示不设额外等待限时）" },
    "scratchpad": { "type": "string", "description": "submit：日志与结果落盘目录，省略按工作区与运行标识自动隔离" },
    "run_id": { "type": "string", "description": "get、status、wait、cancel 指定的单条任务运行标识" },
    "answer": { "type": "string", "description": "answer：回填给 ask_user 的回答正文；提问带 options 时建议原样填入其中一项" },
    "run_ids": { "type": "array", "items": { "type": "string" }, "description": "wait 指定的批量任务运行标识集合" },
    "mode": { "type": "string", "enum": ["all", "any"], "description": "wait 等待模式：all 等待全部完成（默认），any 等待任意一条完成后即返回已完成和未完成集合" },
    "wait": { "type": "boolean", "description": "status 兼容参数：为 true 时阻塞等待单条任务进入终态" },
    "include_result": { "type": "boolean", "description": "get 与 wait 是否附带结果原文，默认 true" },
    "status": { "type": "string", "enum": ["queued", "running", "done", "failed", "timeout", "cancelled"], "description": "list 按状态过滤" },
    "offset": { "type": "integer", "description": "list 分页偏移" },
    "limit": { "type": "integer", "description": "list 分页条数上限" }
  },
  "required": ["action"]
}`)
}

// dispatchArgs 是 dispatch 工具的参数结构。
type dispatchArgs struct {
	Action        string          `json:"action"`
	Executor      string          `json:"executor"`
	Tier          string          `json:"tier"`
	ModelSource   string          `json:"model_source"`
	ModelID       string          `json:"model_id"`
	Reasoning     string          `json:"reasoning"`
	Coord         string          `json:"coord"`
	Project       string          `json:"project"`
	Prompt        string          `json:"prompt"`
	PromptFile    string          `json:"prompt_file"`
	Title         string          `json:"title"`
	ListID        string          `json:"list"`
	SliceID       string          `json:"slice"`
	RequestID     string          `json:"request_id"`
	ResultMode    string          `json:"result_mode"`
	ResultSchema  json.RawMessage `json:"result_schema"`
	Metadata      json.RawMessage `json:"metadata"`
	TimeoutSec    int             `json:"timeout"`
	Scratchpad    string          `json:"scratchpad"`
	RunID         string          `json:"run_id"`
	RunIDs        []string        `json:"run_ids"`
	Mode          string          `json:"mode"`
	Wait          bool            `json:"wait"`
	IncludeResult *bool           `json:"include_result"`
	Status        string          `json:"status"`
	Offset        int             `json:"offset"`
	Limit         int             `json:"limit"`
	Answer        string          `json:"answer"`
}

func (t *dispatchTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	var args dispatchArgs
	if err := decodeArgs(raw, &args); err != nil {
		return "", err
	}
	backend := t.ts.opts.Dispatch
	if backend == nil {
		return "", fmt.Errorf("当前会话未接入下发后端")
	}

	// 通过工具上下文传递绑定的工作区与发起会话，由服务端核对归属。
	callCtx := WithDispatchContext(ctx, DispatchContext{
		WorkspacePath: t.ts.cwd,
		SessionID:     strings.TrimSpace(t.ts.opts.SessionID),
	})

	switch strings.ToLower(strings.TrimSpace(args.Action)) {
	case DispatchActionCatalog:
		return runDispatchCatalog(callCtx, backend)
	case DispatchActionSubmit:
		return runDispatchSubmit(callCtx, backend, t.ts, args)
	case DispatchActionGet:
		return runDispatchGet(callCtx, backend, args)
	case DispatchActionStatus:
		return runDispatchStatus(callCtx, backend, args)
	case DispatchActionList:
		return runDispatchList(callCtx, backend, args)
	case DispatchActionWait:
		return runDispatchWait(callCtx, backend, args)
	case DispatchActionCancel:
		return runDispatchCancel(callCtx, backend, args)
	case DispatchActionAnswer:
		return runDispatchAnswer(callCtx, backend, args)
	default:
		return "", fmt.Errorf("action 只接受 catalog、submit、get、status、list、wait、cancel 或 answer，实际为 %q", args.Action)
	}
}

// runDispatchCatalog 返回当前可用的执行器目录、档位与模型选项。
func runDispatchCatalog(ctx context.Context, backend DispatchBackend) (string, error) {
	cat, err := backend.CatalogDispatch(ctx)
	if err != nil {
		return "", fmt.Errorf("查询执行器目录失败: %w", err)
	}
	return formatDispatchCatalog(cat), nil
}

// runDispatchSubmit 校验 submit 动作的参数后提交下发；不再填默认共享 adhoc 编号。
func runDispatchSubmit(ctx context.Context, backend DispatchBackend, ts *toolset, args dispatchArgs) (string, error) {
	hasPrompt := strings.TrimSpace(args.Prompt) != ""
	hasFile := strings.TrimSpace(args.PromptFile) != ""
	if !hasPrompt && !hasFile {
		return "", fmt.Errorf("参数 prompt 与 prompt_file 至少提供一个")
	}
	if hasPrompt && hasFile {
		return "", fmt.Errorf("参数 prompt 与 prompt_file 只能二选一")
	}

	project := strings.TrimSpace(args.Project)
	if project != "" {
		project = ts.resolve(project)
	} else {
		project = ts.cwd
	}

	req := DispatchSubmitRequest{
		Executor:     strings.TrimSpace(args.Executor),
		Tier:         strings.TrimSpace(args.Tier),
		ModelSource:  strings.TrimSpace(args.ModelSource),
		ModelID:      strings.TrimSpace(args.ModelID),
		Reasoning:    strings.TrimSpace(args.Reasoning),
		Coord:        strings.TrimSpace(args.Coord),
		ListID:       strings.TrimSpace(args.ListID),
		SliceID:      strings.TrimSpace(args.SliceID),
		Project:      project,
		Prompt:       args.Prompt,
		PromptFile:   strings.TrimSpace(args.PromptFile),
		Title:        strings.TrimSpace(args.Title),
		Scratchpad:   strings.TrimSpace(args.Scratchpad),
		TimeoutSec:   args.TimeoutSec,
		RequestID:    strings.TrimSpace(args.RequestID),
		ResultMode:   strings.TrimSpace(args.ResultMode),
		ResultSchema: args.ResultSchema,
		Metadata:     args.Metadata,
	}

	st, err := backend.SubmitDispatch(ctx, req)
	if err != nil {
		return "", fmt.Errorf("提交下发失败: %w", err)
	}
	head := "已提交下发"
	if st.Reused {
		head = "已复用既有下发"
	}
	return formatDispatchStatus(head, st), nil
}

// runDispatchGet 按 run_id 取回绑定范围内的任务详情。
func runDispatchGet(ctx context.Context, backend DispatchBackend, args dispatchArgs) (string, error) {
	if err := requireText("run_id", args.RunID); err != nil {
		return "", err
	}
	includeResult := true
	if args.IncludeResult != nil {
		includeResult = *args.IncludeResult
	}
	st, err := backend.GetDispatch(ctx, strings.TrimSpace(args.RunID), includeResult)
	if err != nil {
		return "", fmt.Errorf("获取任务失败: %w", err)
	}
	head := "任务进行中"
	if st.Final {
		head = "任务已结束"
	}
	return formatDispatchStatus(head, st), nil
}

// runDispatchStatus 保留原 status 动作：查询或阻塞等待一条下发，支持可选限时。
func runDispatchStatus(ctx context.Context, backend DispatchBackend, args dispatchArgs) (string, error) {
	if err := requireText("run_id", args.RunID); err != nil {
		return "", err
	}
	runID := strings.TrimSpace(args.RunID)
	if args.Wait && args.TimeoutSec > 0 {
		res, err := backend.WaitDispatches(ctx, DispatchWaitRequest{
			RunID:         runID,
			Mode:          "all",
			TimeoutSec:    args.TimeoutSec,
			IncludeResult: args.IncludeResult,
		})
		if err != nil {
			return "", fmt.Errorf("等待下发失败: %w", err)
		}
		return formatDispatchWait(res), nil
	}
	st, err := backend.QueryDispatch(ctx, runID, args.Wait)
	if err != nil {
		return "", fmt.Errorf("查询下发失败: %w", err)
	}
	head := "下发仍在运行"
	if st.Final {
		head = "下发已结束"
	}
	return formatDispatchStatus(head, st), nil
}

// runDispatchList 列出绑定范围内的任务分页结果。
func runDispatchList(ctx context.Context, backend DispatchBackend, args dispatchArgs) (string, error) {
	res, err := backend.ListDispatches(ctx, DispatchListRequest{
		Status:    strings.TrimSpace(args.Status),
		RequestID: strings.TrimSpace(args.RequestID),
		Offset:    args.Offset,
		Limit:     args.Limit,
	})
	if err != nil {
		return "", fmt.Errorf("列出任务失败: %w", err)
	}
	return formatDispatchList(res), nil
}

// runDispatchWait 挂起等待单条或多条任务，支持 any/all 及限时，分别返回已完成与未完成集合。
func runDispatchWait(ctx context.Context, backend DispatchBackend, args dispatchArgs) (string, error) {
	if strings.TrimSpace(args.RunID) == "" && len(args.RunIDs) == 0 {
		return "", fmt.Errorf("参数 run_id 与 run_ids 至少提供一个")
	}
	res, err := backend.WaitDispatches(ctx, DispatchWaitRequest{
		RunID:         strings.TrimSpace(args.RunID),
		RunIDs:        args.RunIDs,
		Mode:          strings.TrimSpace(args.Mode),
		TimeoutSec:    args.TimeoutSec,
		IncludeResult: args.IncludeResult,
	})
	if err != nil {
		return "", fmt.Errorf("等待任务失败: %w", err)
	}
	return formatDispatchWait(res), nil
}

// runDispatchCancel 取消一条绑定范围内的活动任务。
func runDispatchCancel(ctx context.Context, backend DispatchBackend, args dispatchArgs) (string, error) {
	if err := requireText("run_id", args.RunID); err != nil {
		return "", err
	}
	st, err := backend.CancelDispatch(ctx, strings.TrimSpace(args.RunID))
	if err != nil {
		return "", fmt.Errorf("取消下发失败: %w", err)
	}
	return formatDispatchStatus("已请求取消下发", st), nil
}

// runDispatchAnswer 按 request_id 直接回答一条运行中 self 任务挂起的 ask_user 提问。
func runDispatchAnswer(ctx context.Context, backend DispatchBackend, args dispatchArgs) (string, error) {
	if err := requireText("run_id", args.RunID); err != nil {
		return "", err
	}
	if err := requireText("request_id", args.RequestID); err != nil {
		return "", err
	}
	if err := requireText("answer", args.Answer); err != nil {
		return "", err
	}
	st, err := backend.AnswerDispatch(ctx, strings.TrimSpace(args.RunID), strings.TrimSpace(args.RequestID), args.Answer)
	if err != nil {
		return "", fmt.Errorf("回答提问失败: %w", err)
	}
	return formatDispatchStatus("提问已回答", st), nil
}

// formatDispatchCatalog 格式化执行器、档位与模型目录。
func formatDispatchCatalog(cat DispatchCatalog) string {
	var b strings.Builder
	fmt.Fprintf(&b, "默认执行器=%s 默认档位=%s 默认超时=%ds 并发上限=%d 结果模式=%s\n",
		cat.DefaultExecutor, cat.DefaultTier, cat.DefaultTimeoutSec, cat.MaxConcurrent, strings.Join(cat.ResultModes, "/"))
	if len(cat.Executors) > 0 {
		b.WriteString("可用执行器：\n")
		for _, ex := range cat.Executors {
			fmt.Fprintf(&b, "- %s（类型=%s", ex.Name, ex.Kind)
			if ex.Command != "" {
				fmt.Fprintf(&b, " 命令=%s", ex.Command)
			}
			if ex.LogFormat != "" {
				fmt.Fprintf(&b, " 日志=%s", ex.LogFormat)
			}
			if ex.ResultMode != "" {
				fmt.Fprintf(&b, " 结果提取=%s", ex.ResultMode)
			}
			if ex.WSL {
				b.WriteString(" WSL=true")
			}
			if ex.IdleTimeoutSec > 0 {
				fmt.Fprintf(&b, " 空闲超时=%ds", ex.IdleTimeoutSec)
			}
			b.WriteString("）\n")
		}
	}
	if len(cat.Tiers) > 0 {
		b.WriteString("内置档位（self）：\n")
		for _, t := range cat.Tiers {
			fmt.Fprintf(&b, "- %s: %s/%s reasoning=%s ctx=%d\n", t.Name, t.Channel, t.Model, t.Reasoning, t.ContextWindow)
		}
	}
	if len(cat.AggregateModels) > 0 {
		fmt.Fprintf(&b, "聚合模型：%s\n", strings.Join(cat.AggregateModels, ", "))
	}
	for _, p := range cat.ProviderModels {
		if len(p.Models) == 0 {
			continue
		}
		fmt.Fprintf(&b, "渠道 %s（%s，健康账号=%d）：%s\n", p.Provider, p.DisplayName, p.HealthyAccounts, strings.Join(p.Models, ", "))
	}
	for _, ep := range cat.OfficialModels {
		if len(ep.Models) == 0 {
			continue
		}
		fmt.Fprintf(&b, "官方端点 %s（%s）：%s\n", ep.EndpointID, ep.Name, strings.Join(ep.Models, ", "))
	}
	return strings.TrimRight(b.String(), "\n")
}

// formatDispatchList 格式化任务分页列表。
func formatDispatchList(res DispatchListResult) string {
	var b strings.Builder
	fmt.Fprintf(&b, "任务列表：共 %d 条（offset=%d limit=%d 返回=%d）", res.Total, res.Offset, res.Limit, len(res.Items))
	for _, st := range res.Items {
		fmt.Fprintf(&b, "\n- run_id=%s 状态=%s 执行器=%s", st.RunID, st.Status, st.Executor)
		if st.Title != "" {
			fmt.Fprintf(&b, " 标题=%q", st.Title)
		}
		if st.RequestID != "" {
			fmt.Fprintf(&b, " request_id=%s", st.RequestID)
		}
		if st.ResultStatus != "" {
			fmt.Fprintf(&b, " 结果=%s", st.ResultStatus)
		}
		if st.ElapsedSec > 0 {
			fmt.Fprintf(&b, " 耗时=%.1fs", st.ElapsedSec)
		}
	}
	return b.String()
}

// formatDispatchWait 格式化等待回收结果，分别展示已完成与未完成集合。
func formatDispatchWait(res DispatchWaitResult) string {
	var b strings.Builder
	head := "等待完成"
	if res.TimedOut {
		head = "等待限时返回（仍有未完成任务）"
	}
	fmt.Fprintf(&b, "%s：mode=%s timed_out=%t 已完成=%d 未完成=%d",
		head, res.Mode, res.TimedOut, len(res.Completed), len(res.Pending))

	if len(res.Completed) > 0 {
		b.WriteString("\n\n【已完成】")
		for _, st := range res.Completed {
			b.WriteByte('\n')
			b.WriteString(formatDispatchStatus("- 已完成任务", st))
		}
	}
	if len(res.Pending) > 0 {
		b.WriteString("\n\n【未完成】")
		for _, st := range res.Pending {
			fmt.Fprintf(&b, "\n- run_id=%s 状态=%s", st.RunID, st.Status)
			if st.Executor != "" {
				fmt.Fprintf(&b, " 执行器=%s", st.Executor)
			}
			if st.Title != "" {
				fmt.Fprintf(&b, " 标题=%q", st.Title)
			}
			if st.SessionID != "" {
				fmt.Fprintf(&b, " 会话=%s", st.SessionID)
			}
			b.WriteString(formatDispatchHealth(st.Health))
		}
	}
	return b.String()
}

// formatDispatchStatus 把下发摘要压成模型可直接引用的文本，结果原文附在末尾。
func formatDispatchStatus(head string, st DispatchStatus) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s：run_id=%s 状态=%s", head, st.RunID, st.Status)
	if st.Executor != "" {
		fmt.Fprintf(&b, " 执行器=%s", st.Executor)
	}
	if st.Tier != "" {
		fmt.Fprintf(&b, " 档位=%s", st.Tier)
	}
	if st.Title != "" {
		fmt.Fprintf(&b, " 标题=%q", st.Title)
	}
	if st.SessionID != "" {
		fmt.Fprintf(&b, " 会话=%s", st.SessionID)
	}
	if st.RequestID != "" {
		fmt.Fprintf(&b, " request_id=%s", st.RequestID)
	}
	if st.Reused {
		b.WriteString(" reused=true")
	}
	if st.ResultStatus != "" {
		fmt.Fprintf(&b, " 结果=%s", st.ResultStatus)
	}
	if st.Final {
		fmt.Fprintf(&b, " 退出码=%d 改动文件=%d", st.ExitCode, st.FilesChanged)
	}
	if st.ElapsedSec > 0 {
		fmt.Fprintf(&b, " 耗时=%.1fs", st.ElapsedSec)
	}
	if st.LogPath != "" {
		fmt.Fprintf(&b, "\n日志：%s", st.LogPath)
	}
	if st.ResultPath != "" {
		fmt.Fprintf(&b, "\n结果文件：%s", st.ResultPath)
	}
	if st.ErrorMessage != "" {
		fmt.Fprintf(&b, "\n错误：%s", st.ErrorMessage)
	}
	if st.ResultJSON != "" {
		fmt.Fprintf(&b, "\n结果原文：\n%s", st.ResultJSON)
	}
	b.WriteString(formatDispatchHealth(st.Health))
	return b.String()
}

// formatDispatchHealth 把活性探测诊断（含挂起提问原文）追加到任务摘要文本里，
// 空探测或任务非活跃时返回空串。
func formatDispatchHealth(h *DispatchHealth) string {
	if h == nil {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\n活性诊断：state=%s", h.State)
	if h.Phase != "" {
		fmt.Fprintf(&b, " phase=%s", h.Phase)
	}
	if h.Detail != "" {
		fmt.Fprintf(&b, "\n%s", h.Detail)
	}
	if h.Question != nil {
		fmt.Fprintf(&b, "\n挂起提问（request_id=%s）：%s", h.Question.RequestID, h.Question.Question)
		if len(h.Question.Options) > 0 {
			fmt.Fprintf(&b, "\n候选答案：%s", strings.Join(h.Question.Options, " / "))
		}
		b.WriteString("\n可调用 dispatch(action=\"answer\", run_id=..., request_id=..., answer=...) 或 task_answer 直接回答。")
	}
	return b.String()
}
