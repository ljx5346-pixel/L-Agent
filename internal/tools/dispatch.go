package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
)

// plan 只保存清单选型，submit 才会创建运行。
const (
	DispatchActionPlan     = "plan"
	DispatchActionCatalog  = "catalog"
	DispatchActionSubmit   = "submit"
	DispatchActionGet      = "get"
	DispatchActionStatus   = "status"
	DispatchActionList     = "list"
	DispatchActionWait     = "wait"
	DispatchActionCancel   = "cancel"
	DispatchActionAnswer   = "answer"
	DispatchActionDecision = "decision"
	DispatchActionReview   = "review"
)

// DispatchSubmitRequest 是 dispatch 工具 submit 动作的入参；
// 工作区与发起会话通过工具上下文传入并由服务端强制核对。
// 自动委派只传任务事实、委派正文与追踪标识，用户指派在规划阶段处理。
type DispatchSubmitRequest struct {
	// TaskUID 是跨项目稳定任务标识，TaskKind 取 list 或 standalone，TaskID 是清单内任务编号；
	// ParentRunID 在返工、接力或重选时指向上一次运行。
	TaskUID     string
	TaskKind    string
	TaskID      string
	ParentRunID string
	// Facts 是任务客观特征的 JSON 对象原文，字段名与 api.TaskFacts 一致；
	// 不得夹带执行器、档位、模型或授权字段，服务端按选型策略统一裁决。
	Facts           json.RawMessage
	UserAssignment  *api.UserAssignment  `json:"userAssignment,omitempty"`
	AgentAssignment *api.AgentAssignment `json:"agentAssignment,omitempty"`

	// Delegation 是委派正文、技术栈、依赖与验收条件快照的 JSON 对象原文，
	// 字段名与 api.DelegationSnapshot 一致。
	Delegation json.RawMessage
	ListID     string
	SliceID    string
	// Project 省略时沿用发起会话工作区。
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
	// SelectionMode 取 auto、manual 或 legacy，表示该运行的选型来源。
	SelectionMode string
	// ModelFamily 与 ModelVersion 是服务端选中候选的模型族与版本。
	ModelFamily  string
	ModelVersion string
	// DecisionReason 是服务端给出该档位的理由，供发起会话核对实际模型。
	DecisionReason string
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

// DispatchDecisionCandidate 是决策快照中一个候选档位的评估结果摘要。
type DispatchDecisionCandidate struct {
	Executor        string
	TierName        string
	Provider        string
	ModelID         string
	Reasoning       string
	Version         string
	Eligible        bool
	ExcludedReasons []string
	FinalScore      *float64
	CostKnown       bool
	CostAmount      *float64
	Reason          string
}

// DispatchDecision 是一次运行的选型决策证据，对应服务端 selection.decision.get。
type DispatchDecision struct {
	RunID         string
	TaskUID       string
	TaskKind      string
	TaskID        string
	WorkspacePath string
	Status        string
	ResultStatus  string
	SelectionMode string
	// Frozen 为 false 表示该运行没有新选型快照，属于历史兼容记录。
	Frozen             bool
	PolicyVersion      int
	Selected           *DispatchDecisionCandidate
	Reason             string
	NoCandidateReason  string
	ManualOverride     bool
	Escalated          bool
	FallbackUsed       bool
	SelectedFinalScore *float64
	Candidates         []DispatchDecisionCandidate
	// Review 是当前有效评价的摘要，未评价时为 nil。
	Review *DispatchReviewRecord
}

// DispatchReviewCriterion 是一条验收条件的判定结果；Passed 为 nil 表示未评价。
type DispatchReviewCriterion struct {
	Criterion string
	Passed    *bool
	Evidence  string
	Note      string
}

// DispatchReviewEvidence 是一次运行关联的客观验收证据。
type DispatchReviewEvidence struct {
	BuildPassed    *bool
	TestsPassed    *bool
	FilesChanged   []string
	ExitCode       *int
	ElapsedSec     *float64
	LogExcerpt     string
	VerifyCommands []DispatchVerifyCommand
}

// DispatchVerifyCommand 是一条实际执行过的验证命令及其退出码。
type DispatchVerifyCommand struct {
	Cmd      string
	ExitCode *int
	Summary  string
}

// DispatchReviewRecord 是一次运行的验收评价记录。
type DispatchReviewRecord struct {
	ReviewID           string
	Revision           int
	PreviousReviewID   string
	RunID              string
	TaskUID            string
	ExecutionStatus    string
	DeliveryStatus     string
	ReviewStatus       string
	Grade              string
	CountsTowardSample *bool
	Responsibility     string
	Remediation        string
	ReviewerKind       string
	ReviewerID         string
	IsUserCorrection   bool
	Voided             bool
	VoidReason         string
	Summary            string
	Notes              string
	CreatedAt          int64
	UpdatedAt          int64
	Criteria           []DispatchReviewCriterion
	Evidence           *DispatchReviewEvidence
}

// DispatchDecisionRequest 是 decision 动作的入参。
type DispatchDecisionRequest struct {
	RunID string
}

// DispatchReviewRequest 是 review 动作的入参：提交验收评价、修订或撤回。
// IdempotencyKey 保证重复回报不重复加分；ReviewerKind 只接受 main_agent 或 user。
type DispatchReviewRequest struct {
	RunID                   string
	IdempotencyKey          string
	DeliveryStatus          string
	Responsibility          string
	Remediation             string
	RemediationRounds       int
	RemediationFilesChanged int
	RemediationElapsedSec   float64
	ReviewerKind            string
	Summary                 string
	Notes                   string
	Criteria                []DispatchReviewCriterion
	Evidence                *DispatchReviewEvidence
	CorrectsReviewID        string
	Void                    bool
	VoidReason              string
}

// DispatchBackend 是 dispatch 工具依赖的后端下发能力。
// 由调用方注入实现，避免 tools 反向 import daemon；未注入或非交互会话时不注册该工具。
type DispatchBackend interface { // CatalogDispatch 返回可用的执行器目录、档位与模型选项。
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
	// GetDecision 返回绑定范围内一次运行的选型决策证据与实际模型理由。
	GetDecision(ctx context.Context, req DispatchDecisionRequest) (DispatchDecision, error)
	// SubmitReview 提交结构化验收评价，按幂等键去重且不重复加分。
	SubmitReview(ctx context.Context, req DispatchReviewRequest) (DispatchReviewRecord, error)
}

// dispatchTool 是统一任务下发的原生工具，仅对交互主会话开放，执行器和子会话不得递归分发。
type dispatchTool struct{ ts *toolset }

func (t *dispatchTool) Name() string { return ToolDispatch }

func (t *dispatchTool) Description() string {
	return "向统一执行器框架下发与回收任务（自动绑定当前工作区与发起会话）：" +
		"catalog 查看可用执行器与模型目录；plan 在制作清单时批量选型并保存，不下发；submit 可直接下发或沿用计划，可传任务事实 facts、委派 delegation 与追踪标识" +
		"（用户明确指派用 userAssignment，主 Agent 调整推荐用 agentAssignment，用户指派始终优先，submit 不直接传坐标）；" +
		"get 按 run_id 查询详情；list 列出本会话任务；wait 按 all 或 any 挂起等待单条或多条任务（支持限时，不轮询模型、不占执行名额）；" +
		"status 兼容单条查询/等待；cancel 取消活动任务；answer 按 request_id 直接回答运行中 self 任务挂起的 ask_user 提问" +
		"（request_id 从 get/status/wait 返回摘要的 health.question 中获取）；" +
		"decision 按 run_id 查看服务端实际选中的模型与选型理由；" +
		"review 提交结构化验收评价（带 idempotency_key 幂等，重复回报不重复加分）。"
}

func (t *dispatchTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "properties": {
    "action": {
      "type": "string",
      "enum": ["catalog", "plan", "submit", "get", "status", "list", "wait", "cancel", "answer", "decision", "review"],
      "description": "要执行的动作"
    },
    "tasks": { "type": "array", "items": {"type":"object"}, "description": "plan：提供 list 与多个 {taskId, facts}；独立任务省略 list，改用 {requestId, facts}。用户明确指派时增加 userAssignment 对象，model 填档位名，instruction 填用户指令依据。主 Agent 可用 agentAssignment 指定 model 和 reason，用户指派始终优先" },
    "project": { "type": "string", "description": "目标项目根路径，默认当前工作区；跨项目时规划、提交、等待与回收沿用同一目标" },
    "executor": { "type": "string", "description": "已废弃：请使用 userAssignment 或 agentAssignment" },
    "tier": { "type": "string", "description": "已废弃：请使用 userAssignment 或 agentAssignment" },
    "model_source": { "type": "string", "description": "已废弃：请使用 userAssignment 或 agentAssignment" },
    "model_id": { "type": "string", "description": "已废弃：请使用 userAssignment 或 agentAssignment" },
    "reasoning": { "type": "string", "description": "已废弃：请使用 userAssignment 或 agentAssignment" },
    "coord": { "type": "string", "description": "已废弃：请使用 userAssignment 或 agentAssignment" },
    "prompt": { "type": "string", "description": "submit：任务提示词正文，与 prompt_file 二选一" },
    "prompt_file": { "type": "string", "description": "submit：任务提示词文件路径（相对目标工作区或绝对路径），与 prompt 二选一" },
    "title": { "type": "string", "description": "submit：任务标题，省略按切片描述或提示词首行生成" },
    "task_uid": { "type": "string", "description": "submit：跨项目稳定任务标识 taskUid，独立任务可省略" },
    "task_kind": { "type": "string", "enum": ["list", "standalone"], "description": "submit：任务形态，list 为清单任务、standalone 为独立任务，省略按清单编号推断" },
    "task_id": { "type": "string", "description": "submit：清单内任务编号 taskId，与 slice 同时提供时须一致" },
    "parent_run_id": { "type": "string", "description": "submit：返工、接力或重选时指向上一次运行的 runId" },
    "userAssignment": {"type":"object","description":"submit：用户明确指定的档位及指令依据，优先于旧计划与主 Agent 指派","properties":{"model":{"type":"string"},"instruction":{"type":"string"}},"required":["model","instruction"]},
    "agentAssignment": {"type":"object","description":"submit：主 Agent 调整自动推荐的档位与理由","properties":{"model":{"type":"string"},"reason":{"type":"string"}},"required":["model","reason"]},
    "facts": { "type": "object", "description": "submit：任务客观特征对象（category、taskType、techStack、difficulty、importance、riskLevel、verificationMode、acceptanceCriteria 等），不得包含执行器、档位、模型或授权字段" },
    "delegation": { "type": "object", "description": "submit：委派快照对象（prompt、promptFile、techStack、filesScope、readFiles、dependencies、acceptance 等），不得包含执行器、档位、模型或授权字段" },
    "list": { "type": "string", "description": "submit：可选切片清单编号（如 T013），须与 slice 同时提供或同时省略" },
    "slice": { "type": "string", "description": "submit：可选切片编号（如 S05），须与 list 同时提供或同时省略" },
    "request_id": { "type": "string", "description": "submit 的幂等键、list 的请求键过滤条件，或 answer 待回答的提问 requestId（取自 health.question.requestId）" },
    "idempotency_key": { "type": "string", "description": "review：验收评价幂等键，重复回报同一键返回既有记录而不重复加分" },
    "result_mode": { "type": "string", "enum": ["text", "dev-pro", "json_schema"], "description": "submit：结果模式，默认 text；dev-pro 要求六字段 JSON，json_schema 配合 result_schema 使用" },
    "result_schema": { "type": "object", "description": "submit：result_mode 为 json_schema 时的自定义 JSON Schema" },
    "metadata": { "type": "object", "description": "submit：可选业务元数据对象，不得夹带选型或授权字段" },
    "timeout": { "type": "integer", "description": "submit 为空闲超时秒数；wait/status 为等待限时秒数（0 表示不设额外等待限时）" },
    "scratchpad": { "type": "string", "description": "submit：日志与结果落盘目录，省略按工作区与运行标识自动隔离" },
    "run_id": { "type": "string", "description": "get、status、wait、cancel、decision、review 指定的任务运行标识" },
    "answer": { "type": "string", "description": "answer：回填给 ask_user 的回答正文；提问带 options 时建议原样填入其中一项" },
    "run_ids": { "type": "array", "items": { "type": "string" }, "description": "wait 指定的批量任务运行标识集合" },
    "mode": { "type": "string", "enum": ["all", "any"], "description": "wait 等待模式：all 等待全部完成（默认），any 等待任意一条完成后即返回已完成和未完成集合" },
    "wait": { "type": "boolean", "description": "status 兼容参数：为 true 时阻塞等待单条任务进入终态" },
    "include_result": { "type": "boolean", "description": "get 与 wait 是否附带结果原文，默认 true" },
    "status": { "type": "string", "enum": ["queued", "running", "done", "failed", "timeout", "cancelled"], "description": "list 按状态过滤" },
    "offset": { "type": "integer", "description": "list 分页偏移" },
    "limit": { "type": "integer", "description": "list 分页条数上限" },
    "delivery_status": { "type": "string", "enum": ["done", "partial", "blocked", "failed"], "description": "review：交付状态，与执行状态、评价状态相互独立" },
    "responsibility": { "type": "string", "enum": ["model", "spec", "rate_limit", "upstream", "cancelled", "timeout", "tooling", "unknown"], "description": "review：责任归因；无补救且明确直接验收通过时可省略，明确传 unknown 不计分" },
    "remediation": { "type": "string", "enum": ["none", "rework_same_tier", "switch_channel", "escalate_tier", "return_spec", "manual_takeover", "abort"], "description": "review：补救动作" },
    "remediation_rounds": { "type": "integer", "description": "review：主 Agent 补救轮次（非负整数）" },
    "remediation_files_changed": { "type": "integer", "description": "review：主 Agent 补救改动文件数（非负整数）" },
    "remediation_elapsed_sec": { "type": "number", "description": "review：主 Agent 补救耗时秒数（非负）" },
    "reviewer_kind": { "type": "string", "enum": ["main_agent", "user"], "description": "review：评价者类别，省略按 main_agent 处理；user 仅允许用户经桌面端提交，命令行与委派会话无权提交" },
    "summary": { "type": "string", "description": "review：验收总结" },
    "notes": { "type": "string", "description": "review：验收备注" },
    "criteria": { "type": "array", "items": { "type": "object" }, "description": "review：验收条目数组，每项含 criterion、passed、evidence、note" },
    "evidence": { "type": "object", "description": "review：客观验收证据对象，含 buildPassed、testsPassed、verifyCommands、filesChanged、exitCode、elapsedSec、logExcerpt、artifactRefs" },
    "corrects_review_id": { "type": "string", "description": "review：纠正目标评价 reviewId，须属于同一运行" },
    "void": { "type": "boolean", "description": "review：为 true 时撤回该运行的有效评价，撤回后不计入有效样本" },
    "void_reason": { "type": "string", "description": "review：撤回原因" }
  },
  "required": ["action"]
}`)
}

// dispatchArgs 是 dispatch 工具的参数结构。
// executor、tier、model_source、model_id、reasoning 与 coord 仅用于识别旧客户端并给出迁移提示。
type dispatchArgs struct {
	UserAssignment  *api.UserAssignment  `json:"userAssignment,omitempty"`
	AgentAssignment *api.AgentAssignment `json:"agentAssignment,omitempty"`

	Tasks         json.RawMessage `json:"tasks"`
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
	TaskUID       string          `json:"task_uid"`
	TaskKind      string          `json:"task_kind"`
	TaskID        string          `json:"task_id"`
	ParentRunID   string          `json:"parent_run_id"`
	Facts         json.RawMessage `json:"facts"`
	Delegation    json.RawMessage `json:"delegation"`
	ListID        string          `json:"list"`
	SliceID       string          `json:"slice"`
	RequestID     string          `json:"request_id"`
	Idempotency   string          `json:"idempotency_key"`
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
	// 以下字段仅 review 动作使用。
	DeliveryStatus          string          `json:"delivery_status"`
	Responsibility          string          `json:"responsibility"`
	Remediation             string          `json:"remediation"`
	RemediationRounds       int             `json:"remediation_rounds"`
	RemediationFilesChanged int             `json:"remediation_files_changed"`
	RemediationElapsedSec   float64         `json:"remediation_elapsed_sec"`
	ReviewerKind            string          `json:"reviewer_kind"`
	Summary                 string          `json:"summary"`
	Notes                   string          `json:"notes"`
	Criteria                json.RawMessage `json:"criteria"`
	Evidence                json.RawMessage `json:"evidence"`
	CorrectsReviewID        string          `json:"corrects_review_id"`
	Void                    bool            `json:"void"`
	VoidReason              string          `json:"void_reason"`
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
		TargetProject: t.ts.resolve(args.Project),
		SessionID:     strings.TrimSpace(t.ts.opts.SessionID),
	})

	switch strings.ToLower(strings.TrimSpace(args.Action)) {
	case DispatchActionPlan:
		if len(legacySelectionFields(args)) != 0 || args.UserAssignment != nil || args.AgentAssignment != nil {
			return "", fmt.Errorf("请在规划项中提供任务事实，用户指派使用 userAssignment")
		}
		planner, ok := backend.(interface {
			PlanDispatch(context.Context, string, json.RawMessage) (string, error)
		})
		if !ok {
			return "", fmt.Errorf("当前下发后端未支持清单选型")
		}
		return planner.PlanDispatch(callCtx, args.ListID, args.Tasks)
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
	case DispatchActionDecision:
		return runDispatchDecision(callCtx, backend, args)
	case DispatchActionReview:
		return runDispatchReview(callCtx, backend, args)
	default:
		return "", fmt.Errorf("action 只接受 catalog、plan、submit、get、status、list、wait、cancel、answer、decision 或 review，实际为 %q", args.Action)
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

// legacySelectionFields 返回旧客户端仍传入的强制选型参数名，用于给出明确的迁移错误。
func legacySelectionFields(args dispatchArgs) []string {
	var fields []string
	for _, item := range []struct{ name, value string }{
		{"executor", args.Executor},
		{"tier", args.Tier},
		{"model_source", args.ModelSource},
		{"model_id", args.ModelID},
		{"reasoning", args.Reasoning},
		{"coord", args.Coord},
	} {
		if strings.TrimSpace(item.value) != "" {
			fields = append(fields, item.name)
		}
	}
	return fields
}

// runDispatchSubmit 校验 submit 动作的参数后提交下发；不再填默认共享 adhoc 编号。
// 自动推荐和显式指派都由服务端解析执行坐标。
func runDispatchSubmit(ctx context.Context, backend DispatchBackend, ts *toolset, args dispatchArgs) (string, error) {
	if legacy := legacySelectionFields(args); len(legacy) > 0 {
		return "", fmt.Errorf("提交阶段不接受 %s，请使用 userAssignment 或 agentAssignment", strings.Join(legacy, "、"))
	}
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
		TaskUID:        strings.TrimSpace(args.TaskUID),
		TaskKind:       strings.TrimSpace(args.TaskKind),
		TaskID:         strings.TrimSpace(args.TaskID),
		ParentRunID:    strings.TrimSpace(args.ParentRunID),
		UserAssignment: args.UserAssignment, AgentAssignment: args.AgentAssignment,
		Facts:        args.Facts,
		Delegation:   args.Delegation,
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

// runDispatchDecision 按 run_id 查询服务端为该运行实际选中的模型与选型理由。
func runDispatchDecision(ctx context.Context, backend DispatchBackend, args dispatchArgs) (string, error) {
	if err := requireText("run_id", args.RunID); err != nil {
		return "", err
	}
	dec, err := backend.GetDecision(ctx, DispatchDecisionRequest{RunID: strings.TrimSpace(args.RunID)})
	if err != nil {
		return "", fmt.Errorf("查询选型决策失败: %w", err)
	}
	return formatDispatchDecision(dec), nil
}

// runDispatchReview 提交结构化验收评价；幂等键重复提交返回既有记录，不重复加分。
func runDispatchReview(ctx context.Context, backend DispatchBackend, args dispatchArgs) (string, error) {
	if err := requireText("run_id", args.RunID); err != nil {
		return "", err
	}
	if args.RemediationRounds < 0 || args.RemediationFilesChanged < 0 || args.RemediationElapsedSec < 0 {
		return "", fmt.Errorf("参数 remediation_rounds、remediation_files_changed 与 remediation_elapsed_sec 均不能为负")
	}
	kind := strings.ToLower(strings.TrimSpace(args.ReviewerKind))
	if kind == "" {
		kind = "main_agent"
	}
	if kind != "main_agent" {
		return "", fmt.Errorf("委派会话只能提交 main_agent 评价，用户纠正请经桌面端提交")
	}
	req := DispatchReviewRequest{
		RunID:                   strings.TrimSpace(args.RunID),
		IdempotencyKey:          strings.TrimSpace(args.Idempotency),
		DeliveryStatus:          strings.TrimSpace(args.DeliveryStatus),
		Responsibility:          strings.TrimSpace(args.Responsibility),
		Remediation:             strings.TrimSpace(args.Remediation),
		RemediationRounds:       args.RemediationRounds,
		RemediationFilesChanged: args.RemediationFilesChanged,
		RemediationElapsedSec:   args.RemediationElapsedSec,
		ReviewerKind:            kind,
		Summary:                 strings.TrimSpace(args.Summary),
		Notes:                   args.Notes,
		CorrectsReviewID:        strings.TrimSpace(args.CorrectsReviewID),
		Void:                    args.Void,
		VoidReason:              strings.TrimSpace(args.VoidReason),
	}
	if raw := trimJSON(args.Criteria); len(raw) > 0 {
		var criteria []DispatchReviewCriterion
		if err := json.Unmarshal(raw, &criteria); err != nil {
			return "", fmt.Errorf("参数 criteria 解析失败: %w", err)
		}
		req.Criteria = criteria
	}
	if raw := trimJSON(args.Evidence); len(raw) > 0 {
		var evidence DispatchReviewEvidence
		if err := json.Unmarshal(raw, &evidence); err != nil {
			return "", fmt.Errorf("参数 evidence 解析失败: %w", err)
		}
		req.Evidence = &evidence
	}
	rec, err := backend.SubmitReview(ctx, req)
	if err != nil {
		return "", fmt.Errorf("提交验收评价失败: %w", err)
	}
	return formatDispatchReview(rec), nil
}

// trimJSON 去掉参数原文首尾空白，把 JSON null 视为未提供。
func trimJSON(raw json.RawMessage) json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	return trimmed
}

// formatDispatchDecision 把决策证据压成模型可读文本，重点标出实际模型与理由。
func formatDispatchDecision(dec DispatchDecision) string {
	var b strings.Builder
	fmt.Fprintf(&b, "选型决策：run_id=%s 选型模式=%s", dec.RunID, orDash(dec.SelectionMode))
	if dec.SelectionMode == "" {
		b.WriteString("（历史兼容记录，无新选型快照）")
	}
	if dec.Selected != nil {
		fmt.Fprintf(&b, "\n实际模型：执行器=%s 档位=%s", orDash(dec.Selected.Executor), orDash(dec.Selected.TierName))
		if dec.Selected.Provider != "" {
			fmt.Fprintf(&b, " 渠道=%s", dec.Selected.Provider)
		}
		if dec.Selected.ModelID != "" {
			fmt.Fprintf(&b, " 模型=%s", dec.Selected.ModelID)
		}
		if dec.Selected.Reasoning != "" {
			fmt.Fprintf(&b, " 推理强度=%s", dec.Selected.Reasoning)
		}
		if dec.Selected.Version != "" {
			fmt.Fprintf(&b, " 版本=%s", dec.Selected.Version)
		}
		if dec.SelectedFinalScore != nil {
			fmt.Fprintf(&b, " 综合分=%.3f", *dec.SelectedFinalScore)
		}
	}
	if dec.Reason != "" {
		fmt.Fprintf(&b, "\n选型理由：%s", dec.Reason)
	}
	if dec.NoCandidateReason != "" {
		fmt.Fprintf(&b, "\n无候选原因：%s", dec.NoCandidateReason)
	}
	fmt.Fprintf(&b, "\n策略版本=%d 手动例外=%t 已升档=%t 降级兜底=%t", dec.PolicyVersion, dec.ManualOverride, dec.Escalated, dec.FallbackUsed)
	if len(dec.Candidates) > 0 {
		fmt.Fprintf(&b, "\n候选评估（共 %d 个）：", len(dec.Candidates))
		for _, c := range dec.Candidates {
			fmt.Fprintf(&b, "\n- %s/%s", orDash(c.Executor), orDash(c.TierName))
			if c.ModelID != "" {
				fmt.Fprintf(&b, " 模型=%s", c.ModelID)
			}
			if c.Eligible {
				b.WriteString(" 合格")
			} else {
				b.WriteString(" 排除")
				if len(c.ExcludedReasons) > 0 {
					fmt.Fprintf(&b, "（%s）", strings.Join(c.ExcludedReasons, "、"))
				}
			}
			if c.FinalScore != nil {
				fmt.Fprintf(&b, " 综合分=%.3f", *c.FinalScore)
			}
			if c.CostKnown && c.CostAmount != nil {
				fmt.Fprintf(&b, " 相对成本=%.3f", *c.CostAmount)
			}
			if c.Reason != "" {
				fmt.Fprintf(&b, " 依据=%s", c.Reason)
			}
		}
	}
	if dec.Review != nil {
		b.WriteString("\n")
		b.WriteString(formatDispatchReview(*dec.Review))
	}
	return b.String()
}

// formatDispatchReview 把验收评价记录压成模型可读文本。
func formatDispatchReview(rec DispatchReviewRecord) string {
	if rec.ReviewID == "" && rec.ReviewStatus == "unreviewed" {
		return rec.Summary
	}
	var b strings.Builder
	fmt.Fprintf(&b, "验收评价：run_id=%s review_id=%s 修订=%d", rec.RunID, rec.ReviewID, rec.Revision)
	if rec.ReviewStatus != "" {
		fmt.Fprintf(&b, " 评价状态=%s", rec.ReviewStatus)
	}
	if rec.Grade != "" {
		fmt.Fprintf(&b, " 等级=%s", rec.Grade)
	}
	if rec.DeliveryStatus != "" {
		fmt.Fprintf(&b, " 交付=%s", rec.DeliveryStatus)
	}
	if rec.ExecutionStatus != "" {
		fmt.Fprintf(&b, " 执行=%s", rec.ExecutionStatus)
	}
	if rec.CountsTowardSample != nil {
		fmt.Fprintf(&b, " 计入样本=%t", *rec.CountsTowardSample)
	}
	if rec.Responsibility != "" {
		fmt.Fprintf(&b, " 责任归因=%s", rec.Responsibility)
	}
	if rec.Remediation != "" {
		fmt.Fprintf(&b, " 补救=%s", rec.Remediation)
	}
	if rec.ReviewerKind != "" {
		fmt.Fprintf(&b, " 评价者=%s", rec.ReviewerKind)
	}
	if rec.IsUserCorrection {
		b.WriteString(" 用户纠正=true")
	}
	if rec.Voided {
		b.WriteString(" 已撤回=true")
		if rec.VoidReason != "" {
			fmt.Fprintf(&b, " 撤回原因=%s", rec.VoidReason)
		}
	}
	if rec.PreviousReviewID != "" {
		fmt.Fprintf(&b, " 前序修订=%s", rec.PreviousReviewID)
	}
	if rec.Summary != "" {
		fmt.Fprintf(&b, "\n总结：%s", rec.Summary)
	}
	for _, c := range rec.Criteria {
		fmt.Fprintf(&b, "\n- 验收项=%s", c.Criterion)
		switch {
		case c.Passed == nil:
			b.WriteString(" 判定=未评价")
		case *c.Passed:
			b.WriteString(" 判定=通过")
		default:
			b.WriteString(" 判定=不通过")
		}
		if c.Evidence != "" {
			fmt.Fprintf(&b, " 证据=%s", c.Evidence)
		}
	}
	if ev := rec.Evidence; ev != nil {
		b.WriteString("\n客观证据：")
		if ev.BuildPassed != nil {
			fmt.Fprintf(&b, " 编译=%t", *ev.BuildPassed)
		}
		if ev.TestsPassed != nil {
			fmt.Fprintf(&b, " 测试=%t", *ev.TestsPassed)
		}
		if ev.ExitCode != nil {
			fmt.Fprintf(&b, " 退出码=%d", *ev.ExitCode)
		}
		if len(ev.FilesChanged) > 0 {
			fmt.Fprintf(&b, " 改动文件=%d", len(ev.FilesChanged))
		}
		for _, cmd := range ev.VerifyCommands {
			fmt.Fprintf(&b, "\n  - 命令=%s", cmd.Cmd)
			if cmd.ExitCode != nil {
				fmt.Fprintf(&b, " 退出码=%d", *cmd.ExitCode)
			}
			if cmd.Summary != "" {
				fmt.Fprintf(&b, " 说明=%s", cmd.Summary)
			}
		}
	}
	return b.String()
}

// orDash 把空串显示为占位符，避免输出出现空字段。
func orDash(value string) string {
	if strings.TrimSpace(value) == "" {
		return "-"
	}
	return value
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
	if st.SelectionMode != "" {
		fmt.Fprintf(&b, " 选型=%s", st.SelectionMode)
	}
	if st.ModelFamily != "" || st.ModelVersion != "" {
		fmt.Fprintf(&b, " 模型=%s/%s", st.ModelFamily, st.ModelVersion)
	}
	if st.DecisionReason != "" {
		fmt.Fprintf(&b, "\n选型理由：%s", st.DecisionReason)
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
