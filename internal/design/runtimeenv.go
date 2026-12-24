// Package design 承载本地设计工作台的公共类型与模块入口。
package design

import (
	"context"

	"github.com/ljx5346-pixel/L-Agent/internal/design/runtimeenv"
)

// 本文件对外公开运行环境准备入口，后续运行器（S08）与项目适配（S07）
// 只依赖本包导出的类型与默认管理器，不直接接触 runtimeenv 内部布局。

// NodeVersion 是设计工作台要求的本机 Node 版本下限（LTS 22）。
// 低于该版本的 Node 无法保证 Vite 7 与内嵌驱动兼容，准备时会自动下载本地工具链。
const NodeVersion = runtimeenv.DefaultNodeVersion

// 包管理器取值，与稿件清单中记录的包管理器一致。
const (
	PackageManagerNPM  = runtimeenv.PackageManagerNPM
	PackageManagerPNPM = runtimeenv.PackageManagerPNPM
	PackageManagerYarn = runtimeenv.PackageManagerYarn
)

// 模块作用域，决定依赖安装与解析的位置。
const (
	ModeShared   = runtimeenv.ModeShared
	ModeProject  = runtimeenv.ModeProject
	ModeIsolated = runtimeenv.ModeIsolated
)

// PrepareOptions 是准备运行环境的入参；零值按默认值补齐。
type PrepareOptions = runtimeenv.PrepareOptions

// PreparedEnv 是准备完成后的运行环境描述，可直接交给驱动子进程使用。
type PreparedEnv = runtimeenv.PreparedEnv

// Issue 描述准备失败的缺项信息，附在错误上供界面给出缺项与重试入口。
type Issue = runtimeenv.Issue

// 失败类别，与详情中"缺项与重试入口"对应，错误可用 errors.Is 判定。
var (
	ErrUnsupportedPlatform = runtimeenv.ErrUnsupportedPlatform
	ErrOffline             = runtimeenv.ErrOffline
	ErrChecksumMismatch    = runtimeenv.ErrChecksumMismatch
	ErrNodeUnavailable     = runtimeenv.ErrNodeUnavailable
	ErrPackageManager      = runtimeenv.ErrPackageManager
	ErrInstallFailed       = runtimeenv.ErrInstallFailed
	ErrLockFileMissing     = runtimeenv.ErrLockFileMissing
	ErrProjectManifest     = runtimeenv.ErrProjectManifest
	ErrCancelled           = runtimeenv.ErrCancelled
)

// Default 返回进程级共享的准备管理器，同键安装由它串行。
var Default = runtimeenv.New()

// Prepare 是准备入口：探测并复用本机兼容 Node，缺失时自动下载校验并安装到
// 用户数据目录，再按缓存键解析依赖目录。不修改项目清单与全局 PATH。
func Prepare(ctx context.Context, opts PrepareOptions) (PreparedEnv, error) {
	return Default.Prepare(ctx, opts)
}

// ResolveProject 只读解析项目依赖目录：仅在项目 node_modules 与缓存均命中时返回
// 可执行目录，绝不写项目目录、不改清单或锁文件。
func ResolveProject(ctx context.Context, opts PrepareOptions) (PreparedEnv, error) {
	return Default.ResolveProject(ctx, opts)
}

// Isolate 返回按当前平台、Node、包管理器与锁摘要划分的隔离目录并确保其存在，
// 用于依赖版本冲突时的独立安装，不影响项目自身依赖。
func Isolate(ctx context.Context, opts PrepareOptions) (PreparedEnv, error) {
	return Default.Isolate(ctx, opts)
}

// CacheKey 返回按平台、Node、包管理器与锁摘要计算的缓存键，供上层记录与核对。
func CacheKey(opts PrepareOptions) string {
	return runtimeenv.CacheKey(opts)
}

// IsRetryable 判断准备失败是否可由用户触发重试（缺项、网络、超时、取消）。
func IsRetryable(err error) bool {
	return runtimeenv.IsRetryable(err)
}

// IssueOf 返回错误携带的缺项描述；无则返回 nil，用于向界面展示缺项与重试入口。
func IssueOf(err error) *Issue {
	return runtimeenv.EnvIssue(err)
}
