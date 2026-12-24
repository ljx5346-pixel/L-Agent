// Package browser 提供渠道登录所需的浏览器探测、系统浏览器拉起、
// 本地回环 OAuth 回调服务器与轻量级 CDP 网页登录会话驱动。
//
// 本包保持零 CGO、不引入重型第三方依赖，且不依赖 internal/core、internal/daemon 或 internal/desktop。
//
// 部分设计与实现翻译/借鉴自 JetHub（MIT License, Copyright (c) 2026 Jet）：
// chromium-session.ts。
package browser

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// 环境变量覆盖名：按优先级依次检查。
const (
	EnvBrowserPath      = "MYAGENT_CHROME_PATH"
	EnvFallbackBrowser  = "CHROME_PATH"
	DeployNotFound      = "browser-not-found"
	DeploySpawnFailed   = "browser-spawn-failed"
)

// BrowserInfo 描述探测到的本机 Chromium 内核浏览器可执行文件。
type BrowserInfo struct {
	Path   string
	Name   string
	IsEdge bool
}

// BrowserDeploymentError 表示本机浏览器缺失或无法启动等部署级故障（重试无效）。
// 上层据此避免把本机环境问题误记为上游接口或验证码信誉退避。
type BrowserDeploymentError struct {
	Kind         string // browser-not-found 或 browser-spawn-failed
	TriedPaths   []string
	Message      string
	FriendlyHint string
	Cause        error
}

func (e *BrowserDeploymentError) Error() string {
	if e == nil {
		return "<nil>"
	}
	if e.Cause != nil && !strings.Contains(e.Message, e.Cause.Error()) {
		return fmt.Sprintf("%s: %v", e.Message, e.Cause)
	}
	return e.Message
}

func (e *BrowserDeploymentError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// IsDeploymentError 判断错误是否属于浏览器部署级故障。
func IsDeploymentError(err error) bool {
	var de *BrowserDeploymentError
	return errors.As(err, &de)
}

// IsEdgeExecutable 判断浏览器可执行文件路径是否指向 Microsoft Edge。
// 只按文件名判定，避免路径中包含 Edge 字样的第三方目录误判。
func IsEdgeExecutable(exePath string) bool {
	base := strings.ToLower(filepath.Base(exePath))
	return base == "msedge.exe" || base == "microsoft edge" || base == "microsoft-edge"
}

// FindBrowser 按优先级探测本机已安装的 Chrome / Chromium / Brave / Edge 可执行文件。
// overridePath 非空时优先检查该路径；其次检查环境变量 MYAGENT_CHROME_PATH / CHROME_PATH。
func FindBrowser(overridePath string) (BrowserInfo, error) {
	candidates := Candidates(overridePath)
	tried := make([]string, 0, len(candidates))
	for _, cand := range candidates {
		if cand == "" || !filepath.IsAbs(cand) {
			continue
		}
		tried = append(tried, cand)
		info, err := os.Stat(cand)
		if err != nil || info.IsDir() {
			continue
		}
		return BrowserInfo{
			Path:   cand,
			Name:   browserDisplayName(cand),
			IsEdge: IsEdgeExecutable(cand),
		}, nil
	}

	hint := fmt.Sprintf("未在本机检测到可用的 Edge 或 Chrome 浏览器，请安装 Microsoft Edge / Google Chrome，或设置环境变量 %s 指定浏览器可执行文件路径", EnvBrowserPath)
	return BrowserInfo{}, &BrowserDeploymentError{
		Kind:         DeployNotFound,
		TriedPaths:   tried,
		Message:      "未找到可用的 Chromium 内核浏览器",
		FriendlyHint: hint,
	}
}

// Candidates 返回当前平台的浏览器可执行文件候选路径列表（按优先级去重）。
func Candidates(overridePath string) []string {
	var list []string
	add := func(p string) {
		p = strings.TrimSpace(strings.Trim(p, `"`))
		if p == "" {
			return
		}
		for _, existing := range list {
			if strings.EqualFold(existing, p) {
				return
			}
		}
		list = append(list, p)
	}

	if overridePath != "" {
		add(overridePath)
	}
	if env := strings.TrimSpace(os.Getenv(EnvBrowserPath)); env != "" {
		add(env)
	}
	if env := strings.TrimSpace(os.Getenv(EnvFallbackBrowser)); env != "" {
		add(env)
	}

	home, _ := os.UserHomeDir()
	switch runtime.GOOS {
	case "windows":
		for _, p := range windowsBrowserCandidates(home) {
			add(p)
		}
	case "darwin":
		for _, p := range macBrowserCandidates(home) {
			add(p)
		}
	default:
		for _, p := range linuxBrowserCandidates(home) {
			add(p)
		}
	}
	return list
}

func windowsBrowserCandidates(home string) []string {
	var out []string
	appendIfRoot := func(root string, elems ...string) {
		root = strings.TrimSpace(root)
		if root == "" {
			return
		}
		parts := append([]string{root}, elems...)
		out = append(out, filepath.Join(parts...))
	}

	// ① Scoop 显式根目录与 PATH 反推根目录（覆盖自定义 root_path 迁移到其它盘的场景）。
	if scoop := strings.TrimSpace(os.Getenv("SCOOP")); scoop != "" {
		appendIfRoot(scoop, "apps", "chromium", "current", "chrome.exe")
	}
	if scoopGlobal := strings.TrimSpace(os.Getenv("SCOOP_GLOBAL")); scoopGlobal != "" {
		appendIfRoot(scoopGlobal, "apps", "chromium", "current", "chrome.exe")
	}
	if scoopFromPath := scoopRootFromPath(os.Getenv("PATH")); scoopFromPath != "" {
		appendIfRoot(scoopFromPath, "apps", "chromium", "current", "chrome.exe")
	}
	if home != "" {
		appendIfRoot(filepath.Join(home, "scoop"), "apps", "chromium", "current", "chrome.exe")
	}

	pf := os.Getenv("PROGRAMFILES")
	pf86 := os.Getenv("PROGRAMFILES(X86)")
	localApp := os.Getenv("LOCALAPPDATA")

	// ② Google Chrome（系统级与用户级）。
	appendIfRoot(pf, "Google", "Chrome", "Application", "chrome.exe")
	appendIfRoot(pf86, "Google", "Chrome", "Application", "chrome.exe")
	appendIfRoot(localApp, "Google", "Chrome", "Application", "chrome.exe")

	// ③ Chromium。
	appendIfRoot(localApp, "Chromium", "Application", "chrome.exe")
	appendIfRoot(pf, "Chromium", "Application", "chrome.exe")

	// ④ Brave。
	appendIfRoot(pf, "BraveSoftware", "Brave-Browser", "Application", "brave.exe")
	appendIfRoot(pf86, "BraveSoftware", "Brave-Browser", "Application", "brave.exe")
	appendIfRoot(localApp, "BraveSoftware", "Brave-Browser", "Application", "brave.exe")

	// ⑤ Microsoft Edge（Windows 系统普遍自带，兜底保障可用）。
	appendIfRoot(pf86, "Microsoft", "Edge", "Application", "msedge.exe")
	appendIfRoot(pf, "Microsoft", "Edge", "Application", "msedge.exe")
	appendIfRoot(localApp, "Microsoft", "Edge", "Application", "msedge.exe")

	return out
}

func scoopRootFromPath(rawPath string) string {
	for _, entry := range filepath.SplitList(rawPath) {
		dir := strings.TrimSpace(strings.Trim(entry, `"`))
		if dir == "" {
			continue
		}
		if !strings.EqualFold(filepath.Base(dir), "shims") {
			continue
		}
		if fileExists(filepath.Join(dir, "scoop.cmd")) || fileExists(filepath.Join(dir, "scoop.ps1")) {
			return filepath.Dir(dir)
		}
	}
	return ""
}

func macBrowserCandidates(home string) []string {
	bundles := [][2]string{
		{"Google Chrome.app", "Google Chrome"},
		{"Chromium.app", "Chromium"},
		{"Microsoft Edge.app", "Microsoft Edge"},
		{"Brave Browser.app", "Brave Browser"},
	}
	roots := []string{"/Applications"}
	if home != "" {
		roots = append(roots, filepath.Join(home, "Applications"))
	}
	var out []string
	for _, b := range bundles {
		for _, root := range roots {
			out = append(out, filepath.Join(root, b[0], "Contents", "MacOS", b[1]))
		}
	}
	return out
}

func linuxBrowserCandidates(home string) []string {
	out := []string{
		"/usr/bin/google-chrome",
		"/usr/bin/google-chrome-stable",
		"/opt/google/chrome/chrome",
		"/usr/bin/chromium",
		"/usr/bin/chromium-browser",
		"/snap/bin/chromium",
		"/usr/bin/microsoft-edge",
		"/usr/bin/brave-browser",
	}
	if home != "" {
		out = append(out, filepath.Join(home, ".local", "share", "flatpak", "exports", "bin", "org.chromium.Chromium"))
	}
	return out
}

func browserDisplayName(exePath string) string {
	base := strings.ToLower(filepath.Base(exePath))
	switch {
	case base == "msedge.exe" || base == "microsoft edge" || base == "microsoft-edge":
		return "Microsoft Edge"
	case strings.Contains(base, "brave"):
		return "Brave"
	case strings.Contains(base, "chromium"):
		return "Chromium"
	default:
		return "Google Chrome"
	}
}

func fileExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}
