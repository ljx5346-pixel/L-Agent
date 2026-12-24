package api

// 任务日志观测：按 runId 关联托管运行的内存直推流，或按路径独立跟随日志文件。
// 两种方式都返回同一条 LogStreamMeta，客户端以 nextSeq / afterSeq 衔接历史与实时推送。

var (
	// TaskLogsOpen 打开或复用一条任务日志流：runId 非空时复用托管运行的直推流，否则按 path 独立跟随。
	TaskLogsOpen = Method[TaskLogsOpenParams, LogStreamMeta]{"task.logs.open"}
	// TaskLogsTail 按序号增量读取日志行，限定到请求指定的工作区。
	TaskLogsTail = Method[TaskLogsTailParams, LogwatchTailResult]{"task.logs.tail"}
	// TaskLogsClose 关闭订阅并释放跟随流；不终止关联的托管进程。
	TaskLogsClose = Method[TaskLogsCloseParams, Empty]{"task.logs.close"}
)

// TaskLogsOpenParams 是 task.logs.open 的参数：runId 与 path 二选一，runId 优先。
type TaskLogsOpenParams struct {
	// WorkspacePath 是已绑定的工作目录，服务端据此校验 runId 的归属并给流打上工作区标记。
	WorkspacePath string `json:"workspacePath"`
	// StreamID 非空时直接返回该已登记流的元数据，用于断线后按原流重新订阅、衔接历史序号。
	StreamID string `json:"streamId,omitempty"`
	// RunID 关联一条下发运行；提供时复用其托管直推流，不另起文件跟随。
	RunID string `json:"runId,omitempty"`
	// Path 是独立跟随的日志文件路径，目标文件可以尚未创建。
	Path string `json:"path,omitempty"`
	// Format 是日志格式，取值同 logwatch.open；为空按 auto 处理。
	Format string `json:"format,omitempty"`
	// Title 是展示标题，为空时取文件名。
	Title string `json:"title,omitempty"`
}

// TaskLogsTailParams 是 task.logs.tail 的参数：streamId 与 runId 二选一，streamId 优先。
type TaskLogsTailParams struct {
	WorkspacePath string `json:"workspacePath"`
	StreamID      string `json:"streamId,omitempty"`
	RunID         string `json:"runId,omitempty"`
	// AfterSeq 只返回序号大于它的行；为 0 时从缓冲区最早一行开始。
	AfterSeq int64 `json:"afterSeq"`
	// Limit 限制返回行数，非正数时由服务端取默认上限。
	Limit int `json:"limit"`
}

// TaskLogsCloseParams 是 task.logs.close 的参数：只释放订阅，不取消托管运行。
type TaskLogsCloseParams struct {
	WorkspacePath string `json:"workspacePath"`
	// StreamID 与 RunID 二选一，StreamID 优先。
	StreamID string `json:"streamId,omitempty"`
	RunID    string `json:"runId,omitempty"`
}

// LogLineDetail 是日志行附带的结构化信息，只包含原始事件真实给出的字段，缺失即省略。
type LogLineDetail struct {
	// Command 是工具调用的原始命令。
	Command string `json:"command,omitempty"`
	// Output 是工具输出的原始文本。
	Output string `json:"output,omitempty"`
	// ExitCode 是命令退出码；来源未提供时为 nil。
	ExitCode *int `json:"exitCode,omitempty"`
	// Files 是确有依据的目标或变更文件路径，不推断来源未提及的路径。
	Files []string `json:"files,omitempty"`
	// Patch 是来源事件自带的补丁文本；只有路径的事件不生成补丁。
	Patch string `json:"patch,omitempty"`
	// DurationMs 是来源事件报告的耗时毫秒；缺失时为 nil，不填零。
	DurationMs *int64 `json:"durationMs,omitempty"`
	// Usage 是来源事件报告的 Token 用量。
	Usage *LogTokenUsage `json:"usage,omitempty"`
}

// LogTokenUsage 是日志行附带的 Token 用量，未提供的字段省略。
type LogTokenUsage struct {
	InputTokens      int64 `json:"inputTokens,omitempty"`
	OutputTokens     int64 `json:"outputTokens,omitempty"`
	CacheReadTokens  int64 `json:"cacheReadTokens,omitempty"`
	CacheWriteTokens int64 `json:"cacheWriteTokens,omitempty"`
	ReasoningTokens  int64 `json:"reasoningTokens,omitempty"`
	TotalTokens      int64 `json:"totalTokens,omitempty"`
}
