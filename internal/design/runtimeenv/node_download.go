package runtimeenv

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"strings"
)

// nodeDist 描述一个平台可下载的 Node 发行包命名规则。
// osName 与 arch 采用 Node 发行包的命名（win/x64），而非 Go 的 windows/amd64。
type nodeDist struct {
	platform string
	arch     string
	osName   string
	ext      string
}

// distFor 按 "windows/amd64" 形式返回发行包命名规则；不支持的平台返回错误。
func distFor(platform string) (nodeDist, error) {
	parts := strings.Split(platform, "/")
	if len(parts) != 2 {
		return nodeDist{}, wrapIssue(ErrUnsupportedPlatform, "platform", fmt.Sprintf("平台标识非法: %s", platform), false, nil)
	}
	goos, goarch := parts[0], parts[1]
	var osName, arch string
	switch goos {
	case "windows":
		osName = "win"
	case "linux":
		osName = "linux"
	case "darwin":
		osName = "darwin"
	default:
		return nodeDist{}, wrapIssue(ErrUnsupportedPlatform, "platform", fmt.Sprintf("不支持的平台: %s", platform), false, nil)
	}
	switch goarch {
	case "amd64":
		arch = "x64"
	case "arm64":
		arch = "arm64"
	default:
		return nodeDist{}, wrapIssue(ErrUnsupportedPlatform, "platform", fmt.Sprintf("不支持的平台: %s", platform), false, nil)
	}
	ext := "tar.gz"
	if osName == "win" {
		ext = "zip"
	}
	return nodeDist{platform: platform, arch: arch, osName: osName, ext: ext}, nil
}

// nodeDownloadBase 是官方发行包下载根地址；可由 MYAGENT_NODE_MIRROR 或管理器覆盖。
const nodeDownloadBase = "https://nodejs.org/dist"

// downloadNode 下载、校验并原子安装指定版本的 Node 到用户数据目录，返回安装信息。
func (m *Manager) downloadNode(ctx context.Context, req nodeRequest) (*nodeInstall, error) {
	dist, err := distFor(req.platform)
	if err != nil {
		return nil, err
	}
	version := req.nodeVersion
	base := strings.TrimRight(m.downloadBase(), "/")
	tag := "v" + version
	archiveName := fmt.Sprintf("node-%s-%s-%s.%s", tag, dist.osName, dist.arch, dist.ext)
	archiveURL := fmt.Sprintf("%s/%s/%s", base, tag, archiveName)
	// 官方 SHASUMS256.txt 列出同一版本全部平台的归档摘要。
	sumsURL := fmt.Sprintf("%s/%s/SHASUMS256.txt", base, tag)

	dlCtx, cancel := context.WithTimeout(ctx, req.downloadTimeout)
	defer cancel()
	sums, err := m.host.fetch(dlCtx, sumsURL)
	if err != nil {
		return nil, wrapIssue(ErrInstallFailed, "node", "下载 Node 校验清单失败", true, err)
	}
	expected, ok := findChecksum(string(sums), archiveName)
	if !ok {
		return nil, wrapIssue(ErrChecksumMismatch, "node", "校验清单中未找到 "+archiveName, false, nil)
	}
	archive, err := m.host.fetch(dlCtx, archiveURL)
	if err != nil {
		return nil, wrapIssue(ErrInstallFailed, "node", "下载 Node 安装包失败", true, err)
	}
	actual := sha256Hex(archive)
	if !strings.EqualFold(actual, expected) {
		return nil, wrapIssue(ErrChecksumMismatch, "node",
			fmt.Sprintf("Node 安装包摘要不一致：期望 %s，实际 %s", expected, actual), true, nil)
	}

	roots := m.roots()
	if err := m.ensureRoot(roots.runtimes); err != nil {
		return nil, wrapIssue(ErrInstallFailed, "node", "创建安装目录失败", false, err)
	}
	m.cleanStaleParts(roots.runtimes, m.now())
	target := filepath.Join(roots.runtimes, "node-v"+version+"-"+dist.osName+"-"+dist.arch)
	if err := m.installNodeArchive(ctx, roots.runtimes, target, archive, dist, req); err != nil {
		return nil, err
	}
	exe := filepath.Join(target, "node"+exeSuffix)
	versionOut, err := m.nodeVersionOf(ctx, exe)
	if err != nil {
		_ = m.host.removeAll(target)
		return nil, wrapIssue(ErrInstallFailed, "node", "安装后的 Node 无法运行", true, err)
	}
	inst, err := m.resolvePackageManager(ctx, req, target, versionOut, "managed")
	if err != nil {
		_ = m.host.removeAll(target)
		return nil, err
	}
	return &inst, nil
}

// installNodeArchive 在临时目录解压，再原子改名为正式目录；失败时清理临时项。
func (m *Manager) installNodeArchive(ctx context.Context, runtimesDir, target string, archive []byte, dist nodeDist, req nodeRequest) error {
	stage, err := m.stageDir(runtimesDir, downloadPartPrefix+"node-")
	if err != nil {
		return wrapIssue(ErrInstallFailed, "node", "创建安装暂存目录失败", false, err)
	}
	defer m.cleanupStage(stage)
	archivePath := filepath.Join(stage, "archive."+dist.ext)
	if err := m.host.writeFile(archivePath, archive, 0o600); err != nil {
		return wrapIssue(ErrInstallFailed, "node", "写入 Node 安装包失败", false, err)
	}
	extractDir := filepath.Join(stage, "extract")
	if err := m.ensureRoot(extractDir); err != nil {
		return wrapIssue(ErrInstallFailed, "node", "创建解压目录失败", false, err)
	}
	extractCtx, cancel := context.WithTimeout(ctx, req.installTimeout)
	defer cancel()
	if err := extractArchive(extractCtx, archivePath, extractDir, dist.ext); err != nil {
		if ctxErr := normalizeCause(ctx, err); ctxErr != err {
			return ctxErr
		}
		return wrapIssue(ErrInstallFailed, "node", "解压 Node 安装包失败", true, err)
	}
	// 官方压缩包内带一层 node-<ver>-<os>-<arch> 目录，定位实际可执行文件所在目录。
	inner := extractDir
	if entries, err := readDirNames(extractDir); err == nil && len(entries) == 1 {
		candidate := filepath.Join(extractDir, entries[0])
		if info, err := m.host.stat(candidate); err == nil && info.IsDir() {
			inner = candidate
		}
	}
	if _, err := m.host.stat(m.nodeExecutableIn(inner)); err != nil {
		return wrapIssue(ErrInstallFailed, "node", "安装包结构异常，未找到 node 可执行文件", false, nil)
	}
	if err := m.publishDir(inner, target); err != nil {
		return wrapIssue(ErrInstallFailed, "node", "发布 Node 安装目录失败", false, err)
	}
	return nil
}

// nodeExecutableIn 返回目录内 Node 可执行文件路径：Windows 在根目录，
// 类 Unix 官方包位于 bin/ 子目录。
func (m *Manager) nodeExecutableIn(dir string) string {
	name := "node" + exeSuffix
	direct := filepath.Join(dir, name)
	if _, err := m.host.stat(direct); err == nil {
		return direct
	}
	return filepath.Join(dir, "bin", name)
}

// downloadBase 返回 Node 下载根地址，支持 MYAGENT_NODE_MIRROR 覆盖（如内网镜像）。
func (m *Manager) downloadBase() string {
	if m.downloadBaseOverride != "" {
		return m.downloadBaseOverride
	}
	if v := strings.TrimSpace(m.envPath("MYAGENT_NODE_MIRROR")); v != "" {
		return v
	}
	return nodeDownloadBase
}

// buildEnv 生成子进程环境：在既有 PATH 前插入 Node 目录，并显式提供管理器路径变量，
// 不改系统 PATH，不影响用户全局环境。
func buildEnv(base []string, extra map[string]string, nodeDir, pmExe string) []string {
	sep := pathListSeparator()
	env := make([]string, 0, len(base)+len(extra)+4)
	seen := make(map[string]bool, len(extra))
	hasPath := false
	for _, kv := range base {
		key, val, ok := strings.Cut(kv, "=")
		if !ok {
			env = append(env, kv)
			continue
		}
		if strings.EqualFold(key, "PATH") {
			hasPath = true
			if nodeDir != "" && !pathHasDir(val, nodeDir, sep) {
				val = nodeDir + sep + val
			}
		}
		if v, over := extra[key]; over {
			val = v
			seen[key] = true
		}
		env = append(env, key+"="+val)
	}
	for _, k := range sortedKeys(extra) {
		if seen[k] {
			continue
		}
		env = append(env, k+"="+extra[k])
	}
	if nodeDir != "" {
		if !hasPath {
			env = append(env, "PATH="+nodeDir)
		}
		env = append(env, "MYAGENT_NODE_DIR="+nodeDir)
	}
	if pmExe != "" {
		env = append(env, "MYAGENT_PACKAGE_MANAGER="+pmExe)
	}
	return env
}

// pathHasDir 判断 PATH 值中是否已包含指定目录。
func pathHasDir(pathVal, dir, sep string) bool {
	for _, part := range strings.Split(pathVal, sep) {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if strings.EqualFold(filepath.Clean(part), filepath.Clean(dir)) {
			return true
		}
	}
	return false
}

// sha256Hex 计算字节摘要。
func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// findPackageManagerBinary 返回 nodeDir 下指定包管理器的可执行路径，找不到返回空串。
func findPackageManagerBinary(pm, nodeDir, suffix string) string {
	// Windows 上 npm 以 npm.cmd 形式提供；pnpm/yarn 由 Corepack 在 node 同目录提供
	// （pnpm.cmd / yarn.cmd）或用户全局安装提供。
	var names []string
	switch pm {
	case PackageManagerNPM:
		if suffix == ".exe" {
			names = []string{"npm.cmd", "npm.exe", "npm"}
		} else {
			names = []string{"npm"}
		}
	case PackageManagerPNPM:
		if suffix == ".exe" {
			names = []string{"pnpm.cmd", "pnpm.exe", "pnpm"}
		} else {
			names = []string{"pnpm"}
		}
	case PackageManagerYarn:
		if suffix == ".exe" {
			names = []string{"yarn.cmd", "yarn.exe", "yarn"}
		} else {
			names = []string{"yarn"}
		}
	default:
		return ""
	}
	if p, ok := findExecutable([]string{nodeDir, filepath.Join(nodeDir, "bin")}, names); ok {
		return p
	}
	// 本机复用时包管理器可能安装在其他全局位置；受管 Node 只认 node 同目录的副本，
	// 避免误用与本机 Node 版本不匹配的包管理器。
	return ""
}

// lockFileExists 判断项目锁文件或清单是否存在；由 lock.go 提供。
