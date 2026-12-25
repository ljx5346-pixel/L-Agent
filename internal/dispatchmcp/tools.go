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
)

var requestIDRegexp = regexp.MustCompile(api.TaskRequestIDPattern)

type emptyInput struct{}

type taskSubmitInput struct {
	Prompt         string         `json:"prompt,omitempty" jsonschema:"任务提示词正文（原样传递），与 promptFile 二选一"`
	PromptFile     string         `json:"promptFile,omitempty" jsonschema:"任务提示词文件路径（相对当前工作区或绝对路径），与 prompt 二选一"`
	Title          string         `json:"title,omitempty" jsonschema:"可选任务标题，省略时从切片描述或提示词首行生成"`
	Executor       string         `json:"executor,omitempty" jsonschema:"执行器模板名（如 self、claude、codex、agy、agy-wsl、kimi），省略按 self 处理"`
	Tier           string         `json:"tier,omitempty" jsonschema:"模型档位简称，与 modelSource/modelId 二选一，省略取默认档位"`
	ModelSource    string         `json:"modelSource,omitempty" jsonschema:"self 显式模型来源：aggregate、provider 或 official，须与 modelId 同时提供"`
	ModelID        string         `json:"modelId,omitempty" jsonschema:"self 显式模型标识或外部执行器默认模型名"`
	Reasoning      string         `json:"reasoning,omitempty" jsonschema:"推理强度：low、medium、high 或 max"`
	Coord          string         `json:"coord,omitempty" jsonschema:"外部执行器整段执行坐标参数"`
	ListID         string         `json:"listId,omitempty" jsonschema:"可选切片清单编号，须与 sliceId 同时提供或同时省略"`
	SliceID        string         `json:"sliceId,omitempty" jsonschema:"可选切片编号，须与 listId 同时提供或同时省略"`
	Scratchpad     string         `json:"scratchpad,omitempty" jsonschema:"可选日志与结果落盘目录（相对当前工作区或绝对路径）"`
	TimeoutSec     int            `json:"timeoutSec,omitempty" jsonschema:"任务空闲超时秒数（0..86400），0 或省略使用默认超时"`
	RequestID      string         `json:"requestId,omitempty" jsonschema:"幂等请求键（以字母数字开头，仅含字母数字及 . _ - :）；断线后用原 requestId 重试可取回同一运行"`
	ResultMode     string         `json:"resultMode,omitempty" jsonschema:"结果约束模式：text（默认）、dev-pro 或 json_schema"`
	ResultSchema   map[string]any `json:"resultSchema,omitempty" jsonschema:"resultMode 为 json_schema 时的自定义 JSON Schema 对象"`
	Metadata       map[string]any `json:"metadata,omitempty" jsonschema:"可选业务元数据对象"`
	WaitTimeoutSec int            `json:"waitTimeoutSec,omitempty" jsonschema:"可选提交后限时等待秒数（0..86400）；0 或省略则提交即返回，大于 0 则提交后最多等待该秒数并返回结果"`
}

type taskSubmitOutput struct {
	api.TaskRecord
	TimedOut bool `json:"timedOut,omitempty"`
}

type taskGetInput struct {
	RunID         string `json:"runId" jsonschema:"任务运行标识 runId"`
	IncludeResult *bool  `json:"includeResult,omitempty" jsonschema:"是否附带结果文件原文，默认 true"`
}

type taskListInput struct {
	Status    string `json:"status,omitempty" jsonschema:"按状态过滤：queued、running、done、failed、timeout 或 cancelled"`
	RequestID string `json:"requestId,omitempty" jsonschema:"按请求幂等键 requestId 过滤"`
	Offset    int    `json:"offset,omitempty" jsonschema:"分页偏移量（0..100000）"`
	Limit     int    `json:"limit,omitempty" jsonschema:"每页返回条数（1..200，0 或省略时默认 50）"`
}

type taskWaitInput struct {
	RunID           string   `json:"runId,omitempty" jsonschema:"单条等待的任务 runId，可与 runIds 合并"`
	RunIDs          []string `json:"runIds,omitempty" jsonschema:"批量等待的任务 runId 列表（最多 100 条）"`
	Mode            string   `json:"mode,omitempty" jsonschema:"等待模式：all（默认，全部完成）或 any（任意一条完成即返回）"`
	TimeoutSec      int      `json:"timeoutSec,omitempty" jsonschema:"等待限时秒数（0..86400）；0 或省略表示等待直到满足条件或调用取消"`
	StallTimeoutSec *int     `json:"stallTimeoutSec,omitempty" jsonschema:"静默卡死探测阈值秒数（0..86400）；省略默认 300 秒（5 分钟，外部执行器会复核进程存活与 CPU 活跃度），0 表示关闭静默探测"`
	IncludeResult   *bool    `json:"includeResult,omitempty" jsonschema:"已完成记录是否附带结果文件原文，默认 true"`
}

type taskCancelInput struct {
	RunID string `json:"runId" jsonschema:"要取消的任务 runId"`
}

type taskMessageInput struct {
	RunID   string `json:"runId" jsonschema:"运行中 self 任务的 runId"`
	Content string `json:"content" jsonschema:"补充给执行会话的纯文本指令"`
}

type taskAnswerInput struct {
	RunID     string `json:"runId" jsonschema:"运行中 self 任务的 runId"`
	RequestID string `json:"requestId" jsonschema:"待回答的提问请求标识，取自 task_wait/task_get 返回的 pending[].health.question.requestId"`
	Answer    string `json:"answer" jsonschema:"回填给 ask_user 的回答正文；提问带 options 时建议原样填入其中一项"`
}

type logWatchInput struct {
	Path     string `json:"path,omitempty" jsonschema:"待独立观察的日志文件路径（相对当前工作区或绝对路径），与 streamId 至少提供一个"`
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
		Name:        "task_submit",
		Description: "向当前绑定工作区下发任务，返回含 runId、requestId 与 reused 的结构化记录。prompt 与 promptFile 二选一（原样传递）；可选 executor、tier 或 modelSource/modelId、reasoning、coord、listId/sliceId、scratchpad、timeoutSec、resultMode/resultSchema、metadata；提供 requestId 可在断线后取回同一运行而不重投；waitTimeoutSec 为 0 或省略时提交即返回，大于 0 时提交后限时等待并在 timedOut 中标明是否超时。",
	}, func(ctx context.Context, in taskSubmitInput) (any, error) {
		return handleTaskSubmit(ctx, c, workspace, in)
	})

	addValidatedTool(s, &mcp.Tool{
		Name:        "task_get",
		Description: "按 runId 查询当前绑定工作区内的任务状态与结果，includeResult 控制是否附带结果原文（默认 true）。",
	}, func(ctx context.Context, in taskGetInput) (any, error) {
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
		Description: "分页列出当前绑定工作区内的任务，支持按 status、requestId 过滤以及 offset、limit 分页。",
	}, func(ctx context.Context, in taskListInput) (any, error) {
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
		Description: "挂起等待当前绑定工作区内的单条或多条任务（runId 或 runIds）进入终态，不阻塞其他查询或取消调用；mode 取 all（默认）或 any，timeoutSec 限时等待，includeResult 控制是否附带结果原文（默认 true）。内置活性探测：若 self 任务等待人工审批/提问、流式僵死，或外部执行器（含 agy-wsl）连续 stallTimeoutSec（默认 300 秒）无输出且进程已死或 CPU 无活跃，将提前返回 stalled=true、probeReason 与 pending[].health 诊断信息（不会自动取消目标任务）。",
	}, func(ctx context.Context, in taskWaitInput) (any, error) {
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
		Description: "按 runId 取消当前绑定工作区内的排队中或运行中任务，返回最新任务记录。",
	}, func(ctx context.Context, in taskCancelInput) (any, error) {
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
		Description: "向当前绑定工作区内运行中 self 任务的执行会话补充纯文本指令（content），按 runId 投递。",
	}, func(ctx context.Context, in taskMessageInput) (any, error) {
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
		Description: "按 requestId 直接回答当前绑定工作区内运行中 self 任务挂起的 ask_user 提问；与 task_message 不同，task_message 只投递到下一轮 Turn 的输入队列，无法唤醒正阻塞在提问卡片上的任务，task_answer 才是 ask_user 真正等待的应答通道。requestId 从 task_wait/task_get 返回的 pending[].health.question 中获取。",
	}, func(ctx context.Context, in taskAnswerInput) (any, error) {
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

	rec, err := rpc.Call(ctx, c, api.TaskSubmit, api.TaskSubmitParams{
		WorkspacePath: workspace,
		RequestID:     in.RequestID,
		Prompt:        in.Prompt,
		PromptFile:    strings.TrimSpace(in.PromptFile),
		Title:         strings.TrimSpace(in.Title),
		Executor:      strings.TrimSpace(in.Executor),
		Tier:          strings.TrimSpace(in.Tier),
		Coord:         strings.TrimSpace(in.Coord),
		TimeoutSec:    in.TimeoutSec,
		ListID:        strings.TrimSpace(in.ListID),
		SliceID:       strings.TrimSpace(in.SliceID),
		Scratchpad:    scratchpad,
		Metadata:      metadata,
		ModelSource:   strings.TrimSpace(in.ModelSource),
		ModelID:       strings.TrimSpace(in.ModelID),
		Reasoning:     strings.TrimSpace(in.Reasoning),
		ResultMode:    strings.TrimSpace(in.ResultMode),
		ResultSchema:  resultSchema,
	})
	if err != nil {
		return nil, err
	}
	if in.WaitTimeoutSec == 0 {
		return taskSubmitOutput{TaskRecord: rec}, nil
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
		return taskSubmitOutput{TaskRecord: out}, nil
	}
	if len(waitRes.Pending) > 0 {
		out := waitRes.Pending[0]
		out.Reused = rec.Reused
		return taskSubmitOutput{TaskRecord: out, TimedOut: waitRes.TimedOut}, nil
	}
	return taskSubmitOutput{TaskRecord: rec, TimedOut: waitRes.TimedOut}, nil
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
