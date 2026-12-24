package api

// 任务等待模式与参数边界，供 RPC、原生工具与只读 CLI 共用。
const (
	// TaskWaitModeAll 等待目标集合中全部任务进入终态。
	TaskWaitModeAll = "all"
	// TaskWaitModeAny 等待目标集合中任意一条任务进入终态即返回，同时带回此刻已全部完成的集合。
	TaskWaitModeAny = "any"

	// TaskMaxWaitRunIDs 是单次等待允许传入的最大任务数，避免无界集合。
	TaskMaxWaitRunIDs = 100
	// TaskMaxWaitTimeoutSec 是单次等待限时的最大秒数。
	TaskMaxWaitTimeoutSec = 86400
)

var (
	// TaskWait 等待单条或多条任务进入终态，支持 any、all 及限时返回；取消等待不取消目标任务。
	TaskWait = Method[TaskWaitParams, TaskWaitResult]{"task.wait"}
	// TaskCatalog 返回当前可用的执行器目录、档位与模型选项，供会话与外部主 Agent 下发前查询。
	TaskCatalog = Method[Empty, TaskCatalogResult]{"task.catalog"}
)

// TaskWaitParams 是 task.wait 的入参。
// WorkspacePath 必填并由服务端核对归属；RunID 与 RunIDs 至少提供一个，合并去重后等待。
type TaskWaitParams struct {
	// WorkspacePath 是已绑定的工作目录，服务端逐条校验目标 runId 归属，拒绝跨工作区等待。
	WorkspacePath string `json:"workspacePath"`
	// RunID 是单条等待的快捷写法，与 RunIDs 合并去重。
	RunID string `json:"runId,omitempty"`
	// RunIDs 是批量等待的任务运行标识集合。
	RunIDs []string `json:"runIds,omitempty"`
	// Mode 取 all（默认）或 any；单条任务时两者语义等价。
	Mode string `json:"mode,omitempty"`
	// TimeoutSec 是等待限时（秒）；0 表示不额外设限时，等待直到满足条件或调用上下文取消。
	TimeoutSec int `json:"timeoutSec,omitempty"`
	// IncludeResult 控制已完成记录是否附带结果文件原文；nil 或 true 时附带，false 时省略。
	IncludeResult *bool `json:"includeResult,omitempty"`
}

// TaskWaitResult 是 task.wait 的返回结果，明确区分已完成和未完成集合。
type TaskWaitResult struct {
	Mode      string       `json:"mode"`
	Completed []TaskRecord `json:"completed"`
	Pending   []TaskRecord `json:"pending"`
	// TimedOut 为 true 表示达到 timeoutSec 限时时尚未满足等待条件，此时 Pending 仍非空。
	TimedOut bool `json:"timedOut"`
}

// TaskExecutorCatalogItem 描述一个可供下发的执行器条目（含内置 self 与外部模板）。
type TaskExecutorCatalogItem struct {
	Name           string `json:"name"`
	Kind           string `json:"kind"`
	Command        string `json:"command,omitempty"`
	PromptMode     string `json:"promptMode,omitempty"`
	LogFormat      string `json:"logFormat,omitempty"`
	ResultMode     string `json:"resultMode,omitempty"`
	RequireSchema  bool   `json:"requireSchema"`
	WSL            bool   `json:"wsl"`
	IdleTimeoutSec int    `json:"idleTimeoutSec"`
}

// TaskCatalogResult 是 task.catalog 的返回结果。
type TaskCatalogResult struct {
	DefaultExecutor   string                    `json:"defaultExecutor"`
	DefaultTier       string                    `json:"defaultTier"`
	DefaultTimeoutSec int                       `json:"defaultTimeoutSec"`
	MaxConcurrent     int                       `json:"maxConcurrent"`
	ResultModes       []string                  `json:"resultModes"`
	Executors         []TaskExecutorCatalogItem `json:"executors"`
	Tiers             []TierInfo                `json:"tiers"`
	Models            SessionModelsResult       `json:"models"`
}
