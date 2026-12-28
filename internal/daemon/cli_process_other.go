//go:build !windows

package daemon

// 非 Windows 环境仅检查应用托管的任务和终端。
func cliProcessRunning(string) (bool, error) {
	return false, nil
}
