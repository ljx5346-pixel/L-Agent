// Package runtime 托管本地设计工作台的 Vite 驱动子进程、源码代次监视、自动稳定构建、
// 原子产物替换、租约管理与错误恢复。子进程沿用 internal/term 的进程树托管思路，
// 以普通受管子进程加 Windows Job Object（或非 Windows 进程组）确保退出无残留。
package runtime

import (
	"errors"
	"log/slog"
	"time"
)

// 运行时状态取值，与 api.DesignRuntime* 保持一致。
const (
	StatusIdle      = "idle"
	StatusPreparing = "preparing"
	StatusStarting  = "starting"
	StatusReady     = "ready"
	StatusBuilding  = "building"
	StatusError     = "error"
	StatusStopped   = "stopped"
)

// 默认参数。
const (
	DefaultIdleReleaseDelay = 15 * time.Second
	DefaultBuildDebounce    = 350 * time.Millisecond
	DefaultWatchInterval    = 200 * time.Millisecond
	DefaultStartTimeout     = 45 * time.Second
	DefaultBuildTimeout     = 2 * time.Minute
	defaultGracefulStopWait = 800 * time.Millisecond
	defaultMaxAutoRestarts  = 3
	defaultRestartWindow    = 60 * time.Second
	defaultMaxRecentLogs    = 100
)

// 哨兵错误；daemon 层按 errors.Is 映射为 RPC 错误码。
var (
	ErrClosed         = errors.New("design/runtime: 运行时管理器已关闭")
	ErrNotRunning     = errors.New("design/runtime: 稿件运行实例未启动")
	ErrEnvUnavailable = errors.New("design/runtime: 运行环境不可用")
	ErrBuildFailed    = errors.New("design/runtime: 静态构建失败")
	ErrStartFailed    = errors.New("design/runtime: 启动设计驱动失败")
	ErrInvalidParam   = errors.New("design/runtime: 参数非法")
)

// EnvIssue 描述环境准备缺项及是否可重试。
type EnvIssue struct {
	Kind    string
	Message string
	Retry   bool
}

// Diagnostic 描述一条可定位的编译、转换、构建、环境或进程诊断信息。
type Diagnostic struct {
	Phase      string
	Code       string
	Message    string
	File       string
	Line       int
	Column     int
	Frame      string
	Generation int64
	Timestamp  int64
}

// BuildInfo 描述最近一次构建的摘要。
type BuildInfo struct {
	Generation  int64
	Success     bool
	DurationMs  int64
	Files       []string
	ArtifactDir string
	FinishedAt  int64
	Error       string
}

// LogEntry 描述一条受限缓冲内的驱动日志。
type LogEntry struct {
	Level     string
	Message   string
	Timestamp int64
}

// Status 描述单个稿件当前的运行状态快照。
type Status struct {
	ID                 string
	WorkspacePath      string
	Dir                string
	Framework          string
	AdaptMode          string
	Adapted            bool
	Status             string
	DevURL             string
	Host               string
	Port               int
	SourceGeneration   int64
	ArtifactGeneration int64
	HasArtifact        bool
	ArtifactDir        string
	ArtifactStale      bool
	LeaseCount         int
	EnvIssue           *EnvIssue
	Diagnostics        []Diagnostic
	LastBuild          *BuildInfo
	UpdatedAt          int64
}

// OpenResult 是打开稿件运行时返回的结果（包含租约 ID 与状态快照）。
type OpenResult struct {
	LeaseID string
	Status  Status
}

// BuildResult 是显式或自动构建的结构化结果。
type BuildResult struct {
	ID                 string
	WorkspacePath      string
	Success            bool
	SourceGeneration   int64
	ArtifactGeneration int64
	HasArtifact        bool
	ArtifactDir        string
	ArtifactStale      bool
	DurationMs         int64
	Files              []string
	EnvIssue           *EnvIssue
	Diagnostics        []Diagnostic
}

// DiagnosticsSnapshot 是稿件当前的诊断快照与近期日志。
type DiagnosticsSnapshot struct {
	ID                 string
	WorkspacePath      string
	Status             string
	SourceGeneration   int64
	ArtifactGeneration int64
	HasArtifact        bool
	ArtifactDir        string
	ArtifactStale      bool
	EnvIssue           *EnvIssue
	Diagnostics        []Diagnostic
	RecentLogs         []LogEntry
}

// HMREvent 描述一次开发服务器热更新或整页刷新事件。
type HMREvent struct {
	ID               string
	WorkspacePath    string
	Event            string
	Files            []string
	SourceGeneration int64
	Timestamp        int64
}

// OpenOptions 控制打开稿件运行时的行为。
type OpenOptions struct {
	LeaseOwner     string
	AllowedOrigins []string
	Offline        bool
	Async          bool
}

// BuildOptions 控制静态离线构建行为。
type BuildOptions struct {
	Offline   bool
	Sourcemap bool
}

// ManagerConfig 是运行时管理器的构造参数。
type ManagerConfig struct {
	Home             func() string
	Logger           *slog.Logger
	IdleReleaseDelay time.Duration
	BuildDebounce    time.Duration
	WatchInterval    time.Duration
	StartTimeout     time.Duration
	BuildTimeout     time.Duration
	OnStatus         func(Status)
	OnHMR            func(HMREvent)
	OnBuild          func(BuildResult)
	OnDiagnostics    func(DiagnosticsSnapshot)
}
