//go:build windows

package browser

import (
	"fmt"
	"net/url"
	"os/exec"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	shell32DLL       = windows.NewLazySystemDLL("shell32.dll")
	procShellExecute = shell32DLL.NewProc("ShellExecuteW")
)

// OpenURL 使用 Windows 系统默认浏览器打开指定 http/https 登录地址。
// 直接调用 shell32 ShellExecuteW，避免经由 cmd.exe 解析导致的 & / 引号转义问题。
func OpenURL(rawURL string) error {
	if err := validateHTTPURL(rawURL); err != nil {
		return err
	}
	verb, err := windows.UTF16PtrFromString("open")
	if err != nil {
		return err
	}
	target, err := windows.UTF16PtrFromString(rawURL)
	if err != nil {
		return err
	}
	// ShellExecuteW 返回值 > 32 表示成功（HINSTANCE 历史语义）。
	r1, _, callErr := procShellExecute.Call(
		0,
		uintptr(unsafe.Pointer(verb)),
		uintptr(unsafe.Pointer(target)),
		0,
		0,
		uintptr(windows.SW_SHOWNORMAL),
	)
	if r1 <= 32 {
		return fmt.Errorf("打开系统默认浏览器失败（code=%d）: %v", r1, callErr)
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
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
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
