package runtimeenv

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
)

// layout 汇总用户数据目录下运行环境相关子目录。
type layout struct {
	root     string
	runtimes string
	deps     string
	isolated string
}

// sharedCacheDir 返回按缓存键划分的共享依赖缓存目录。
func (m *Manager) sharedCacheDir(key string) string {
	return filepath.Join(m.roots().deps, key)
}

// isolatedCacheDir 返回按缓存键划分的隔离依赖目录。
func (m *Manager) isolatedCacheDir(key string) string {
	return filepath.Join(m.roots().isolated, key)
}

// prepareShared 处理共享模式：内置安装 + 用户数据目录依赖缓存。
// 命中缓存时直接复用；未命中时在临时目录安装依赖并原子发布到缓存键目录。
func (m *Manager) prepareShared(ctx context.Context, opts PrepareOptions, node nodeInstall, env *PreparedEnv) error {
	roots := m.roots()
	if err := m.ensureRoot(roots.deps); err != nil {
		return wrapIssue(ErrInstallFailed, "cache", "创建依赖缓存目录失败", false, err)
	}
	dir := m.sharedCacheDir(opts.cacheKey())
	env.CacheDir = dir
	env.ModuleDir = filepath.Join(dir, "node_modules")
	env.Mode = ModeShared
	m.cleanStaleParts(roots.deps, m.now())

	if !hasProjectManifest(opts) {
		// 没有项目依赖清单时只需确保缓存目录存在，后续由驱动内嵌依赖直接运行。
		if err := m.ensureRoot(dir); err != nil {
			return wrapIssue(ErrInstallFailed, "cache", "创建共享缓存目录失败", false, err)
		}
		env.Reused = false
		return nil
	}
	if moduleDirHealthy(m.host, env.ModuleDir) {
		env.Reused = true
		return nil
	}
	if opts.Offline {
		return wrapIssue(ErrOffline, "deps", "离线且共享依赖缓存未命中，请联网后重试", true, nil)
	}
	staged, err := m.stageInstall(ctx, dir, opts, node)
	if err != nil {
		return err
	}
	if err := m.publishDir(staged.root, dir); err != nil {
		m.cleanupStage(staged.root)
		return wrapIssue(ErrInstallFailed, "deps", "发布共享依赖缓存失败", false, err)
	}
	m.cleanupStage(staged.root)
	env.Reused = false
	return nil
}

// prepareProject 处理项目模式：只读使用项目已有 node_modules 或已物化的本地缓存，
// 绝不写项目目录、不改清单或锁文件，也不联网安装。缺少兼容依赖时返回可重试错误，
// 由调用方决定改用隔离模式安装。
func (m *Manager) prepareProject(ctx context.Context, opts PrepareOptions, node nodeInstall, env *PreparedEnv) error {
	projectAbs, err := filepath.Abs(opts.ProjectDir)
	if err != nil {
		return wrapIssue(ErrProjectManifest, "projectDir", "项目目录无效", false, err)
	}
	if !lockFileExists(opts) {
		return wrapIssue(ErrLockFileMissing, "lockFile",
			fmt.Sprintf("项目目录缺少可解析的清单/锁文件: %s", projectAbs), false, nil)
	}
	projectModules := filepath.Join(projectAbs, "node_modules")
	cacheDir := m.projectCacheDir(opts)
	env.CacheDir = cacheDir
	env.Mode = ModeProject

	if moduleDirHealthy(m.host, projectModules) {
		env.ModuleDir = projectModules
		env.Reused = true
		return nil
	}
	cachedModules := filepath.Join(cacheDir, "node_modules")
	if moduleDirHealthy(m.host, cachedModules) {
		env.ModuleDir = cachedModules
		env.Reused = true
		return nil
	}
	// 共享缓存中同键的依赖同样可只读复用，不重复安装。
	sharedModules := filepath.Join(m.sharedCacheDir(opts.cacheKey()), "node_modules")
	if moduleDirHealthy(m.host, sharedModules) {
		env.ModuleDir = sharedModules
		env.Reused = true
		return nil
	}
	return wrapIssue(ErrOffline, "deps",
		"项目缺少 node_modules 且本地缓存未命中，无法只读解析；可改用隔离模式安装", true, nil)
}

// prepareIsolated 处理隔离模式：在按缓存键划分的隔离目录独立安装，
// 与项目依赖和共享缓存互不干扰。
func (m *Manager) prepareIsolated(ctx context.Context, opts PrepareOptions, node nodeInstall, env *PreparedEnv) error {
	roots := m.roots()
	if err := m.ensureRoot(roots.isolated); err != nil {
		return wrapIssue(ErrInstallFailed, "cache", "创建隔离目录失败", false, err)
	}
	dir := m.isolatedCacheDir(opts.cacheKey())
	env.CacheDir = dir
	env.ModuleDir = filepath.Join(dir, "node_modules")
	env.Mode = ModeIsolated
	m.cleanStaleParts(roots.isolated, m.now())

	if !hasProjectManifest(opts) {
		if err := m.ensureRoot(dir); err != nil {
			return wrapIssue(ErrInstallFailed, "cache", "创建隔离目录失败", false, err)
		}
		env.Reused = false
		return nil
	}
	if moduleDirHealthy(m.host, env.ModuleDir) {
		env.Reused = true
		return nil
	}
	if opts.Offline {
		return wrapIssue(ErrOffline, "deps", "离线且隔离依赖目录未命中，请联网后重试", true, nil)
	}
	staged, err := m.stageInstall(ctx, dir, opts, node)
	if err != nil {
		return err
	}
	if err := m.publishDir(staged.root, dir); err != nil {
		m.cleanupStage(staged.root)
		return wrapIssue(ErrInstallFailed, "deps", "发布隔离依赖目录失败", false, err)
	}
	m.cleanupStage(staged.root)
	env.Reused = false
	return nil
}

// stagedInstall 是依赖安装暂存结果：root 为临时工作目录，安装完成的 node_modules
// 位于其下，整体改名发布。
type stagedInstall struct {
	root string
}

// stageInstall 在临时目录复制清单并运行包管理器安装；失败时清理暂存目录。
func (m *Manager) stageInstall(ctx context.Context, targetDir string, opts PrepareOptions, node nodeInstall) (*stagedInstall, error) {
	parent := filepath.Dir(targetDir)
	if err := m.ensureRoot(parent); err != nil {
		return nil, wrapIssue(ErrInstallFailed, "deps", "创建依赖暂存父目录失败", false, err)
	}
	stageRoot, err := m.stageDir(parent, downloadPartPrefix+"stage-")
	if err != nil {
		return nil, wrapIssue(ErrInstallFailed, "deps", "创建依赖暂存目录失败", false, err)
	}
	cleanupOnErr := func(err error) (*stagedInstall, error) {
		m.cleanupStage(stageRoot)
		return nil, err
	}
	if err := m.seedManifestFiles(opts, stageRoot); err != nil {
		return cleanupOnErr(err)
	}
	if err := m.runInstall(ctx, stageRoot, opts, node); err != nil {
		return cleanupOnErr(err)
	}
	module := filepath.Join(stageRoot, "node_modules")
	if !moduleDirHealthy(m.host, module) {
		return cleanupOnErr(wrapIssue(ErrInstallFailed, "deps", "安装完成但未生成 node_modules", true, nil))
	}
	return &stagedInstall{root: stageRoot}, nil
}

// seedManifestFiles 把清单或锁文件复制到暂存工程目录，项目目录保持只读。
func (m *Manager) seedManifestFiles(opts PrepareOptions, destDir string) error {
	if len(opts.Manifest) > 0 {
		if err := m.host.writeFile(filepath.Join(destDir, "package.json"), opts.Manifest, 0o600); err != nil {
			return wrapIssue(ErrInstallFailed, "deps", "写入暂存清单失败", false, err)
		}
		return nil
	}
	lockPath := projectLockPath(opts)
	if lockPath == "" {
		return wrapIssue(ErrLockFileMissing, "lockFile", "缺少可用于安装的清单或锁文件", false, nil)
	}
	data, err := m.host.readFile(lockPath)
	if err != nil {
		return wrapIssue(ErrLockFileMissing, "lockFile", "读取清单或锁文件失败", true, err)
	}
	if err := m.host.writeFile(filepath.Join(destDir, filepath.Base(lockPath)), data, 0o600); err != nil {
		return wrapIssue(ErrInstallFailed, "deps", "写入暂存锁文件失败", false, err)
	}
	if filepath.Base(lockPath) != "package.json" && opts.ProjectDir != "" {
		pkg := filepath.Join(opts.ProjectDir, "package.json")
		if pkgData, err := m.host.readFile(pkg); err == nil {
			if err := m.host.writeFile(filepath.Join(destDir, "package.json"), pkgData, 0o600); err != nil {
				return wrapIssue(ErrInstallFailed, "deps", "写入暂存清单失败", false, err)
			}
		}
	}
	return nil
}

// runInstall 调用包管理器在暂存工程内安装依赖，按锁文件类型选择命令。
func (m *Manager) runInstall(ctx context.Context, projectDir string, opts PrepareOptions, node nodeInstall) error {
	pmExe, pmArgs, err := m.installCommand(node, opts)
	if err != nil {
		return err
	}
	installCtx, cancel := context.WithTimeout(ctx, opts.InstallTimeout)
	defer cancel()
	env := buildEnv(m.baseEnv(), opts.Env, node.dir(), node.pmExe)
	_, err = m.host.runWithEnv(installCtx, pmExe, pmArgs, projectDir, env)
	if err != nil {
		if ctxErr := normalizeCause(ctx, err); ctxErr != err {
			return ctxErr
		}
		return wrapIssue(ErrPackageManager, "install", fmt.Sprintf("%s 安装依赖失败", node.pm), true, err)
	}
	return nil
}

// installCommand 返回安装命令与参数；npm 仅在存在 package-lock.json 时使用 ci 精确安装。
func (m *Manager) installCommand(node nodeInstall, opts PrepareOptions) (string, []string, error) {
	lockName := filepath.Base(projectLockPath(opts))
	if opts.LockFile != "" {
		lockName = filepath.Base(opts.LockFile)
	}
	switch node.pm {
	case PackageManagerNPM:
		if lockName == "package-lock.json" {
			return node.pmExe, []string{"ci", "--no-audit", "--no-fund"}, nil
		}
		return node.pmExe, []string{"install", "--no-audit", "--no-fund"}, nil
	case PackageManagerPNPM:
		if lockName == "pnpm-lock.yaml" {
			return node.pmExe, []string{"install", "--frozen-lockfile"}, nil
		}
		return node.pmExe, []string{"install"}, nil
	case PackageManagerYarn:
		if lockName == "yarn.lock" {
			return node.pmExe, []string{"install", "--frozen-lockfile"}, nil
		}
		return node.pmExe, []string{"install"}, nil
	default:
		return "", nil, wrapIssue(ErrPackageManager, "packageManager", "不支持的包管理器: "+node.pm, false, nil)
	}
}

// baseEnv 返回当前进程环境变量副本，作为子进程环境基础。
func (m *Manager) baseEnv() []string {
	return os.Environ()
}

// projectCacheDir 返回项目只读解析使用的缓存目录（位于用户数据目录内）。
func (m *Manager) projectCacheDir(opts PrepareOptions) string {
	return filepath.Join(m.roots().deps, "project-"+opts.cacheKey())
}
