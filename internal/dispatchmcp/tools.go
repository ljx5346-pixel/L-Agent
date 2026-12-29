package dispatchmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/mcpbridge"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	maxLogWatchLimit     = 500
	logWatchWaitAttempts = 5
	logWatchWaitInterval = 20 * time.Millisecond
	// maxFactsBytes 与 maxDelegationBytes 是任务事实与委派快照对象原文的字节上限，
	// 与服务端事实列表项数上限相称，避免把超大对象塞进单次工具调用。
	maxFactsBytes      = 64 * 1024
	maxDelegationBytes = 4 * api.TaskMaxPromptLen
)

var requestIDRegexp = regexp.MustCompile(api.TaskRequestIDPattern)

type emptyInput struct{}

type taskSubmitInput struct {
	WorkspacePath string `json:"workspacePath,omitempty" jsonschema:"目标工作区路径，省略沿用当前工作区；跨项目时规划、提交与回收使用同一目标"`
	Prompt        string `json:"prompt,omitempty" jsonschema:"任务提示词正文（原样传递），与 promptFile 二选一"`
	PromptFile    string `json:"promptFile,omitempty" jsonschema:"任务提示词文件路径（相对目标工作区或绝对路径），与 prompt 二选一"`
	Title         string `json:"title,omitempty" jsonschema:"可选任务标题，省略时从切片描述或提示词首行生成"`
	// TaskUID、TaskKind、TaskID 与 ParentRunID 是任务身份与追踪标识，不参与选型。
	TaskUID         string               `json:"taskUid,omitempty" jsonschema:"可选跨项目稳定任务标识 taskUid，独立任务可省略"`
	TaskKind        string               `json:"taskKind,omitempty" jsonschema:"可选任务形态：list（清单任务）或 standalone（独立任务），省略按清单编号推断"`
	TaskID          string               `json:"taskId,omitempty" jsonschema:"可选清单内任务编号 taskId，与 sliceId 同时提供时须一致"`
	ParentRunID     string               `json:"parentRunId,omitempty" jsonschema:"可选父运行 runId，返工、接力或重选时指向上一次运行"`
	UserAssignment  *api.UserAssignment  `json:"userAssignment,omitempty"`
	AgentAssignment *api.AgentAssignment `json:"agentAssignment,omitempty"`

	Facts      map[string]any `json:"facts,omitempty" jsonschema:"可选任务客观特征对象（category、taskType、techStack、difficulty、importance、riskLevel、verificationMode、acceptanceCriteria 等），服务端据此按策略统一选型；不得包含执行器、档位、模型或授权字段"`
	Delegation map[string]any `json:"delegation,omitempty" jsonschema:"可选委派快照对象（prompt、promptFile、techStack、filesScope、readFiles、dependencies、acceptance 等）；不得包含执行器、档位、模型或授权字段"`
	ListID     string         `json:"listId,omitempty" jsonschema:"可选切片清单编号，须与 sliceId 同时提供或同时省略"`
	SliceID    string         `json:"sliceId,omitempty" jsonschema:"可选切片编号，须与 listId 同时提供或同时省略"`
	Scratchpad string         `json:"scratchpad,omitempty" jsonschema:"可选日志与结果落盘目录（相对目标工作区或绝对路径）"`
	TimeoutSec int            `json:"timeoutSec,omitempty" jsonschema:"任务空闲超时秒数（0..86400），0 或省略使用默认超时"`
	RequestID  string         `json:"requestId,omitempty" jsonschema:"幂等请求键（以字母数字开头，仅含字母数字及 . _ - :）；断线后用原 requestId 重试可取回同一运行"`
	ResultMode string         `json:"resultMode,omitempty" jsonschema:"结果约束模式：text（默认）、dev-pro 或 json_schema"`
	// ResultSchema 与 Metadata 是结果契约与业务元数据，不得夹带选型或授权字段。
	ResultSchema   map[string]any `json:"resultSchema,omitempty" jsonschema:"resultMode 为 json_schema 时的自定义 JSON Schema 对象"`
	Metadata       map[string]any `json:"metadata,omitempty" jsonschema:"可选业务元数据对象，不得包含执行器、档位、模型或授权字段"`
	WaitTimeoutSec int            `json:"waitTimeoutSec,omitempty" jsonschema:"可选提交后限时等待秒数（0..86400）；0 或省略则提交即返回，大于 0 则提交后最多等待该秒数并返回结果"`
	// 以下字段已废弃，仅为识别旧客户端并给出明确迁移错误而保留声明；MCP SDK 会静默丢弃未声明入参，故须逐项列出。
	Executor    string `json:"executor,omitempty" jsonschema:"已废弃：请使用 userAssignment 或 agentAssignment"`
	Tier        string `json:"tier,omitempty" jsonschema:"已废弃：请使用 userAssignment 或 agentAssignment"`
	ModelSource string `json:"modelSource,omitempty" jsonschema:"已废弃：请使用 userAssignment 或 agentAssignment"`
	ModelID     string `json:"modelId,omitempty" jsonschema:"已废弃：请使用 userAssignment 或 agentAssignment"`
	Reasoning   string `json:"reasoning,omitempty" jsonschema:"已废弃：请使用 userAssignment 或 agentAssignment"`
	Coord       string `json:"coord,omitempty" jsonschema:"已废弃：请使用 userAssignment 或 agentAssignment"`
}

// taskDecisionInput 是 task_decision 工具的入参。
type taskDecisionInput struct {
	WorkspacePath string `json:"workspacePath,omitempty" jsonschema:"目标工作区路径，省略沿用当前工作区；跨项目时规划、提交与回收使用同一目标"`
	RunID         string `json:"runId" jsonschema:"要查询选型决策的任务运行标识 runId"`
}

// taskReviewInput 是 task_review 工具的入参：提交结构化验收评价、修订或撤回。
type taskReviewInput struct {
	WorkspacePath  string `json:"workspacePath,omitempty" jsonschema:"目标工作区路径，省略沿用当前工作区；跨项目时规划、提交与回收使用同一目标"`
	RunID          string `json:"runId" jsonschema:"被验收的任务运行标识 runId"`
	IdempotencyKey string `json:"idempotencyKey,omitempty" jsonschema:"幂等键；重复回报同一键返回既有记录且不重复加分"`
	DeliveryStatus string `json:"deliveryStatus,omitempty" jsonschema:"交付状态：done、partial、blocked 或 failed，与执行状态、评价状态相互独立"`
	// Responsibility 与 Remediation 决定等级推导与是否计入模型能力样本。
	Responsibility          string                `json:"responsibility,omitempty" jsonschema:"责任归因：model、spec、rate_limit、upstream、cancelled、timeout、tooling 或 unknown；无补救且明确直接验收通过时可省略，明确传 unknown 不计分"`
	Remediation             string                `json:"remediation,omitempty" jsonschema:"补救动作：none、rework_same_tier、switch_channel、escalate_tier、return_spec、manual_takeover 或 abort"`
	RemediationRounds       int                   `json:"remediationRounds,omitempty" jsonschema:"主 Agent 补救轮次（非负整数）"`
	RemediationFilesChanged int                   `json:"remediationFilesChanged,omitempty" jsonschema:"主 Agent 补救改动文件数（非负整数）"`
	RemediationElapsedSec   float64               `json:"remediationElapsedSec,omitempty" jsonschema:"主 Agent 补救耗时秒数（非负）"`
	ReviewerKind            string                `json:"reviewerKind,omitempty" jsonschema:"评价者类别，省略按 main_agent 处理；user 仅允许用户经桌面端提交，MCP 与委派会话传入即被拒绝"`
	Criteria                []taskReviewCriterion `json:"criteria,omitempty" jsonschema:"验收条目数组，每项含 criterion、passed、evidence、note"`
	Evidence                *taskReviewEvidence   `json:"evidence,omitempty" jsonschema:"客观验收证据对象，含 buildPassed、testsPassed、verifyCommands、filesChanged、exitCode、elapsedSec、logExcerpt、artifactRefs"`
	Summary                 string                `json:"summary,omitempty" jsonschema:"验收总结"`
	Notes                   string                `json:"notes,omitempty" jsonschema:"验收备注"`
	CorrectsReviewID        string                `json:"correctsReviewId,omitempty" jsonschema:"纠正目标评价 reviewId，须属于同一运行"`
	Void                    bool                  `json:"void,omitempty" jsonschema:"为 true 时撤回该运行的有效评价，撤回后不计入有效样本"`
	VoidReason              string                `json:"voidReason,omitempty" jsonschema:"撤回原因"`
}

// taskReviewCriterion 是一条验收条件的判定结果；passed 省略表示未评价。
type taskReviewCriterion struct {
	Criterion string `json:"criterion" jsonschema:"验收条件原文"`
	Passed    *bool  `json:"passed,omitempty" jsonschema:"是否通过；省略表示未评价或未验证，与 false 不同"`
	Evidence  string `json:"evidence,omitempty" jsonschema:"支撑该判定的证据摘要"`
	Note      string `json:"note,omitempty" jsonschema:"补充说明"`
}

// taskReviewEvidence 是一次运行关联的客观验收证据；缺项保持省略，不推定通过。
type taskReviewEvidence struct {
	BuildPassed    *bool               `json:"buildPassed,omitempty" jsonschema:"编译是否通过"`
	TestsPassed    *bool               `json:"testsPassed,omitempty" jsonschema:"测试是否通过"`
	VerifyCommands []taskVerifyCommand `json:"verifyCommands,omitempty" jsonschema:"实际执行过的验证命令及其退出码"`
	FilesChanged   []string            `json:"filesChanged,omitempty" jsonschema:"改动的文件路径列表"`
	ExitCode       *int                `json:"exitCode,omitempty" jsonschema:"执行器退出码"`
	ElapsedSec     *float64            `json:"elapsedSec,omitempty" jsonschema:"执行耗时秒数"`
	LogExcerpt     string              `json:"logExcerpt,omitempty" jsonschema:"日志片段"`
	ArtifactRefs   []string            `json:"artifactRefs,omitempty" jsonschema:"产物引用列表"`
}

// taskVerifyCommand 是一条实际执行过的验证命令及其退出码。
type taskVerifyCommand struct {
	Cmd      string `json:"cmd" jsonschema:"执行的命令原文"`
	ExitCode *int   `json:"exitCode,omitempty" jsonschema:"命令退出码"`
	Summary  string `json:"summary,omitempty" jsonschema:"结果摘要"`
}

// taskSubmitOutput 是 task_submit 的返回：任务记录加等待超时标记，
// 并回显服务端实际选中的模型与理由，供发起会话核对档位。
type taskSubmitOutput struct {
	api.TaskRecord
	TimedOut      bool   `json:"timedOut,omitempty"`
	SelectionMode string `json:"selectionMode,omitempty"`
	// TaskRecord 已含 decision 与 selectionMode；这里补充理由原文便于直接读取。
	Reason string `json:"decisionReason,omitempty"`
}

type taskGetInput struct {
	WorkspacePath string `json:"workspacePath,omitempty" jsonschema:"目标工作区路径，省略沿用当前工作区；跨项目时规划、提交与回收使用同一目标"`
	RunID         string `json:"runId" jsonschema:"任务运行标识 runId"`
	IncludeResult *bool  `json:"includeResult,omitempty" jsonschema:"是否附带结果文件原文，默认 true"`
}

type taskListInput struct {
	WorkspacePath string `json:"workspacePath,omitempty" jsonschema:"目标工作区路径，省略沿用当前工作区；跨项目时规划、提交与回收使用同一目标"`
	Status        string `json:"status,omitempty" jsonschema:"按状态过滤：queued、running、done、failed、timeout 或 cancelled"`
	RequestID     string `json:"requestId,omitempty" jsonschema:"按请求幂等键 requestId 过滤"`
	Offset        int    `json:"offset,omitempty" jsonschema:"分页偏移量（0..100000）"`
	Limit         int    `json:"limit,omitempty" jsonschema:"每页返回条数（1..200，0 或省略时默认 50）"`
}

type taskWaitInput struct {
	WorkspacePath   string   `json:"workspacePath,omitempty" jsonschema:"目标工作区路径，省略沿用当前工作区；跨项目时规划、提交与回收使用同一目标"`
	RunID           string   `json:"runId,omitempty" jsonschema:"单条等待的任务 runId，可与 runIds 合并"`
	RunIDs          []string `json:"runIds,omitempty" jsonschema:"批量等待的任务 runId 列表（最多 100 条）"`
	Mode            string   `json:"mode,omitempty" jsonschema:"等待模式：all（默认，全部完成）或 any（任意一条完成即返回）"`
	TimeoutSec      int      `json:"timeoutSec,omitempty" jsonschema:"等待限时秒数（0..86400）；0 或省略表示等待直到满足条件或调用取消"`
	StallTimeoutSec *int     `json:"stallTimeoutSec,omitempty" jsonschema:"静默卡死探测阈值秒数（0..86400）；省略默认 300 秒（5 分钟，外部执行器会复核进程存活与 CPU 活跃度），0 表示关闭静默探测"`
	IncludeResult   *bool    `json:"includeResult,omitempty" jsonschema:"已完成记录是否附带结果文件原文，默认 true"`
}

type taskCancelInput struct {
	WorkspacePath string `json:"workspacePath,omitempty" jsonschema:"目标工作区路径，省略沿用当前工作区；跨项目时规划、提交与回收使用同一目标"`
	RunID         string `json:"runId" jsonschema:"要取消的任务 runId"`
}

type taskMessageInput struct {
	WorkspacePath string `json:"workspacePath,omitempty" jsonschema:"目标工作区路径，省略沿用当前工作区；跨项目时规划、提交与回收使用同一目标"`
	RunID         string `json:"runId" jsonschema:"运行中 self 任务的 runId"`
	Content       string `json:"content" jsonschema:"补充给执行会话的纯文本指令"`
}

type taskAnswerInput struct {
	WorkspacePath string `json:"workspacePath,omitempty" jsonschema:"目标工作区路径，省略沿用当前工作区；跨项目时规划、提交与回收使用同一目标"`
	RunID         string `json:"runId" jsonschema:"运行中 self 任务的 runId"`
	RequestID     string `json:"requestId" jsonschema:"待回答的提问请求标识，取自 task_wait/task_get 返回的 pending[].health.question.requestId"`
	Answer        string `json:"answer" jsonschema:"回填给 ask_user 的回答正文；提问带 options 时建议原样填入其中一项"`
}

type logWatchInput struct {
	Path     string `json:"path,omitempty" jsonschema:"待独立观察的日志文件路径（相对目标工作区或绝对路径），与 streamId 至少提供一个"`
	StreamID string `json:"streamId,omitempty" jsonschema:"已有独立观察流 streamId，用于续读增量日志行，与 path 至少提供一个"`
	Format   string `json:"format,omitempty" jsonschema:"日志格式：auto、codex、claude、agy、agy-wsl、kimi、myagent、plain 或 raw，省略按 auto 处理"`
	Title    string `json:"title,omitempty" jsonschema:"展示标题，省略取文件名"`
	AfterSeq int64  `json:"afterSeq,omitempty" jsonschema:"只返回序号大于 afterSeq 的日志行，0 表示从缓冲起始读取"`
	Limit    int    `json:"limit,omitempty" jsonschema:"单次最多返回行数（1..500，0 或省略默认 500）"`
}

type logWatchOutput struct {
	api.LogStreamMeta
	Lines []api.LogLine `json:"lines"`
}

type logUnwatchInput struct {
	StreamID string `json:"streamId" jsonschema:"要释放的独立观察流 streamId"`
}

type logUnwatchOutput struct {
	StreamID string `json:"streamId"`
	Closed   bool   `json:"closed"`
}

// RegisterTools 为外部主 Agent 提供任务下发与独立日志观察工具。
func RegisterTools(s *mcp.Server, c *rpc.Client, workspace string) {
	addValidatedTool(s, &mcp.Tool{
		Name:        "executor_list",
		Description: "查询当前工作区可用的执行器目录（含内置 self 与外部模板）、模型档位、可用模型、默认配置与结果模式。",
	}, func(ctx context.Context, _ emptyInput) (any, error) {
		res, err := rpc.Call(ctx, c, api.TaskCatalog, api.Empty{})
		if err != nil {
			return nil, err
		}
		if res.ResultModes == nil {
			res.ResultModes = []string{}
		}
		if res.Executors == nil {
			res.Executors = []api.TaskExecutorCatalogItem{}
		}
		if res.Tiers == nil {
			res.Tiers = []api.TierInfo{}
		}
		if res.Models.Aggregate == nil {
			res.Models.Aggregate = []api.SessionModelOption{}
		}
		if res.Models.Providers == nil {
			res.Models.Providers = []api.ProviderModels{}
		}
		if res.Models.Official == nil {
			res.Models.Official = []api.OfficialEndpointModels{}
		}
		return res, nil
	})

	addValidatedTool(s, &mcp.Tool{
		Name:        "task_plan",
		Description: "workspacePath 可指定其他项目，省略时使用当前工作区。制作任务清单时批量选型并保存服务端决定，不下发。提交 listId 与 tasks（每项 taskId、facts），独立任务用 requestId 和 facts。用户明确指派时在对应项增加 userAssignment（model 为目录档位名，instruction 为用户指令依据），优先于自动评分和旧计划。主 Agent 可用 agentAssignment（model 和 reason）调整自动推荐，不能覆盖用户指派。返回模型与完整坐标。",
	}, func(ctx context.Context, in api.TaskPlanParams) (any, error) {
		in.WorkspacePath = taskWorkspace(workspace, in.WorkspacePath)
		return rpc.Call(ctx, c, api.TaskPlan, in)
	})

	addValidatedTool(s, &mcp.Tool{
		Name:        "task_submit",
		Description: "向目标工作区下发任务，返回含 runId、requestId、reused 与服务端实际选中模型（tier、decision、selectionMode、decisionReason）的结构化记录。可不经规划直接下发。用户明确指派用 userAssignment（model、instruction），主 Agent 调整推荐用 agentAssignment（model、reason），用户指派始终优先。可传任务事实 facts、委派快照 delegation 与追踪标识（taskUid、taskKind、taskId、parentRunId、listId/sliceId、requestId），未指派时由服务端自动选型。prompt 与 promptFile 二选一（原样传递）；可选 title、scratchpad、timeoutSec、resultMode/resultSchema、metadata；提供 requestId 可在断线后取回同一运行而不重投；waitTimeoutSec 为 0 或省略时提交即返回，大于 0 时提交后限时等待并在 timedOut 中标明是否超时。旧客户端的 executor、tier、modelSource、modelId、reasoning、coord 一律报迁移错误，请改用 facts 与 delegation。",
	}, func(ctx context.Context, in taskSubmitInput) (any, error) {
		workspace := taskWorkspace(workspace, in.WorkspacePath)
		return handleTaskSubmit(ctx, c, workspace, in)
	})

	addValidatedTool(s, &mcp.Tool{
		Name:        "task_decision",
		Description: "按 runId 查询目标工作区内一次运行的选型决策证据：服务端实际选中的执行器与档位、模型族与版本、选型理由、策略版本、候选评估与当前有效评价。workspacePath 须与任务目标一致。",
	}, func(ctx context.Context, in taskDecisionInput) (any, error) {
		workspace := taskWorkspace(workspace, in.WorkspacePath)
		runID := strings.TrimSpace(in.RunID)
		if runID == "" {
			return nil, rpc.InvalidParams("runId 不能为空")
		}
		return rpc.Call(ctx, c, api.SelectionDecisionGet, api.SelectionDecisionGetParams{
			WorkspacePath: workspace,
			RunID:         runID,
		})
	})

	addValidatedTool(s, &mcp.Tool{
		Name:        "task_review",
		Description: "按 runId 提交目标工作区内一次运行的结构化验收评价、修订或撤回，返回含 reviewId、revision、grade、reviewStatus 与 countsTowardSample 的记录。幂等键 idempotencyKey 重复提交返回既有记录且不重复加分；交付状态 deliveryStatus 与执行状态、评价状态相互独立；责任归因 responsibility 与补救动作 remediation 决定等级推导与是否计入模型能力样本（无补救且明确直接验收通过时可省略 responsibility，明确传 unknown 不计分）；criteria 为验收条目数组、evidence 为客观验收证据对象；void 为 true 时撤回有效评价。MCP 与委派会话只能提交 main_agent 评价且不可跨会话评价原生会话任务，用户纠正请经桌面端提交。",
	}, func(ctx context.Context, in taskReviewInput) (any, error) {
		workspace := taskWorkspace(workspace, in.WorkspacePath)
		return handleTaskReview(ctx, c, workspace, in)
	})

	addValidatedTool(s, &mcp.Tool{
		Name:        "task_get",
		Description: "按 runId 查询目标工作区内的任务状态与结果，includeResult 控制是否附带结果原文（默认 true）。",
	}, func(ctx context.Context, in taskGetInput) (any, error) {
		workspace := taskWorkspace(workspace, in.WorkspacePath)
		runID := strings.TrimSpace(in.RunID)
		if runID == "" {
			return nil, rpc.InvalidParams("runId 不能为空")
		}
		includeResult := true
		if in.IncludeResult != nil {
			includeResult = *in.IncludeResult
		}
		return rpc.Call(ctx, c, api.TaskGet, api.TaskGetParams{
			RunID:         runID,
			WorkspacePath: workspace,
			IncludeResult: includeResult,
		})
	})

	addValidatedTool(s, &mcp.Tool{
		Name:        "task_list",
		Description: "分页列出目标工作区内的任务，支持按 status、requestId 过滤以及 offset、limit 分页。",
	}, func(ctx context.Context, in taskListInput) (any, error) {
		workspace := taskWorkspace(workspace, in.WorkspacePath)
		if in.Limit < 0 || in.Limit > api.TaskMaxListLimit {
			return nil, rpc.InvalidParams(fmt.Sprintf("limit 须在 0..%d 之间，实际为 %d", api.TaskMaxListLimit, in.Limit))
		}
		if in.Offset < 0 || in.Offset > api.TaskMaxListOffset {
			return nil, rpc.InvalidParams(fmt.Sprintf("offset 须在 0..%d 之间，实际为 %d", api.TaskMaxListOffset, in.Offset))
		}
		if err := validateOptionalRequestID(in.RequestID); err != nil {
			return nil, err
		}
		res, err := rpc.Call(ctx, c, api.TaskList, api.TaskListParams{
			WorkspacePath: workspace,
			Status:        strings.TrimSpace(in.Status),
			RequestID:     strings.TrimSpace(in.RequestID),
			Offset:        in.Offset,
			Limit:         in.Limit,
		})
		if err != nil {
			return nil, err
		}
		if res.Items == nil {
			res.Items = []api.TaskRecord{}
		}
		return res, nil
	})

	addValidatedTool(s, &mcp.Tool{
		Name:        "task_wait",
		Description: "挂起等待目标工作区内的单条或多条任务（runId 或 runIds）进入终态，不阻塞其他查询或取消调用；mode 取 all（默认）或 any，timeoutSec 限时等待，includeResult 控制是否附带结果原文（默认 true）。内置活性探测：若 self 任务等待人工审批/提问、流式僵死，或外部执行器（含 agy-wsl）连续 stallTimeoutSec（默认 300 秒）无输出且进程已死或 CPU 无活跃，将提前返回 stalled=true、probeReason 与 pending[].health 诊断信息（不会自动取消目标任务）。",
	}, func(ctx context.Context, in taskWaitInput) (any, error) {
		workspace := taskWorkspace(workspace, in.WorkspacePath)
		if err := validateWaitBounds(in.RunID, in.RunIDs, in.Mode, in.TimeoutSec); err != nil {
			return nil, err
		}
		if in.StallTimeoutSec != nil && (*in.StallTimeoutSec < 0 || *in.StallTimeoutSec > api.TaskMaxWaitTimeoutSec) {
			return nil, rpc.InvalidParams(fmt.Sprintf("stallTimeoutSec 须在 0..%d 之间，实际为 %d", api.TaskMaxWaitTimeoutSec, *in.StallTimeoutSec))
		}
		includeResult := true
		if in.IncludeResult != nil {
			includeResult = *in.IncludeResult
		}
		res, err := rpc.Call(ctx, c, api.TaskWait, api.TaskWaitParams{
			WorkspacePath:   workspace,
			RunID:           strings.TrimSpace(in.RunID),
			RunIDs:          in.RunIDs,
			Mode:            strings.TrimSpace(in.Mode),
			TimeoutSec:      in.TimeoutSec,
			StallTimeoutSec: in.StallTimeoutSec,
			IncludeResult:   &includeResult,
		})
		if err != nil {
			return nil, err
		}
		if res.Completed == nil {
			res.Completed = []api.TaskRecord{}
		}
		if res.Pending == nil {
			res.Pending = []api.TaskRecord{}
		}
		return res, nil
	})

	addValidatedTool(s, &mcp.Tool{
		Name:        "task_cancel",
		Description: "按 runId 取消目标工作区内的排队中或运行中任务，返回最新任务记录。",
	}, func(ctx context.Context, in taskCancelInput) (any, error) {
		workspace := taskWorkspace(workspace, in.WorkspacePath)
		runID := strings.TrimSpace(in.RunID)
		if runID == "" {
			return nil, rpc.InvalidParams("runId 不能为空")
		}
		return rpc.Call(ctx, c, api.TaskCancel, api.TaskCancelParams{
			RunID:         runID,
			WorkspacePath: workspace,
		})
	})

	addValidatedTool(s, &mcp.Tool{
		Name:        "task_message",
		Description: "向目标工作区内运行中 self 任务的执行会话补充纯文本指令（content），按 runId 投递。",
	}, func(ctx context.Context, in taskMessageInput) (any, error) {
		workspace := taskWorkspace(workspace, in.WorkspacePath)
		runID := strings.TrimSpace(in.RunID)
		if runID == "" {
			return nil, rpc.InvalidParams("runId 不能为空")
		}
		if strings.TrimSpace(in.Content) == "" {
			return nil, rpc.InvalidParams("content 不能为空")
		}
		if utf8.RuneCountInString(in.Content) > api.TaskMaxPromptLen {
			return nil, rpc.InvalidParams(fmt.Sprintf("content 超过 %d 字上限", api.TaskMaxPromptLen))
		}
		return rpc.Call(ctx, c, api.TaskMessage, api.TaskMessageParams{
			WorkspacePath: workspace,
			RunID:         runID,
			Content:       in.Content,
		})
	})

	addValidatedTool(s, &mcp.Tool{
		Name:        "task_answer",
		Description: "按 requestId 直接回答目标工作区内运行中 self 任务挂起的 ask_user 提问；与 task_message 不同，task_message 只投递到下一轮 Turn 的输入队列，无法唤醒正阻塞在提问卡片上的任务，task_answer 才是 ask_user 真正等待的应答通道。requestId 从 task_wait/task_get 返回的 pending[].health.question 中获取。",
	}, func(ctx context.Context, in taskAnswerInput) (any, error) {
		workspace := taskWorkspace(workspace, in.WorkspacePath)
		runID := strings.TrimSpace(in.RunID)
		if runID == "" {
			return nil, rpc.InvalidParams("runId 不能为空")
		}
		requestID := strings.TrimSpace(in.RequestID)
		if requestID == "" {
			return nil, rpc.InvalidParams("requestId 不能为空")
		}
		if strings.TrimSpace(in.Answer) == "" {
			return nil, rpc.InvalidParams("answer 不能为空")
		}
		return rpc.Call(ctx, c, api.TaskAnswer, api.TaskAnswerParams{
			WorkspacePath: workspace,
			RunID:         runID,
			RequestID:     requestID,
			Answer:        in.Answer,
		})
	})

	addValidatedTool(s, &mcp.Tool{
		Name:        "log_watch",
		Description: "独立观察当前工作区关联的日志文件，仅管理独立文件观察（不接管或控制任务进程）。首次调用传 path（可选 format、title）返回 streamId、nextSeq 与当前日志行；后续传 streamId 与 afterSeq（及可选 limit）增量续读。",
	}, func(ctx context.Context, in logWatchInput) (any, error) {
		return handleLogWatch(ctx, c, workspace, in)
	})

	addValidatedTool(s, &mcp.Tool{
		Name:        "log_unwatch",
		Description: "按 streamId 释放由 log_watch 打开的独立文件观察流，不影响任何运行中任务或其他观察流。",
	}, func(ctx context.Context, in logUnwatchInput) (any, error) {
		return handleLogUnwatch(ctx, c, workspace, in)
	})
}

func addValidatedTool[In any](s *mcp.Server, tool *mcp.Tool, fn func(context.Context, In) (any, error)) {
	mcp.AddTool(s, tool, func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, any, error) {
		if req != nil && req.Params != nil {
			if err := rejectDuplicateJSONKeys(req.Params.Arguments); err != nil {
				return mcpbridge.ToolResult(nil, err)
			}
		}
		out, err := fn(ctx, in)
		return mcpbridge.ToolResult(out, err)
	})
}

func handleTaskSubmit(ctx context.Context, c *rpc.Client, workspace string, in taskSubmitInput) (any, error) {
	// 提交沿用规划结果，旧强制选型参数一律给出明确的迁移错误。
	if legacy := legacySelectionParams(in); len(legacy) > 0 {
		return nil, rpc.InvalidParams(fmt.Sprintf(
			"提交阶段不接受 %s，请使用 userAssignment 或 agentAssignment",
			strings.Join(legacy, "、")))
	}
	hasPrompt := strings.TrimSpace(in.Prompt) != ""
	hasFile := strings.TrimSpace(in.PromptFile) != ""
	if !hasPrompt && !hasFile {
		return nil, rpc.InvalidParams("prompt 与 promptFile 至少提供一个")
	}
	if hasPrompt && hasFile {
		return nil, rpc.InvalidParams("prompt 与 promptFile 只能二选一")
	}
	if in.TimeoutSec < 0 || in.TimeoutSec > api.TaskMaxTimeoutSec {
		return nil, rpc.InvalidParams(fmt.Sprintf("timeoutSec 须在 0..%d 之间，实际为 %d", api.TaskMaxTimeoutSec, in.TimeoutSec))
	}
	if in.WaitTimeoutSec < 0 || in.WaitTimeoutSec > api.TaskMaxWaitTimeoutSec {
		return nil, rpc.InvalidParams(fmt.Sprintf("waitTimeoutSec 须在 0..%d 之间，实际为 %d", api.TaskMaxWaitTimeoutSec, in.WaitTimeoutSec))
	}
	if err := validateOptionalRequestID(in.RequestID); err != nil {
		return nil, err
	}

	scratchpad := strings.TrimSpace(in.Scratchpad)
	if scratchpad != "" && !filepath.IsAbs(scratchpad) {
		scratchpad = filepath.Join(workspace, scratchpad)
	}

	resultSchema, err := marshalOptionalObject(in.ResultSchema, api.TaskMaxResultSchemaBytes, "resultSchema")
	if err != nil {
		return nil, err
	}
	metadata, err := marshalOptionalObject(in.Metadata, api.TaskMaxMetadataBytes, "metadata")
	if err != nil {
		return nil, err
	}
	factsRaw, err := marshalOptionalObject(in.Facts, maxFactsBytes, "facts")
	if err != nil {
		return nil, err
	}
	delegationRaw, err := marshalOptionalObject(in.Delegation, maxDelegationBytes, "delegation")
	if err != nil {
		return nil, err
	}
	facts, err := decodeOptionalObject[api.TaskFacts](factsRaw, "facts")
	if err != nil {
		return nil, err
	}
	delegation, err := decodeOptionalObject[api.DelegationSnapshot](delegationRaw, "delegation")
	if err != nil {
		return nil, err
	}

	rec, err := rpc.Call(ctx, c, api.TaskSubmit, api.TaskSubmitParams{
		WorkspacePath:  workspace,
		RequestID:      in.RequestID,
		Prompt:         in.Prompt,
		PromptFile:     strings.TrimSpace(in.PromptFile),
		Title:          strings.TrimSpace(in.Title),
		TaskUID:        strings.TrimSpace(in.TaskUID),
		TaskKind:       strings.TrimSpace(in.TaskKind),
		TaskID:         strings.TrimSpace(in.TaskID),
		ParentRunID:    strings.TrimSpace(in.ParentRunID),
		UserAssignment: in.UserAssignment, AgentAssignment: in.AgentAssignment,
		Facts:        facts,
		Delegation:   delegation,
		TimeoutSec:   in.TimeoutSec,
		ListID:       strings.TrimSpace(in.ListID),
		SliceID:      strings.TrimSpace(in.SliceID),
		Scratchpad:   scratchpad,
		Metadata:     metadata,
		ResultMode:   strings.TrimSpace(in.ResultMode),
		ResultSchema: resultSchema,
	})
	if err != nil {
		return nil, err
	}
	if in.WaitTimeoutSec == 0 {
		return newTaskSubmitOutput(rec, false), nil
	}

	includeResult := true
	waitRes, err := rpc.Call(ctx, c, api.TaskWait, api.TaskWaitParams{
		WorkspacePath: workspace,
		RunID:         rec.RunID,
		Mode:          api.TaskWaitModeAll,
		TimeoutSec:    in.WaitTimeoutSec,
		IncludeResult: &includeResult,
	})
	if err != nil {
		return nil, err
	}
	if len(waitRes.Completed) > 0 {
		out := waitRes.Completed[0]
		out.Reused = rec.Reused
		return newTaskSubmitOutput(mergeSubmitDecision(out, rec), false), nil
	}
	if len(waitRes.Pending) > 0 {
		out := waitRes.Pending[0]
		out.Reused = rec.Reused
		return newTaskSubmitOutput(mergeSubmitDecision(out, rec), waitRes.TimedOut), nil
	}
	return newTaskSubmitOutput(rec, waitRes.TimedOut), nil
}

// mergeSubmitDecision 在等待返回的记录缺少选型快照时补回提交回执中的决策，
// 保证发起会话无论走提交即返回还是限时等待都能读到实际模型与理由。
func mergeSubmitDecision(waitRec, submitRec api.TaskRecord) api.TaskRecord {
	if waitRec.Decision == nil && submitRec.Decision != nil {
		waitRec.Decision = submitRec.Decision
	}
	if waitRec.SelectionMode == "" {
		waitRec.SelectionMode = submitRec.SelectionMode
	}
	if waitRec.TaskUID == "" {
		waitRec.TaskUID = submitRec.TaskUID
	}
	return waitRec
}

// legacySelectionParams 返回旧客户端仍传入的强制选型参数名，用于给出明确的迁移错误。
func legacySelectionParams(in taskSubmitInput) []string {
	var fields []string
	for _, item := range []struct{ name, value string }{
		{"executor", in.Executor},
		{"tier", in.Tier},
		{"modelSource", in.ModelSource},
		{"modelId", in.ModelID},
		{"reasoning", in.Reasoning},
		{"coord", in.Coord},
	} {
		if strings.TrimSpace(item.value) != "" {
			fields = append(fields, item.name)
		}
	}
	return fields
}

// newTaskSubmitOutput 组装提交结果，并从记录中提取服务端选型理由回显给发起会话。
func newTaskSubmitOutput(rec api.TaskRecord, timedOut bool) taskSubmitOutput {
	out := taskSubmitOutput{TaskRecord: rec, TimedOut: timedOut, SelectionMode: rec.SelectionMode}
	if rec.Decision != nil {
		if rec.Decision.SelectionMode != "" {
			out.SelectionMode = rec.Decision.SelectionMode
		}
		out.Reason = rec.Decision.Reason
	}
	return out
}

// handleTaskReview 提交结构化验收评价；参数边界在客户端先校验一遍，
// 运行归属、跨会话写入与幂等加分判定一律由服务端裁决。
func handleTaskReview(ctx context.Context, c *rpc.Client, workspace string, in taskReviewInput) (any, error) {
	runID := strings.TrimSpace(in.RunID)
	if runID == "" {
		return nil, rpc.InvalidParams("runId 不能为空")
	}
	key := strings.TrimSpace(in.IdempotencyKey)
	if key != "" {
		if err := validateOptionalRequestID(key); err != nil {
			return nil, err
		}
	}
	if utf8.RuneCountInString(in.Notes) > api.TaskMaxReviewNotesLen || utf8.RuneCountInString(in.Summary) > api.TaskMaxReviewNotesLen {
		return nil, rpc.InvalidParams(fmt.Sprintf("summary 与 notes 均不得超过 %d 字上限", api.TaskMaxReviewNotesLen))
	}
	if len(in.Criteria) > api.TaskMaxReviewCriteria {
		return nil, rpc.InvalidParams(fmt.Sprintf("criteria 条目超过 %d 条上限", api.TaskMaxReviewCriteria))
	}
	if in.RemediationRounds < 0 || in.RemediationFilesChanged < 0 || in.RemediationElapsedSec < 0 {
		return nil, rpc.InvalidParams("补救轮次、补救改动文件数与补救耗时均不能为负")
	}
	// 委派会话与 MCP 连接不得伪造用户纠正：用户纠正只能经桌面端独立入口提交。
	kind := strings.ToLower(strings.TrimSpace(in.ReviewerKind))
	if kind == "" {
		kind = api.ReviewerKindMainAgent
	}
	if kind != api.ReviewerKindMainAgent {
		return nil, rpc.InvalidParams("委派会话只能提交主 Agent 评价，用户纠正请经桌面端提交")
	}
	params := api.SelectionReviewSubmitParams{
		WorkspacePath:           workspace,
		RunID:                   runID,
		IdempotencyKey:          key,
		DeliveryStatus:          strings.TrimSpace(in.DeliveryStatus),
		Responsibility:          strings.TrimSpace(in.Responsibility),
		Remediation:             strings.TrimSpace(in.Remediation),
		RemediationRounds:       in.RemediationRounds,
		RemediationFilesChanged: in.RemediationFilesChanged,
		RemediationElapsedSec:   in.RemediationElapsedSec,
		ReviewerKind:            kind,
		Summary:                 strings.TrimSpace(in.Summary),
		Notes:                   in.Notes,
		CorrectsReviewID:        strings.TrimSpace(in.CorrectsReviewID),
		Void:                    in.Void,
		VoidReason:              strings.TrimSpace(in.VoidReason),
	}
	for _, item := range in.Criteria {
		params.Criteria = append(params.Criteria, api.ReviewCriterionResult{
			Criterion: item.Criterion, Passed: item.Passed, Evidence: item.Evidence, Note: item.Note,
		})
	}
	if ev := in.Evidence; ev != nil {
		evidence := &api.ReviewEvidence{
			BuildPassed: ev.BuildPassed, TestsPassed: ev.TestsPassed,
			FilesChanged: ev.FilesChanged, ExitCode: ev.ExitCode,
			ElapsedSec: ev.ElapsedSec, LogExcerpt: ev.LogExcerpt,
			ArtifactRefs: ev.ArtifactRefs,
		}
		for _, cmd := range ev.VerifyCommands {
			evidence.VerifyCommands = append(evidence.VerifyCommands, api.VerifyCommandEvidence{
				Cmd: cmd.Cmd, ExitCode: cmd.ExitCode, Summary: cmd.Summary,
			})
		}
		params.Evidence = evidence
	}
	return rpc.Call(ctx, c, api.TaskReviewSubmit, params)
}

func handleLogWatch(ctx context.Context, c *rpc.Client, workspace string, in logWatchInput) (any, error) {
	if in.AfterSeq < 0 {
		return nil, rpc.InvalidParams("afterSeq 不能为负数")
	}
	if in.Limit < 0 || in.Limit > maxLogWatchLimit {
		return nil, rpc.InvalidParams(fmt.Sprintf("limit 须在 0..%d 之间，实际为 %d", maxLogWatchLimit, in.Limit))
	}

	streamID := strings.TrimSpace(in.StreamID)
	rawPath := strings.TrimSpace(in.Path)
	if streamID == "" && rawPath == "" {
		return nil, rpc.InvalidParams("path 与 streamId 至少提供一个")
	}

	var normPath string
	if rawPath != "" {
		resolved := rawPath
		if !filepath.IsAbs(resolved) {
			resolved = filepath.Join(workspace, resolved)
		}
		var normErr error
		normPath, normErr = store.NormalizePath(resolved)
		if normErr != nil {
			return nil, rpc.InvalidParams(normErr.Error())
		}
		if info, statErr := os.Stat(normPath); statErr == nil && info.IsDir() {
			return nil, rpc.InvalidParams(fmt.Sprintf("path 不能是目录：%s", normPath))
		}
	}

	var (
		meta api.LogStreamMeta
		err  error
	)
	if streamID != "" {
		if rejectErr := ensureIndependentStream(ctx, c, workspace, streamID, "log_watch 仅支持独立日志观察流，不支持托管任务流"); rejectErr != nil {
			return nil, rejectErr
		}
		meta, err = rpc.Call(ctx, c, api.TaskLogsOpen, api.TaskLogsOpenParams{
			WorkspacePath: workspace,
			StreamID:      streamID,
		})
		if err != nil {
			return nil, err
		}
		if meta.RunID != "" {
			return nil, rpc.InvalidParams("log_watch 仅支持独立日志观察流，不支持托管任务流")
		}
		if normPath != "" && !strings.EqualFold(meta.Path, normPath) {
			return nil, rpc.InvalidParams("streamId 与 path 不匹配")
		}
	} else {
		meta, err = rpc.Call(ctx, c, api.TaskLogsOpen, api.TaskLogsOpenParams{
			WorkspacePath: workspace,
			Path:          normPath,
			Format:        strings.TrimSpace(in.Format),
			Title:         strings.TrimSpace(in.Title),
		})
		if err != nil {
			return nil, err
		}
		if meta.RunID != "" {
			return nil, rpc.InvalidParams("log_watch 仅支持独立日志观察流，不支持托管任务流")
		}
		// 刚打开一个已有非空文件时，后台跟随协程可能尚未完成首轮扫描，短暂等待其读入首批行。
		if meta.Status == api.LogwatchStatusWaiting && fileHasContent(meta.Path) {
			for i := 0; i < logWatchWaitAttempts; i++ {
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-time.After(logWatchWaitInterval):
				}
				refreshed, openErr := rpc.Call(ctx, c, api.TaskLogsOpen, api.TaskLogsOpenParams{
					WorkspacePath: workspace,
					StreamID:      meta.StreamID,
				})
				if openErr != nil {
					break
				}
				meta = refreshed
				if meta.Status != api.LogwatchStatusWaiting {
					break
				}
			}
		}
	}

	tail, err := rpc.Call(ctx, c, api.TaskLogsTail, api.TaskLogsTailParams{
		WorkspacePath: workspace,
		StreamID:      meta.StreamID,
		AfterSeq:      in.AfterSeq,
		Limit:         in.Limit,
	})
	if err != nil {
		return nil, err
	}
	if len(tail.Lines) > 0 {
		if refreshed, openErr := rpc.Call(ctx, c, api.TaskLogsOpen, api.TaskLogsOpenParams{
			WorkspacePath: workspace,
			StreamID:      meta.StreamID,
		}); openErr == nil {
			meta = refreshed
		}
	}
	lines := tail.Lines
	if lines == nil {
		lines = []api.LogLine{}
	}
	return logWatchOutput{
		LogStreamMeta: meta,
		Lines:         lines,
	}, nil
}

func handleLogUnwatch(ctx context.Context, c *rpc.Client, workspace string, in logUnwatchInput) (any, error) {
	streamID := strings.TrimSpace(in.StreamID)
	if streamID == "" {
		return nil, rpc.InvalidParams("streamId 不能为空")
	}
	if err := ensureIndependentStream(ctx, c, workspace, streamID, "log_unwatch 仅支持释放由 log_watch 打开的独立观察流"); err != nil {
		return nil, err
	}
	if _, err := rpc.Call(ctx, c, api.TaskLogsClose, api.TaskLogsCloseParams{
		WorkspacePath: workspace,
		StreamID:      streamID,
	}); err != nil {
		return nil, err
	}
	return logUnwatchOutput{StreamID: streamID, Closed: true}, nil
}

// ensureIndependentStream 核对当前工作区活动流中该 streamId 是否归属托管运行，避免误触任务直推流。
func ensureIndependentStream(ctx context.Context, c *rpc.Client, workspace, streamID, msg string) error {
	list, err := rpc.Call(ctx, c, api.LogwatchList, api.LogwatchListParams{WorkspacePath: workspace})
	if err != nil {
		return err
	}
	for _, item := range list.Items {
		if item.StreamID == streamID && item.RunID != "" {
			return rpc.InvalidParams(msg)
		}
	}
	return nil
}

func fileHasContent(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir() && info.Size() > 0
}

func validateOptionalRequestID(requestID string) error {
	if requestID == "" {
		return nil
	}
	if requestID != strings.TrimSpace(requestID) {
		return rpc.InvalidParams("requestId 不能包含首尾空白")
	}
	if utf8.RuneCountInString(requestID) > api.TaskMaxRequestIDLen {
		return rpc.InvalidParams(fmt.Sprintf("requestId 超过 %d 字上限", api.TaskMaxRequestIDLen))
	}
	if !requestIDRegexp.MatchString(requestID) {
		return rpc.InvalidParams("requestId 须以字母或数字开头，只含字母数字与 . _ - :")
	}
	return nil
}

func validateWaitBounds(runID string, runIDs []string, mode string, timeoutSec int) error {
	rawCount := len(runIDs)
	if strings.TrimSpace(runID) != "" {
		rawCount++
	}
	if rawCount == 0 {
		return rpc.InvalidParams("runId 与 runIds 至少提供一个")
	}
	if rawCount > api.TaskMaxWaitRunIDs {
		return rpc.InvalidParams(fmt.Sprintf("单次等待任务数不能超过 %d，实际为 %d", api.TaskMaxWaitRunIDs, rawCount))
	}
	for _, id := range runIDs {
		if strings.TrimSpace(id) == "" {
			return rpc.InvalidParams("runIds 中包含空的 runId")
		}
	}
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "", api.TaskWaitModeAll, api.TaskWaitModeAny:
	default:
		return rpc.InvalidParams(fmt.Sprintf("mode 只接受 all 或 any，实际为 %q", mode))
	}
	if timeoutSec < 0 || timeoutSec > api.TaskMaxWaitTimeoutSec {
		return rpc.InvalidParams(fmt.Sprintf("timeoutSec 须在 0..%d 之间，实际为 %d", api.TaskMaxWaitTimeoutSec, timeoutSec))
	}
	return nil
}

// decodeOptionalObject 把已编码的对象原文还原为服务端契约结构；原文为空时返回 nil。
func decodeOptionalObject[T any](raw json.RawMessage, name string) (*T, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	var out T
	if err := json.Unmarshal(trimmed, &out); err != nil {
		return nil, rpc.InvalidParams(fmt.Sprintf("%s 解析失败: %v", name, err))
	}
	return &out, nil
}

func marshalOptionalObject(obj map[string]any, maxBytes int, name string) (json.RawMessage, error) {
	if obj == nil {
		return nil, nil
	}
	raw, err := json.Marshal(obj)
	if err != nil {
		return nil, rpc.InvalidParams(fmt.Sprintf("%s 编码失败: %v", name, err))
	}
	if len(raw) > maxBytes {
		return nil, rpc.InvalidParams(fmt.Sprintf("%s 超过 %d 字节上限", name, maxBytes))
	}
	return raw, nil
}

// rejectDuplicateJSONKeys 拒绝 JSON 对象中的重复键以及顶层对象的大小写碰撞键，
// 避免标准库后键覆盖前键导致的重复参数绕过。
func rejectDuplicateJSONKeys(raw json.RawMessage) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	if err := checkJSONValueKeys(dec, true); err != nil {
		return rpc.InvalidParams(err.Error())
	}
	if _, err := dec.Token(); err != io.EOF {
		return rpc.InvalidParams("参数 JSON 存在多余尾随内容")
	}
	return nil
}

func checkJSONValueKeys(dec *json.Decoder, topLevel bool) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := make(map[string]struct{})
		var folded map[string]string
		if topLevel {
			folded = make(map[string]string)
		}
		for dec.More() {
			keyTok, kErr := dec.Token()
			if kErr != nil {
				return kErr
			}
			key, ok := keyTok.(string)
			if !ok {
				return fmt.Errorf("JSON 对象键必须为字符串")
			}
			if _, exists := seen[key]; exists {
				return fmt.Errorf("存在重复参数 %q", key)
			}
			seen[key] = struct{}{}
			if topLevel {
				low := strings.ToLower(key)
				if prev, exists := folded[low]; exists {
					return fmt.Errorf("存在大小写冲突的重复参数 %q 与 %q", prev, key)
				}
				folded[low] = key
			}
			if err := checkJSONValueKeys(dec, false); err != nil {
				return err
			}
		}
		if _, err := dec.Token(); err != nil {
			return err
		}
	case '[':
		for dec.More() {
			if err := checkJSONValueKeys(dec, false); err != nil {
				return err
			}
		}
		if _, err := dec.Token(); err != nil {
			return err
		}
	}
	return nil
}

// 每次调用单独解析目标，避免并行委派到不同项目时互相改变默认工作区。
func taskWorkspace(base, target string) string {
	target = strings.TrimSpace(target)
	if target == "" {
		return base
	}
	if filepath.IsAbs(target) {
		return filepath.Clean(target)
	}
	return filepath.Join(base, target)
}
