package api

// 本地设计工作台运行时 RPC 错误码，紧接 design.go 中的 -32070/-32071。
const (
	ErrDesignRuntimeUnavailable = -32072
	ErrDesignBuildFailed        = -32073
	ErrDesignEnvUnavailable     = -32074
)

// 本地设计工作台运行时状态取值。
const (
	DesignRuntimeIdle      = "idle"
	DesignRuntimePreparing = "preparing"
	DesignRuntimeStarting  = "starting"
	DesignRuntimeReady     = "ready"
	DesignRuntimeBuilding  = "building"
	DesignRuntimeError     = "error"
	DesignRuntimeStopped   = "stopped"
)

// 本地设计工作台运行时事件主题。
const (
	TopicDesignRuntimeStatus      = "design.runtime.status"
	TopicDesignRuntimeHMR         = "design.runtime.hmr"
	TopicDesignRuntimeBuild       = "design.runtime.build"
	TopicDesignRuntimeDiagnostics = "design.runtime.diagnostics"
)

// 本地设计工作台运行时 RPC 方法描述符。
var (
	DesignRuntimeOpen        = Method[DesignRuntimeOpenParams, DesignRuntimeOpenResult]{"design.runtime.open"}
	DesignRuntimeClose       = Method[DesignRuntimeCloseParams, DesignRuntimeStatusResult]{"design.runtime.close"}
	DesignRuntimeStatus      = Method[DesignRuntimeStatusParams, DesignRuntimeStatusResult]{"design.runtime.status"}
	DesignRuntimeBuild       = Method[DesignRuntimeBuildParams, DesignRuntimeBuildResult]{"design.runtime.build"}
	DesignRuntimeDiagnostics = Method[DesignRuntimeDiagnosticsParams, DesignRuntimeDiagnosticsResult]{"design.runtime.diagnostics"}
)

// DesignRuntimeOpenParams 是 design.runtime.open 的参数：自动落模板、准备环境、分配回环端口并获取租约。
type DesignRuntimeOpenParams struct {
	WorkspacePath  string   `json:"workspacePath"`
	ID             string   `json:"id"`
	LeaseOwner     string   `json:"leaseOwner,omitempty"`
	AllowedOrigins []string `json:"allowedOrigins,omitempty"`
	Offline        bool     `json:"offline,omitempty"`
	// Async 为 true 时先返回已有静态产物与租约，后台继续准备环境与启动开发服务器。
	Async bool `json:"async,omitempty"`
}

// DesignRuntimeOpenResult 返回打开后的租约 ID 与当前运行状态快照。
type DesignRuntimeOpenResult struct {
	LeaseID string `json:"leaseId"`
	DesignRuntimeStatusResult
}

// DesignRuntimeCloseParams 是 design.runtime.close 的参数：释放租约，最后一个租约退出后回收进程树。
type DesignRuntimeCloseParams struct {
	WorkspacePath string `json:"workspacePath,omitempty"`
	ID            string `json:"id,omitempty"`
	LeaseID       string `json:"leaseId,omitempty"`
	// Immediate 为 true 且租约归零时立即回收进程树，不等待空闲延迟。
	Immediate bool `json:"immediate,omitempty"`
}

// DesignRuntimeStatusParams 是 design.runtime.status 的参数。
type DesignRuntimeStatusParams struct {
	WorkspacePath string `json:"workspacePath"`
	ID            string `json:"id"`
}

// DesignRuntimeBuildParams 是 design.runtime.build 的参数：在暂存目录构建离线静态产物并原子替换 dist。
type DesignRuntimeBuildParams struct {
	WorkspacePath string `json:"workspacePath"`
	ID            string `json:"id"`
	Offline       bool   `json:"offline,omitempty"`
	// Sourcemap 默认 false，生产构建默认关闭 sourcemap。
	Sourcemap bool `json:"sourcemap,omitempty"`
}

// DesignRuntimeDiagnosticsParams 是 design.runtime.diagnostics 的参数。
type DesignRuntimeDiagnosticsParams struct {
	WorkspacePath string `json:"workspacePath"`
	ID            string `json:"id"`
}

// DesignRuntimeEnvIssue 描述运行环境准备缺项及是否可由调用方重试。
type DesignRuntimeEnvIssue struct {
	Kind    string `json:"kind"`
	Message string `json:"message"`
	Retry   bool   `json:"retry"`
}

// DesignRuntimeDiagnostic 描述一条可定位的编译、转换、构建或进程诊断信息。
type DesignRuntimeDiagnostic struct {
	Phase      string `json:"phase"`
	Code       string `json:"code,omitempty"`
	Message    string `json:"message"`
	File       string `json:"file,omitempty"`
	Line       int    `json:"line,omitempty"`
	Column     int    `json:"column,omitempty"`
	Frame      string `json:"frame,omitempty"`
	Generation int64  `json:"generation,omitempty"`
	Timestamp  int64  `json:"timestamp"`
}

// DesignRuntimeBuildInfo 记录最近一次成功或失败的构建摘要。
type DesignRuntimeBuildInfo struct {
	Generation int64    `json:"generation"`
	Success    bool     `json:"success"`
	DurationMs int64    `json:"durationMs"`
	Files      []string `json:"files,omitempty"`
	ArtifactDir string  `json:"artifactDir,omitempty"`
	FinishedAt int64    `json:"finishedAt"`
	Error      string   `json:"error,omitempty"`
}

// DesignRuntimeStatusResult 描述单个设计稿当前的运行状态、开发地址、产物代次与诊断摘要。
type DesignRuntimeStatusResult struct {
	ID                 string                    `json:"id"`
	WorkspacePath      string                    `json:"workspacePath"`
	Dir                string                    `json:"dir"`
	Framework          string                    `json:"framework"`
	AdaptMode          string                    `json:"adaptMode"`
	Adapted            bool                      `json:"adapted"`
	Status             string                    `json:"status"`
	DevURL             string                    `json:"devUrl,omitempty"`
	Host               string                    `json:"host,omitempty"`
	Port               int                       `json:"port,omitempty"`
	SourceGeneration   int64                     `json:"sourceGeneration"`
	ArtifactGeneration int64                     `json:"artifactGeneration"`
	HasArtifact        bool                      `json:"hasArtifact"`
	ArtifactDir        string                    `json:"artifactDir,omitempty"`
	// ArtifactStale 为 true 表示当前源码尚未成功替换最近一次静态产物（正在构建或编译报错）。
	ArtifactStale bool                      `json:"artifactStale"`
	LeaseCount    int                       `json:"leaseCount"`
	EnvIssue      *DesignRuntimeEnvIssue    `json:"envIssue,omitempty"`
	Diagnostics   []DesignRuntimeDiagnostic `json:"diagnostics"`
	LastBuild     *DesignRuntimeBuildInfo   `json:"lastBuild,omitempty"`
	UpdatedAt     int64                     `json:"updatedAt"`
}

// DesignRuntimeBuildResult 是显式构建的返回结果。
type DesignRuntimeBuildResult struct {
	ID                 string                    `json:"id"`
	WorkspacePath      string                    `json:"workspacePath"`
	Success            bool                      `json:"success"`
	SourceGeneration   int64                     `json:"sourceGeneration"`
	ArtifactGeneration int64                     `json:"artifactGeneration"`
	HasArtifact        bool                      `json:"hasArtifact"`
	ArtifactDir        string                    `json:"artifactDir,omitempty"`
	ArtifactStale      bool                      `json:"artifactStale"`
	DurationMs         int64                     `json:"durationMs"`
	Files              []string                  `json:"files,omitempty"`
	EnvIssue           *DesignRuntimeEnvIssue    `json:"envIssue,omitempty"`
	Diagnostics        []DesignRuntimeDiagnostic `json:"diagnostics"`
}

// DesignRuntimeLogEntry 记录最近一段驱动日志，供排障使用。
type DesignRuntimeLogEntry struct {
	Level     string `json:"level"`
	Message   string `json:"message"`
	Timestamp int64  `json:"timestamp"`
}

// DesignRuntimeDiagnosticsResult 返回稿件当前的诊断列表、产物状态与近期日志。
type DesignRuntimeDiagnosticsResult struct {
	ID                 string                    `json:"id"`
	WorkspacePath      string                    `json:"workspacePath"`
	Status             string                    `json:"status"`
	SourceGeneration   int64                     `json:"sourceGeneration"`
	ArtifactGeneration int64                     `json:"artifactGeneration"`
	HasArtifact        bool                      `json:"hasArtifact"`
	ArtifactDir        string                    `json:"artifactDir,omitempty"`
	ArtifactStale      bool                      `json:"artifactStale"`
	EnvIssue           *DesignRuntimeEnvIssue    `json:"envIssue,omitempty"`
	Diagnostics        []DesignRuntimeDiagnostic `json:"diagnostics"`
	RecentLogs         []DesignRuntimeLogEntry   `json:"recentLogs"`
}

// DesignRuntimeHMREvent 是 design.runtime.hmr 事件的负载。
type DesignRuntimeHMREvent struct {
	ID               string   `json:"id"`
	WorkspacePath    string   `json:"workspacePath"`
	Event            string   `json:"event"`
	Files            []string `json:"files,omitempty"`
	SourceGeneration int64    `json:"sourceGeneration"`
	Timestamp        int64    `json:"timestamp"`
}

// DesignRuntimeBuildEvent 是 design.runtime.build 事件的负载。
type DesignRuntimeBuildEvent struct {
	ID                 string                    `json:"id"`
	WorkspacePath      string                    `json:"workspacePath"`
	Success            bool                      `json:"success"`
	SourceGeneration   int64                     `json:"sourceGeneration"`
	ArtifactGeneration int64                     `json:"artifactGeneration"`
	HasArtifact        bool                      `json:"hasArtifact"`
	ArtifactDir        string                    `json:"artifactDir,omitempty"`
	ArtifactStale      bool                      `json:"artifactStale"`
	DurationMs         int64                     `json:"durationMs"`
	Files              []string                  `json:"files,omitempty"`
	Diagnostics        []DesignRuntimeDiagnostic `json:"diagnostics"`
	Timestamp          int64                     `json:"timestamp"`
}
