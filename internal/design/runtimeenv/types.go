package runtimeenv

import (
	"context"
	"errors"
	"runtime"
	"time"
)

// DefaultNodeVersion 是最低可用的 Node 版本。
// 低于该版本时无法保证 Vite 驱动与内嵌前端依赖兼容，准备流程会改为下载受管工具链。
const DefaultNodeVersion = "22.11.0"

// PackageManager 取值，与稿件清单中记录的包管理器一致。
const (
	PackageManagerNPM  = "npm"
	PackageManagerPNPM = "pnpm"
	PackageManagerYarn = "yarn"
)

// 模块作用域，决定依赖安装与解析的位置。
const (
	// ModeShared 使用用户数据目录下的共享依赖缓存，可写入并原子发布。
	ModeShared = "shared"
	// ModeProject 只读使用项目已有 node_modules；缺失时仅尝试从本地缓存物化，不写项目目录。
	ModeProject = "project"
	// ModeIsolated 在按缓存键划分的隔离目录内独立安装，冲突时不影响项目与共享缓存。
	ModeIsolated = "isolated"
)

// 默认超时与清理策略。
const (
	DefaultDownloadTimeout = 10 * time.Minute
	DefaultInstallTimeout  = 8 * time.Minute
	defaultProbeTimeout    = 10 * time.Second
	probeCacheTTL          = 5 * time.Minute
	downloadPartPrefix     = ".part-"
	downloadStaleAfter     = 24 * time.Hour
)

// 准备失败类别；调用方用 errors.Is 归入"缺项/重试入口"。
var (
	// ErrUnsupportedPlatform 表示当前操作系统或架构没有可用的 Node 预置包。
	ErrUnsupportedPlatform = errors.New("runtimeenv: 当前平台不受支持")
	// ErrOffline 表示缺少本地工具链或依赖且离线不可下载，可稍后重试。
	ErrOffline = errors.New("runtimeenv: 离线且缺少所需环境")
	// ErrChecksumMismatch 表示下载包摘要与校验清单不一致，安装包已丢弃。
	ErrChecksumMismatch = errors.New("runtimeenv: 下载文件校验失败")
	// ErrNodeUnavailable 表示无法探测到可用 Node 且自动安装未启用或失败。
	ErrNodeUnavailable = errors.New("runtimeenv: 缺少可用的 Node")
	// ErrPackageManager 表示包管理器不可用或安装命令失败。
	ErrPackageManager = errors.New("runtimeenv: 包管理器不可用")
	// ErrInstallFailed 表示依赖安装或缓存物化失败，暂存目录已清理。
	ErrInstallFailed = errors.New("runtimeenv: 依赖安装失败")
	// ErrLockFileMissing 表示项目模式没有可解析的清单/锁文件。
	ErrLockFileMissing = errors.New("runtimeenv: 项目缺少清单或锁文件")
	// ErrProjectManifest 表示项目目录或清单无效。
	ErrProjectManifest = errors.New("runtimeenv: 项目清单无效")
	// ErrCancelled 表示准备过程被取消或超时。
	ErrCancelled = errors.New("runtimeenv: 准备已取消")
)

var errNoVersion = errors.New("runtimeenv: 无法解析版本号")

// Issue 描述准备失败的缺项信息，附在错误上供界面给出缺项与重试入口。
type Issue struct {
	Kind    string `json:"kind"`
	Message string `json:"message"`
	Retry   bool   `json:"retry"`
}

// EnvIssue 返回错误携带的缺项描述；无则返回 nil。
func EnvIssue(err error) *Issue {
	var carrier issueCarrier
	if errors.As(err, &carrier) {
		return carrier.issueValue()
	}
	return nil
}

// IsRetryable 判断准备失败是否可由用户触发重试（缺项、网络、超时、取消）。
func IsRetryable(err error) bool {
	if err == nil {
		return false
	}
	if issue := EnvIssue(err); issue != nil {
		return issue.Retry
	}
	return errors.Is(err, ErrOffline) || errors.Is(err, ErrNodeUnavailable) ||
		errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)
}

// PrepareOptions 是准备运行环境的入参；零值按当前平台、Node 22、npm 与共享模式补齐。
type PrepareOptions struct {
	// Platform 形如 "windows/amd64"，空则取当前 GOOS/GOARCH。
	Platform string
	// NodeVersion 是要求的最低 Node 版本，空则取 DefaultNodeVersion。
	NodeVersion string
	// NodePath 是调用方显式指定的 Node 可执行文件或所在目录；为空时按 PATH 与常见安装目录探测。
	NodePath string
	// NodeExecPath 是调用方显式指定的 npm/pnpm/yarn 所在目录（与 NodePath 配套）。
	NodeExecPath string
	// PackageManager 是 npm/pnpm/yarn 之一，空则取 npm。
	PackageManager string
	// PackageManagerVersion 是包管理器期望版本，仅用于结果记录与隔离目录命名。
	PackageManagerVersion string
	// ProjectDir 是项目（或稿件）根目录；空表示不使用项目目录。
	ProjectDir string
	// LockFile 是 package.json 或锁文件的完整路径；空则取 ProjectDir 下的 package.json。
	LockFile string
	// Manifest 是内联清单内容（如 package.json 内容），设置时作为锁摘要来源。
	Manifest []byte
	// Mode 是 shared/project/isolated，空则 shared。
	Mode string
	// Offline 为 true 时不发起下载与联网安装，缺项直接返回可重试错误。
	Offline bool
	// DisableDownload 为 true 时缺少本地 Node 不下载，直接返回 ErrNodeUnavailable；
	// 零值表示允许按需下载校验后安装到用户数据目录。
	DisableDownload bool
	// DownloadTimeout 与 InstallTimeout 覆盖默认超时。
	DownloadTimeout time.Duration
	InstallTimeout  time.Duration
	// Env 是传给安装子进程的额外环境变量。
	Env map[string]string

	// lockDigest 由 normalize 计算的锁摘要。
	lockDigest string
}

// PreparedEnv 是准备完成后的运行环境描述，可直接交给驱动子进程使用。
type PreparedEnv struct {
	// Platform、NodeVersion、PackageManager 为实际生效的取值。
	Platform              string `json:"platform"`
	NodeVersion           string `json:"nodeVersion"`
	PackageManager        string `json:"packageManager"`
	PackageManagerVersion string `json:"packageManagerVersion"`
	// CacheKey 是由平台、Node、包管理器与锁摘要派生的稳定键。
	CacheKey string `json:"cacheKey"`
	// NodeDir 是 Node 可执行文件所在目录（本机或已安装的数据目录）。
	NodeDir string `json:"nodeDir"`
	// NodeExecutable 与 PackageManagerExecutable 是具体可执行文件路径。
	NodeExecutable           string `json:"nodeExecutable"`
	PackageManagerExecutable string `json:"packageManagerExecutable"`
	// NodeSource 区分 node 来源：local（本机复用）或 managed（下载安装）。
	NodeSource string `json:"nodeSource"`
	// CacheDir 是本次使用的依赖缓存目录；ModuleDir 是解析后的 node_modules。
	CacheDir  string `json:"cacheDir"`
	ModuleDir string `json:"moduleDir"`
	// Mode 是实际模式；Reused 表示命中已有缓存或项目依赖，未重新安装。
	Mode   string `json:"mode"`
	Reused bool   `json:"reused"`
}

// Env 将运行环境转换为子进程环境变量：仅在本次子进程 PATH 前置 Node 目录并记录
// 管理器路径，不改系统级 PATH。
func (p PreparedEnv) Env(base []string, extra map[string]string) []string {
	return buildEnv(base, extra, p.NodeDir, p.PackageManagerExecutable)
}

func hostPlatform() string {
	return runtime.GOOS + "/" + runtime.GOARCH
}
