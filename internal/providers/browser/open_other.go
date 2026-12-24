//go:build !windows

package browser

import (
	"fmt"
	"net/url"
	"os/exec"
	"runtime"
	"strings"
)

// OpenURL 使用系统默认浏览器打开指定 http/https 登录地址。
func OpenURL(rawURL string) error {
	if err := validateHTTPURL(rawURL); err != nil {
		return err
	}
	var cmd *exec.Cmd
	if runtime.GOOS == "darwin" {
		cmd = exec.Command("open", rawURL)
	} else {
		cmd = exec.Command("xdg-open", rawURL)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("打开系统默认浏览器失败: %w", err)
	}
	return nil
}

// OpenURLInBrowser 直接使用指定浏览器可执行文件打开登录 URL；browserPath 为空时自动探测。
func OpenURLInBrowser(browserPath, rawURL string) error {
	if err := validateHTTPURL(rawURL); err != nil {
		return err
	}
	if strings.TrimSpace(browserPath) == "" {
		info, err := FindBrowser("")
		if err != nil {
			return err
		}
		browserPath = info.Path
	}
	cmd := exec.Command(browserPath, rawURL)
	if err := cmd.Start(); err != nil {
		return &BrowserDeploymentError{
			Kind:         DeploySpawnFailed,
			Message:      fmt.Sprintf("拉起浏览器 %s 失败", browserPath),
			FriendlyHint: "无法启动本机浏览器，请复制登录链接手动在浏览器中打开",
			Cause:        err,
		}
	}
	return nil
}

func validateHTTPURL(rawURL string) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return fmt.Errorf("无效的登录地址: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("仅允许打开 http/https 地址，收到协议 %q", u.Scheme)
	}
	if u.Host == "" {
		return fmt.Errorf("登录地址缺少主机名: %q", rawURL)
	}
	return nil
}
