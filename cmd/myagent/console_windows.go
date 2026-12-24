//go:build windows

package main

import (
	"os"

	"golang.org/x/sys/windows"
)

const (
	// attachParentProcess 即 ATTACH_PARENT_PROCESS（0xFFFFFFFF），把控制台接到调用方进程所在控制台。
	attachParentProcess = 0xFFFFFFFF
	// fileTypeDisk 对应重定向到文件的标准句柄。
	fileTypeDisk = 0x0001
	// fileTypeChar 对应控制台字符设备，是唯一可安全视为"未重定向"的句柄类型。
	fileTypeChar = 0x0002
	// fileTypePipe 对应被父进程用管道接走的标准句柄。
	fileTypePipe = 0x0003
	// fileTypeUnknown 是 GetFileType 的失败返回值，说明句柄无效或已关闭。
	fileTypeUnknown = 0x0000
)

var (
	kernel32          = windows.NewLazySystemDLL("kernel32.dll")
	procAttachConsole = kernel32.NewProc("AttachConsole")
	procGetFileType   = kernel32.NewProc("GetFileType")
)

// attachParentConsole 仅在命中 CLI 子命令时调用，为以 -H=windowsgui 编译的进程接回调用方终端。
// 桌面端路径不调用本函数，双击启动时 Windows 内核根本不创建控制台，因此不存在黑框闪现。
func attachParentConsole() {
	// stdout / stderr 已被父进程重定向到管道或文件时（含 myagent dispatch 经管道取 JSON），
	// 句柄承载真实数据，替换成控制台设备会把结果写丢，因此整个重定向场景直接交还控制权。
	if stdoutRedirected() || stderrRedirected() {
		return
	}

	// 父进程无控制台（如资源管理器直接启动）时 AttachConsole 返回 0，静默忽略。
	if r, _, _ := procAttachConsole.Call(uintptr(attachParentProcess)); r == 0 {
		return
	}

	rebindStdStream(&os.Stdout, windows.STD_OUTPUT_HANDLE, "CONOUT$")
	rebindStdStream(&os.Stderr, windows.STD_ERROR_HANDLE, "CONOUT$")
	rebindStdStream(&os.Stdin, windows.STD_INPUT_HANDLE, "CONIN$")
}

// rebindStdStream 在对应标准句柄既非管道也非文件时打开控制台设备，让 fmt 输出与输入重新落到父终端。
// os.Stdin / os.Stdout / os.Stderr 是包级变量，此处按指针改写，确保后续 fmt.Printf 与 os.Exit 前的输出生效。
func rebindStdStream(target **os.File, stdHandle int, device string) {
	if _, ok := fileTypeOf(stdHandle); ok {
		return
	}
	f, err := os.OpenFile(device, os.O_RDWR, 0)
	if err != nil {
		return
	}
	*target = f
}

// stdoutRedirected 判断 os.Stdout 是否已被重定向到管道或文件。
func stdoutRedirected() bool { return streamRedirected(windows.STD_OUTPUT_HANDLE) }

// stderrRedirected 判断 os.Stderr 是否已被重定向到管道或文件。
func stderrRedirected() bool { return streamRedirected(windows.STD_ERROR_HANDLE) }

// streamRedirected 以 GetFileType 判定标准句柄指向的类型：FILE_TYPE_DISK 与 FILE_TYPE_PIPE
// 都说明父进程已经把输出接到了别处，必须保留原句柄；控制台字符设备与无效句柄返回 false。
func streamRedirected(stdHandle int) bool {
	t, ok := fileTypeOf(stdHandle)
	if !ok {
		return false
	}
	return t == fileTypeDisk || t == fileTypePipe
}

// fileTypeOf 返回标准句柄的 GetFileType 结果；句柄缺失或类型无法识别时 ok 为 false。
func fileTypeOf(stdHandle int) (uint32, bool) {
	h, err := windows.GetStdHandle(uint32(stdHandle))
	if err != nil || h == windows.InvalidHandle || h == 0 {
		return 0, false
	}
	t, _, _ := procGetFileType.Call(uintptr(h))
	if uint32(t) == fileTypeUnknown {
		return 0, false
	}
	return uint32(t), true
}
