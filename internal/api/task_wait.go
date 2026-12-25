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
	// TaskDefaultStallTimeoutSec 是 task.wait 默认的静默卡死探测阈值（秒，5 分钟）。
	TaskDefaultStallTimeoutSec = 300

	// 任务健康探针状态取值，用于 task.wait 提前汇报异常与疑似卡死诊断。
	TaskHealthActive       = "active"
	TaskHealthQueued       = "queued"
	TaskHealthStalled      = "stalled"
	TaskHealthWaitingInput = "waiting_input"
	TaskHealthOrphaned     = "orphaned"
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
	// StallTimeoutSec 是静默卡死探测阈值（秒）；nil 取默认 300 秒，0 表示关闭静默探测（仍检测等待人工与失联）。
	StallTimeoutSec *int `json:"stallTimeoutSec,omitempty"`
	// IncludeResult 控制已完成记录是否附带结果文件原文；nil 或 true 时附带，false 时省略。
	IncludeResult *bool `json:"includeResult,omitempty"`
}

// TaskHealth 描述一条活动任务的实时活性诊断，供 task.wait 在检测到卡死、阻塞或失联时返回给主 Agent。
type TaskHealth struct {
	// State 取 active、queued、stalled、waiting_input 或 orphaned。
	State string `json:"state"`
	// Phase 描述内部执行阶段（如 self 的 llm_requesting / llm_streaming / tool_running / waiting_approval / waiting_question，或 external 的 running）。
	Phase string `json:"phase,omitempty"`
	// IdleSec 是距离最近一次输出或会话活动的秒数。
	IdleSec int `json:"idleSec"`
	// ProcessAlive 表示外部执行器进程树是否存活；self 或尚未探测时为 nil。
	ProcessAlive *bool `json:"processAlive,omitempty"`
	// CPUActive 表示静默复核采样期间进程树是否仍在消耗 CPU；未触发复核时为 nil。
	CPUActive *bool `json:"cpuActive,omitempty"`
	// LastLogSnippet 是最近一条日志或事件摘要。
	LastLogSnippet string `json:"lastLogSnippet,omitempty"`
	// Detail 是人类可读的诊断说明。
	Detail string `json:"detail,omitempty"`
	// Question 在 Phase 为 waiting_question 时携带挂起提问的原文、选项与 requestId，
	// 供主 Agent 直接判断并调用 task.answer 回答，无需打开桌面端提问卡片。
	Question *QuestionRequest `json:"question,omitempty"`
}

// TaskWaitResult 是 task.wait 的返回结果，明确区分已完成和未完成集合。
type TaskWaitResult struct {
	Mode      string       `json:"mode"`
	Completed []TaskRecord `json:"completed"`
	Pending   []TaskRecord `json:"pending"`
	// TimedOut 为 true 表示达到 timeoutSec 限时时尚未满足等待条件，此时 Pending 仍非空。
	TimedOut bool `json:"timedOut"`
	// Stalled 为 true 表示探测到待等任务出现疑似卡死、等待人工介入或句柄失联而提前返回（不会取消目标任务）。
	Stalled bool `json:"stalled,omitempty"`
	// ProbeReason 在 Stalled 为 true 时给出触发提前返回的原因（stalled、waiting_input 或 orphaned）。
	ProbeReason string `json:"probeReason,omitempty"`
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
