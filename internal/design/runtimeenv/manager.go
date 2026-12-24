package runtimeenv

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Manager 是进程级运行环境准备管理器，同一缓存键的准备请求串行执行、
// 共享结果，并缓存本机 Node 探测结果；并发安全，可跨请求长驻。
type Manager struct {
	host  hostFuncs
	probe *nodeProbeCache
	locks *keyLocker

	// downloadBaseOverride 允许替换 Node 发行包下载根地址（镜像或测试）。
	downloadBaseOverride string
}

// New 使用默认探测与下载实现创建管理器。
func New() *Manager {
	return newManager(defaultHost())
}

func newManager(h hostFuncs) *Manager {
	if h.home == nil {
		h.home = os.UserHomeDir
	}
	if h.goos == nil {
		h.goos = func() string { return runtime.GOOS }
	}
	if h.run == nil {
		h.run = runCommand
	}
	if h.runWithEnv == nil {
		h.runWithEnv = runCommandIn
	}
	if h.stat == nil {
		h.stat = os.Stat
	}
	if h.readFile == nil {
		h.readFile = os.ReadFile
	}
	if h.writeFile == nil {
		h.writeFile = os.WriteFile
	}
	if h.rename == nil {
		h.rename = os.Rename
	}
	if h.mkdirAll == nil {
		h.mkdirAll = os.MkdirAll
	}
	if h.removeAll == nil {
		h.removeAll = os.RemoveAll
	}
	if h.getenv == nil {
		h.getenv = os.Getenv
	}
	if h.lookPath == nil {
		h.lookPath = defaultLookPath
	}
	if h.fetch == nil {
		h.fetch = httpFetch
	}
	if h.now == nil {
		h.now = time.Now
	}
	return &Manager{host: h, probe: newProbeCache(probeCacheTTL), locks: newKeyLocker()}
}

// setDownloadBase 替换下载根地址，返回旧值以便恢复。
func (m *Manager) setDownloadBase(base string) string {
	old := m.downloadBaseOverride
	m.downloadBaseOverride = base
	return old
}

// Prepare 是统一准备入口：按 mode 分发到共享、项目只读或隔离准备，
// 同缓存键的调用串行；任何失败都会清理本次未完成的安装目录。
func (m *Manager) Prepare(ctx context.Context, opts PrepareOptions) (PreparedEnv, error) {
	opts = opts.normalize()
	if err := validateOptions(&opts); err != nil {
		return PreparedEnv{}, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	key := opts.cacheKey()
	unlock, err := m.locks.lock(ctx, key)
	if err != nil {
		return PreparedEnv{}, wrapIssue(ErrCancelled, "lock", "等待同键安装超时，请重试", true, err)
	}
	defer unlock()
	return m.prepareLocked(ctx, opts)
}

// prepareLocked 在持有缓存键锁后执行实际准备；调用方负责解锁。
func (m *Manager) prepareLocked(ctx context.Context, opts PrepareOptions) (PreparedEnv, error) {
	node, err := m.ensureNode(ctx, nodeRequest{
		nodeVersion:     opts.NodeVersion,
		packageMgr:      opts.PackageManager,
		pmVersion:       opts.PackageManagerVersion,
		platform:        opts.Platform,
		explicitPath:    opts.NodePath,
		explicitPMDir:   opts.NodeExecPath,
		allowDownload:   !opts.DisableDownload,
		offline:         opts.Offline,
		downloadTimeout: opts.DownloadTimeout,
		installTimeout:  opts.InstallTimeout,
		env:             opts.Env,
	})
	if err != nil {
		return PreparedEnv{}, err
	}
	env := PreparedEnv{
		Platform:                 opts.Platform,
		NodeVersion:              node.version,
		PackageManager:           node.pm,
		PackageManagerVersion:    node.pmVersion,
		CacheKey:                 opts.cacheKey(),
		NodeDir:                  node.nodeDir,
		NodeExecutable:           node.nodeExe,
		PackageManagerExecutable: node.pmExe,
		NodeSource:               node.source,
	}
	switch opts.Mode {
	case ModeShared:
		err = m.prepareShared(ctx, opts, node, &env)
	case ModeProject:
		err = m.prepareProject(ctx, opts, node, &env)
	case ModeIsolated:
		err = m.prepareIsolated(ctx, opts, node, &env)
	default:
		err = wrapIssue(ErrInstallFailed, "mode", fmt.Sprintf("未知准备模式: %s", opts.Mode), false, nil)
	}
	if err != nil {
		return PreparedEnv{}, err
	}
	return env, nil
}

// ResolveProject 只读解析项目依赖目录：等价于 ModeProject 的 Prepare，
// 仅在项目 node_modules 或本地缓存命中时返回可执行目录，不联网也不写项目。
func (m *Manager) ResolveProject(ctx context.Context, opts PrepareOptions) (PreparedEnv, error) {
	opts.Mode = ModeProject
	return m.Prepare(ctx, opts)
}

// Isolate 返回按当前平台、Node、包管理器与锁摘要划分的隔离目录，
// 依赖命中直接复用，否则在隔离目录内独立安装。
func (m *Manager) Isolate(ctx context.Context, opts PrepareOptions) (PreparedEnv, error) {
	opts.Mode = ModeIsolated
	return m.Prepare(ctx, opts)
}

// roots 返回用户数据目录下的工具链与依赖布局。
// 数据根沿用 internal/paths 的约定：MYAGENT_HOME 优先，缺省为 %USERPROFILE%\.myagent。
func (m *Manager) roots() layout {
	home := ""
	if m.host.dataHome != nil {
		home = m.host.dataHome()
	} else if m.host.home != nil {
		if u, err := m.host.home(); err == nil && u != "" {
			home = filepath.Join(u, ".myagent")
		}
	}
	base := filepath.Join(home, "design")
	return layout{
		root:     base,
		runtimes: filepath.Join(base, "runtimes"),
		deps:     filepath.Join(base, "deps"),
		isolated: filepath.Join(base, "isolated"),
	}
}

// now 返回管理器时钟，供缓存过期与陈旧文件清理使用。
func (m *Manager) now() time.Time {
	if m.host.now != nil {
		return m.host.now()
	}
	return time.Now()
}

// dirExists 判断目录是否存在。
func dirExists(h hostFuncs, p string) bool {
	info, err := h.stat(p)
	return err == nil && info.IsDir()
}

// moduleDirHealthy 判断 node_modules 是否可视为已安装完成。
// 依赖安装全部在 .part-* 暂存目录完成后再整体改名发布，正式目录非空即代表完整；
// 空目录视为中断残留，触发重新安装。
func moduleDirHealthy(h hostFuncs, dir string) bool {
	if !dirExists(h, dir) {
		return false
	}
	entries, err := os.ReadDir(dir)
	return err == nil && len(entries) > 0
}

// ensureRoot 创建目录。
func (m *Manager) ensureRoot(p string) error {
	return m.host.mkdirAll(p, 0o700)
}

// cacheKey 由平台、Node、包管理器与锁摘要派生稳定键。
func (o PrepareOptions) cacheKey() string {
	return cacheKeyOf(o.Platform, o.NodeVersion, o.PackageManager, o.lockDigest)
}

// normalize 补齐默认值并计算锁摘要。
func (o PrepareOptions) normalize() PrepareOptions {
	if o.Platform == "" {
		o.Platform = defaultPlatform()
	}
	if o.NodeVersion == "" {
		o.NodeVersion = DefaultNodeVersion
	}
	if o.PackageManager == "" {
		o.PackageManager = PackageManagerNPM
	}
	if o.Mode == "" {
		o.Mode = ModeShared
	}
	if o.DownloadTimeout <= 0 {
		o.DownloadTimeout = DefaultDownloadTimeout
	}
	if o.InstallTimeout <= 0 {
		o.InstallTimeout = DefaultInstallTimeout
	}
	o.ProjectDir = strings.TrimSpace(o.ProjectDir)
	o.LockFile = strings.TrimSpace(o.LockFile)
	o.lockDigest = computeLockDigest(o)
	return o
}

// validateOptions 校验基础入参，防止非法包管理器或越界版本串。
func validateOptions(o *PrepareOptions) error {
	switch o.PackageManager {
	case PackageManagerNPM, PackageManagerPNPM, PackageManagerYarn:
	default:
		return wrapIssue(ErrPackageManager, "packageManager", fmt.Sprintf("不支持的包管理器: %s", o.PackageManager), false, nil)
	}
	if !validVersion(o.NodeVersion) {
		return wrapIssue(ErrNodeUnavailable, "nodeVersion", fmt.Sprintf("Node 版本格式非法: %s", o.NodeVersion), false, nil)
	}
	if !validVersion(o.PackageManagerVersion) {
		return wrapIssue(ErrPackageManager, "packageManagerVersion", fmt.Sprintf("包管理器版本格式非法: %s", o.PackageManagerVersion), false, nil)
	}
	if o.Mode == ModeProject && o.ProjectDir == "" {
		return wrapIssue(ErrProjectManifest, "projectDir", "项目模式必须指定项目目录", false, nil)
	}
	if strings.Contains(o.Platform, "..") || strings.ContainsAny(o.Platform, `\`) {
		return wrapIssue(ErrUnsupportedPlatform, "platform", fmt.Sprintf("平台标识非法: %s", o.Platform), false, nil)
	}
	return nil
}

// ModeOf 返回标准化后的模式名，供上层展示。
func ModeOf(mode string) string {
	if mode == "" {
		return ModeShared
	}
	return mode
}

func defaultPlatform() string {
	return hostPlatform()
}

func wrapIssue(base error, kind, msg string, retry bool, cause error) error {
	if cause == nil {
		return &codedError{kind: base, issue: Issue{Kind: kind, Message: msg, Retry: retry}}
	}
	return &codedError{kind: base, issue: Issue{Kind: kind, Message: msg, Retry: retry}, cause: cause}
}

type codedError struct {
	kind  error
	issue Issue
	cause error
}

func (e *codedError) Error() string {
	if e.issue.Message != "" {
		return e.kind.Error() + ": " + e.issue.Message
	}
	if e.cause != nil {
		return e.kind.Error() + ": " + e.cause.Error()
	}
	return e.kind.Error()
}

func (e *codedError) Unwrap() []error {
	errs := []error{e.kind}
	if e.cause != nil {
		errs = append(errs, e.cause)
	}
	return errs
}

// issueValue 供 EnvIssue 通过 issueCarrier 取出缺项描述。
func (e *codedError) issueValue() *Issue { return &e.issue }

// issueCarrier 让 codedError 的 Issue 可被 errors.As 取出。
type issueCarrier interface {
	issueValue() *Issue
}

// normalizeCause 把上下文取消或超时归为可重试的 ErrCancelled。
func normalizeCause(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return wrapIssue(ErrCancelled, "cancelled", "准备过程被取消或超时，请重试", true, err)
	}
	return err
}
