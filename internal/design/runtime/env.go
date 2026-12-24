package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/ljx5346-pixel/L-Agent/internal/design"
	"github.com/ljx5346-pixel/L-Agent/internal/design/adapt"
	"github.com/ljx5346-pixel/L-Agent/internal/design/catalog"
	"github.com/ljx5346-pixel/L-Agent/internal/design/engine"
)

// preparedRuntime 汇总启动和构建单份稿件所需的完整运行环境。
type preparedRuntime struct {
	NodeExecutable string
	DriverScript   string
	EnvRoot        string
	Prepared       design.PreparedEnv
	AdaptPlanPath  string
	Adapted        bool
	AllowDirs      []string
	NodePaths      []string
	ExtraWatchDeps []string
	Warnings       []string
}

// envVars 构造传给驱动子进程的环境变量，仅在当前进程内注入 PATH 与 NODE_PATH，不修改系统环境。
func (p preparedRuntime) envVars() []string {
	extra := map[string]string{}
	if len(p.NodePaths) > 0 {
		parts := append([]string{}, p.NodePaths...)
		if existing := strings.TrimSpace(os.Getenv("NODE_PATH")); existing != "" {
			parts = append(parts, existing)
		}
		extra["NODE_PATH"] = strings.Join(parts, string(os.PathListSeparator))
	}
	return p.Prepared.Env(os.Environ(), extra)
}

// ensureEngineExtracted 把内嵌驱动脚本、锁文件与适配插件释放到用户数据目录，按内容摘要隔离版本。
func (m *Manager) ensureEngineExtracted() (string, error) {
	m.engineMu.Lock()
	defer m.engineMu.Unlock()

	digest, err := embeddedEngineDigest()
	if err != nil {
		return "", fmt.Errorf("%w: 计算内嵌驱动摘要失败: %v", ErrEnvUnavailable, err)
	}
	driverDir := filepath.Join(m.home(), "design", "engine", digest[:16])
	if engineDirReady(driverDir) {
		return driverDir, nil
	}
	if err := os.MkdirAll(filepath.Dir(driverDir), 0o700); err != nil {
		return "", fmt.Errorf("%w: 创建引擎目录失败: %v", ErrEnvUnavailable, err)
	}
	stageDir, err := os.MkdirTemp(filepath.Dir(driverDir), ".engine-stage-")
	if err != nil {
		return "", fmt.Errorf("%w: 创建引擎暂存目录失败: %v", ErrEnvUnavailable, err)
	}
	if err := engine.ExtractRuntime(stageDir); err != nil {
		_ = os.RemoveAll(stageDir)
		return "", fmt.Errorf("%w: 释放内嵌驱动失败: %v", ErrEnvUnavailable, err)
	}
	if err := os.Rename(stageDir, driverDir); err != nil {
		_ = os.RemoveAll(stageDir)
		if engineDirReady(driverDir) {
			return driverDir, nil
		}
		// 退化为直接释放到目标目录（如杀软短暂占用父目录重命名）。
		if extractErr := engine.ExtractRuntime(driverDir); extractErr != nil {
			return "", fmt.Errorf("%w: 发布内嵌驱动失败: %v", ErrEnvUnavailable, extractErr)
		}
	}
	return driverDir, nil
}

func engineDirReady(dir string) bool {
	for _, rel := range []string{"driver.mjs", "package.json", "package-lock.json", filepath.Join("adapt", "index.mjs")} {
		info, err := os.Stat(filepath.Join(dir, rel))
		if err != nil || info.IsDir() {
			return false
		}
	}
	return true
}

func embeddedEngineDigest() (string, error) {
	h := sha256.New()
	embedded := engine.FS()
	files := []string{"driver.mjs", "package.json", "package-lock.json", "adapt/index.mjs"}
	for _, name := range files {
		data, err := fs.ReadFile(embedded, name)
		if err != nil {
			return "", err
		}
		_, _ = fmt.Fprintf(h, "%s:%d\n", name, len(data))
		_, _ = h.Write(data)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// prepareDraftEnv 为指定稿件准备引擎环境、可选稿件独立依赖及项目适配计划。
func (m *Manager) prepareDraftEnv(ctx context.Context, rec catalog.Record, offline bool) (preparedRuntime, *EnvIssue, error) {
	driverDir, err := m.ensureEngineExtracted()
	if err != nil {
		return preparedRuntime{}, toEnvIssue(err, "engine"), err
	}

	lockPath := filepath.Join(driverDir, "package-lock.json")
	prepared, err := design.Prepare(ctx, design.PrepareOptions{
		PackageManager: design.PackageManagerNPM,
		ProjectDir:     driverDir,
		LockFile:       lockPath,
		Mode:           design.ModeShared,
		Offline:        offline,
	})
	if err != nil {
		return preparedRuntime{}, toEnvIssue(err, "env"), fmt.Errorf("%w: %v", ErrEnvUnavailable, err)
	}

	// 确保驱动环境根存在 package.json，供 driver.mjs 通过 createRequire 解析锁定依赖。
	envPkgPath := filepath.Join(prepared.CacheDir, "package.json")
	if _, statErr := os.Stat(envPkgPath); errors.Is(statErr, os.ErrNotExist) {
		if raw, readErr := os.ReadFile(filepath.Join(driverDir, "package.json")); readErr == nil {
			_ = os.WriteFile(envPkgPath, raw, 0o600)
		}
	}

	res := preparedRuntime{
		NodeExecutable: prepared.NodeExecutable,
		DriverScript:   filepath.Join(driverDir, "driver.mjs"),
		EnvRoot:        prepared.CacheDir,
		Prepared:       prepared,
	}

	// 若稿件自身带 package.json 且声明了依赖，则在隔离目录安装，不污染稿件源码或共享缓存。
	if draftPkgHasDeps(filepath.Join(rec.Dir, "package.json")) {
		pm, draftLock := detectDraftPackageLock(rec.Dir, rec.Manifest.PackageManager)
		isoEnv, isoErr := design.Isolate(ctx, design.PrepareOptions{
			PackageManager: pm,
			ProjectDir:     rec.Dir,
			LockFile:       draftLock,
			Offline:        offline,
		})
		if isoErr != nil {
			return preparedRuntime{}, toEnvIssue(isoErr, "deps"), fmt.Errorf("%w: 稿件独立依赖准备失败: %v", ErrEnvUnavailable, isoErr)
		}
		if isoEnv.ModuleDir != "" {
			res.NodePaths = append(res.NodePaths, isoEnv.ModuleDir)
			res.AllowDirs = append(res.AllowDirs, isoEnv.ModuleDir)
		}
	}

	// 项目适配模式：只读检测目标前端包并尝试复用其依赖，冲突或缺失时在隔离目录准备，绝不修改目标项目。
	if rec.Manifest.AdaptMode == catalog.AdaptModeProject && strings.TrimSpace(rec.WorkspacePath) != "" {
		m.attachAdaptPlan(ctx, rec, offline, &res)
	}

	return res, nil, nil
}

func (m *Manager) attachAdaptPlan(ctx context.Context, rec catalog.Record, offline bool, out *preparedRuntime) {
	detected, err := adapt.Detect(ctx, rec.WorkspacePath, adapt.Options{
		Overrides: adapt.Overrides{
			TargetPackage:  rec.Manifest.TargetPackage,
			Framework:      rec.Manifest.Framework,
			PackageManager: rec.Manifest.PackageManager,
		},
	})
	if err != nil {
		out.Warnings = append(out.Warnings, fmt.Sprintf("项目适配检测失败，回退独立模板: %v", err))
		return
	}
	if detected.Status != adapt.StatusResolved {
		out.Warnings = append(out.Warnings, fmt.Sprintf("项目适配状态为 %s，回退独立模板", detected.Status))
		return
	}

	plan := detected.Plan
	if plan.PackageRoot != "" {
		out.ExtraWatchDeps = append(out.ExtraWatchDeps, filepath.Join(plan.PackageRoot, "package.json"))
	}
	if plan.LockFile != "" {
		out.ExtraWatchDeps = append(out.ExtraWatchDeps, plan.LockFile)
	}

	projOpts := design.PrepareOptions{
		PackageManager: normalizePM(plan.PackageManager),
		ProjectDir:     plan.PackageRoot,
		LockFile:       plan.LockFile,
		Offline:        offline,
	}
	projEnv, projErr := design.ResolveProject(ctx, projOpts)
	if projErr != nil && !offline && design.IsRetryable(projErr) {
		projEnv, projErr = design.Isolate(ctx, projOpts)
	}
	if projErr != nil {
		out.Warnings = append(out.Warnings, fmt.Sprintf("项目依赖解析失败，回退独立模板: %v", projErr))
		return
	}
	if projEnv.ModuleDir != "" {
		out.AllowDirs = append(out.AllowDirs, projEnv.ModuleDir)
		out.NodePaths = append(out.NodePaths, projEnv.ModuleDir)
	}

	planDir := filepath.Join(m.home(), "design", "runtime", rec.Manifest.ID)
	if mkErr := os.MkdirAll(planDir, 0o700); mkErr != nil {
		out.Warnings = append(out.Warnings, fmt.Sprintf("创建适配计划目录失败，回退独立模板: %v", mkErr))
		return
	}
	planPath := filepath.Join(planDir, "adapt-plan.json")
	raw, marshalErr := json.MarshalIndent(plan, "", "  ")
	if marshalErr != nil {
		out.Warnings = append(out.Warnings, fmt.Sprintf("序列化适配计划失败，回退独立模板: %v", marshalErr))
		return
	}
	if writeErr := writeFileAtomicSimple(planPath, raw); writeErr != nil {
		out.Warnings = append(out.Warnings, fmt.Sprintf("写入适配计划失败，回退独立模板: %v", writeErr))
		return
	}
	out.AdaptPlanPath = planPath
	out.Adapted = true
}

func toEnvIssue(err error, fallbackKind string) *EnvIssue {
	if err == nil {
		return nil
	}
	if issue := design.IssueOf(err); issue != nil {
		return &EnvIssue{
			Kind:    issue.Kind,
			Message: issue.Message,
			Retry:   issue.Retry,
		}
	}
	return &EnvIssue{
		Kind:    fallbackKind,
		Message: err.Error(),
		Retry:   design.IsRetryable(err),
	}
}

func draftPkgHasDeps(pkgPath string) bool {
	raw, err := os.ReadFile(pkgPath)
	if err != nil {
		return false
	}
	var pkg struct {
		Dependencies    map[string]string `json:"dependencies"`
		DevDependencies map[string]string `json:"devDependencies"`
	}
	if err := json.Unmarshal(raw, &pkg); err != nil {
		return false
	}
	return len(pkg.Dependencies) > 0 || len(pkg.DevDependencies) > 0
}

func detectDraftPackageLock(dir, hintPM string) (pm string, lockPath string) {
	candidates := []struct {
		file string
		pm   string
	}{
		{"pnpm-lock.yaml", design.PackageManagerPNPM},
		{"yarn.lock", design.PackageManagerYarn},
		{"package-lock.json", design.PackageManagerNPM},
	}
	for _, c := range candidates {
		p := filepath.Join(dir, c.file)
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return c.pm, p
		}
	}
	return normalizePM(hintPM), filepath.Join(dir, "package.json")
}

func normalizePM(pm string) string {
	switch strings.ToLower(strings.TrimSpace(pm)) {
	case design.PackageManagerPNPM:
		return design.PackageManagerPNPM
	case design.PackageManagerYarn:
		return design.PackageManagerYarn
	default:
		return design.PackageManagerNPM
	}
}

func writeFileAtomicSimple(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}
