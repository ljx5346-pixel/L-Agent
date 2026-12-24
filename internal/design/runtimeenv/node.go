package runtimeenv

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

// nodeInstall 描述已探测或已安装的 Node 及其配套包管理器信息。
type nodeInstall struct {
	version   string
	nodeExe   string
	nodeDir   string
	pm        string
	pmExe     string
	pmVersion string
	// source 取 local（复用本机 Node）或 managed（下载安装到用户数据目录）。
	source string
}

func (n nodeInstall) dir() string { return n.nodeDir }

// nodeRequest 是 Node 解析的输入，由 PrepareOptions 派生。
type nodeRequest struct {
	nodeVersion     string
	packageMgr      string
	pmVersion       string
	platform        string
	explicitPath    string
	explicitPMDir   string
	allowDownload   bool
	offline         bool
	downloadTimeout time.Duration
	installTimeout  time.Duration
	env             map[string]string
}

// ensureNode 优先复用本机兼容 Node；缺失时按请求下载并原子安装，最后解析包管理器。
// 本机 Node 只经过探测，不改动 PATH 或系统目录。
func (m *Manager) ensureNode(ctx context.Context, req nodeRequest) (nodeInstall, error) {
	probeKey := req.platform + "|" + req.nodeVersion + "|" + req.packageMgr + "|" + req.pmVersion + "|" + req.explicitPath + "|" + req.explicitPMDir
	if cached, ok := m.probe.get(probeKey, m.now()); ok {
		return cached, nil
	}

	local, localErr := m.probeLocalNode(ctx, req)
	if localErr == nil && local != nil {
		m.probe.put(probeKey, *local, m.now())
		return *local, nil
	}

	// 本机无兼容 Node：先看数据目录内是否已有受管副本，再决定是否下载。
	managed, err := m.findManagedNode(ctx, req)
	if err == nil && managed != nil {
		m.probe.put(probeKey, *managed, m.now())
		return *managed, nil
	}
	if !req.allowDownload {
		if req.offline {
			return nodeInstall{}, wrapIssue(ErrOffline, "node", "离线且本机没有兼容的 Node", true, localErr)
		}
		return nodeInstall{}, wrapIssue(ErrNodeUnavailable, "node",
			fmt.Sprintf("未找到兼容的 Node（需要 >= %s），且未允许自动下载", req.nodeVersion), true, localErr)
	}
	if req.offline {
		return nodeInstall{}, wrapIssue(ErrOffline, "node", "离线且缺少本地 Node 工具链", true, localErr)
	}
	installed, err := m.downloadNode(ctx, req)
	if err != nil {
		return nodeInstall{}, err
	}
	m.probe.put(probeKey, *installed, m.now())
	return *installed, nil
}

// probeLocalNode 在调用方指定路径、PATH 与常见安装目录中探测兼容 Node。
func (m *Manager) probeLocalNode(ctx context.Context, req nodeRequest) (*nodeInstall, error) {
	candidates := m.nodeCandidates(req)
	var lastErr error
	for _, dir := range candidates {
		exe := m.nodeExecutableIn(dir)
		if _, err := m.host.stat(exe); err != nil {
			continue
		}
		version, err := m.nodeVersionOf(ctx, exe)
		if err != nil {
			lastErr = err
			continue
		}
		if !versionAtLeast(version, req.nodeVersion) {
			lastErr = wrapIssue(ErrNodeUnavailable, "node",
				fmt.Sprintf("本机 Node %s 低于要求 %s", version, req.nodeVersion), true, nil)
			continue
		}
		inst, err := m.resolvePackageManager(ctx, req, dir, version, "local")
		if err != nil {
			lastErr = err
			continue
		}
		return &inst, nil
	}
	if lastErr == nil {
		lastErr = wrapIssue(ErrNodeUnavailable, "node", "未在本机找到 Node 可执行文件", true, nil)
	}
	return nil, lastErr
}

// nodeCandidates 汇总可能包含 node 可执行文件的目录，显式路径优先。
func (m *Manager) nodeCandidates(req nodeRequest) []string {
	var dirs []string
	if req.explicitPath != "" {
		p := req.explicitPath
		if info, err := m.host.stat(p); err == nil && !info.IsDir() {
			dirs = append(dirs, filepath.Dir(p))
		} else {
			dirs = append(dirs, p)
		}
	}
	if req.explicitPMDir != "" {
		dirs = append(dirs, req.explicitPMDir)
	}
	if p := m.envPath("PATH"); p != "" {
		for _, entry := range strings.Split(p, pathListSeparator()) {
			if entry != "" {
				dirs = append(dirs, entry)
			}
		}
	}
	if m.host.goos() == "windows" {
		if pf := m.envPath("ProgramFiles"); pf != "" {
			dirs = append(dirs, filepath.Join(pf, "nodejs"))
		}
		if la := m.envPath("LOCALAPPDATA"); la != "" {
			dirs = append(dirs, filepath.Join(la, "Programs", "nodejs"))
		}
	}
	return dirs
}

// envPath 读取环境变量，兼容空值。
func (m *Manager) envPath(name string) string {
	if m.host.getenv == nil {
		return ""
	}
	return m.host.getenv(name)
}

// nodeVersionOf 运行 node --version 获取版本；输出形如 v22.23.1。
func (m *Manager) nodeVersionOf(ctx context.Context, exe string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, defaultProbeTimeout)
	defer cancel()
	out, err := m.host.run(cctx, exe, "--version")
	if err != nil {
		return "", err
	}
	return normalizeVersion(out)
}

// resolvePackageManager 定位与 Node 配套的 npm/pnpm/yarn，返回可执行文件与版本。
// 优先使用 node 同目录的副本；本机复用时允许回退到 PATH 中的全局安装。
func (m *Manager) resolvePackageManager(ctx context.Context, req nodeRequest, nodeDir, nodeVersion, source string) (nodeInstall, error) {
	exe := findPackageManagerBinary(req.packageMgr, nodeDir, exeSuffix)
	if exe == "" && source == "local" && m.host.lookPath != nil {
		if p, err := m.host.lookPath(req.packageMgr); err == nil {
			exe = p
		}
	}
	if exe == "" {
		return nodeInstall{}, wrapIssue(ErrPackageManager, "packageManager",
			fmt.Sprintf("在 %s 下未找到 %s", nodeDir, req.packageMgr), false, nil)
	}
	inst := nodeInstall{
		version:   nodeVersion,
		nodeExe:   m.nodeExecutableIn(nodeDir),
		nodeDir:   nodeDir,
		pm:        req.packageMgr,
		pmExe:     exe,
		pmVersion: req.pmVersion,
		source:    source,
	}
	if req.pmVersion != "" {
		if v, err := m.packageManagerVersion(ctx, exe); err == nil && v != "" {
			inst.pmVersion = v
		}
	}
	return inst, nil
}

// packageManagerVersion 探测包管理器版本，失败返回空串。
func (m *Manager) packageManagerVersion(ctx context.Context, exe string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, defaultProbeTimeout)
	defer cancel()
	out, err := m.host.run(cctx, exe, "--version")
	if err != nil {
		return "", err
	}
	lines := strings.Fields(out)
	if len(lines) == 0 {
		return "", nil
	}
	return normalizeVersion(lines[len(lines)-1])
}

// findManagedNode 在数据目录中查找已安装且满足要求的受管 Node。
func (m *Manager) findManagedNode(ctx context.Context, req nodeRequest) (*nodeInstall, error) {
	roots := m.roots()
	entries, err := readDirNames(roots.runtimes)
	if err != nil {
		return nil, err
	}
	var lastErr error
	for _, name := range entries {
		if !strings.HasPrefix(name, "node-v") {
			continue
		}
		dir := filepath.Join(roots.runtimes, name)
		exe := m.nodeExecutableIn(dir)
		if _, err := m.host.stat(exe); err != nil {
			continue
		}
		version, err := m.nodeVersionOf(ctx, exe)
		if err != nil {
			lastErr = err
			continue
		}
		if !versionAtLeast(version, req.nodeVersion) {
			continue
		}
		inst, err := m.resolvePackageManager(ctx, req, dir, version, "managed")
		if err != nil {
			lastErr = err
			continue
		}
		return &inst, nil
	}
	return nil, lastErr
}
