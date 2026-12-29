//go:build windows

package browser

import (
	"fmt"
	"os/exec"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32DLL                    = windows.NewLazySystemDLL("user32.dll")
	procEnumWindows              = user32DLL.NewProc("EnumWindows")
	procGetWindowThreadProcessID = user32DLL.NewProc("GetWindowThreadProcessId")
	procGetWindowLongPtrW        = user32DLL.NewProc("GetWindowLongPtrW")
	procSetWindowLongPtrW        = user32DLL.NewProc("SetWindowLongPtrW")
)

const (
	gwlExStyle     = ^uintptr(19) // -20 (GWL_EXSTYLE)
	wsExToolWindow = uintptr(0x00000080)
	wsExAppWindow  = uintptr(0x00040000)
	wsExNoActivate = uintptr(0x08000000)
)

// processJob 封装带 JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE 的 Windows Job Object，
// 确保 Chromium 多进程树（browser / gpu / renderer / utility）随会话关闭整棵终止，不留孤儿。
type processJob struct {
	handle windows.Handle
}

func startBrowserProcess(cmd *exec.Cmd, hideWindow bool) (*processJob, error) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_SUSPENDED
	if hideWindow {
		cmd.SysProcAttr.HideWindow = true
	}

	j, err := newProcessJob()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		j.close()
		return nil, err
	}
	if err := j.assign(uint32(cmd.Process.Pid)); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		j.close()
		return nil, err
	}
	if err := resumeMainThread(uint32(cmd.Process.Pid)); err != nil {
		j.terminate()
		_ = cmd.Wait()
		j.close()
		return nil, err
	}
	return j, nil
}

func newProcessJob() (*processJob, error) {
	h, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, fmt.Errorf("创建浏览器 Job Object 失败: %w", err)
	}
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(
		h,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	); err != nil {
		_ = windows.CloseHandle(h)
		return nil, fmt.Errorf("设置浏览器 Job Object 限制失败: %w", err)
	}
	return &processJob{handle: h}, nil
}

func (j *processJob) assign(pid uint32) error {
	h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, pid)
	if err != nil {
		return fmt.Errorf("打开浏览器进程 %d 失败: %w", pid, err)
	}
	defer windows.CloseHandle(h)
	if err := windows.AssignProcessToJobObject(j.handle, h); err != nil {
		return fmt.Errorf("将浏览器进程 %d 纳入 Job Object 失败: %w", pid, err)
	}
	return nil
}

func (j *processJob) terminate() {
	if j == nil || j.handle == 0 {
		return
	}
	_ = windows.TerminateJobObject(j.handle, 1)
}

func (j *processJob) close() {
	if j == nil || j.handle == 0 {
		return
	}
	_ = windows.CloseHandle(j.handle)
	j.handle = 0
}

func resumeMainThread(pid uint32) error {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return fmt.Errorf("创建线程快照失败: %w", err)
	}
	defer windows.CloseHandle(snap)

	var entry windows.ThreadEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	if err := windows.Thread32First(snap, &entry); err != nil {
		return fmt.Errorf("读取线程快照失败: %w", err)
	}
	for {
		if entry.OwnerProcessID == pid {
			h, err := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, entry.ThreadID)
			if err != nil {
				return fmt.Errorf("打开浏览器主线程 %d 失败: %w", entry.ThreadID, err)
			}
			_, resumeErr := windows.ResumeThread(h)
			_ = windows.CloseHandle(h)
			if resumeErr != nil {
				return fmt.Errorf("恢复浏览器主线程 %d 失败: %w", entry.ThreadID, resumeErr)
			}
			return nil
		}
		if err := windows.Thread32Next(snap, &entry); err != nil {
			return fmt.Errorf("未找到浏览器进程 %d 的主线程: %w", pid, err)
		}
	}
}

// hideWindowFromTaskbarCB 是 EnumWindows 的包级回调单例，避免每次调用
// syscall.NewCallback 永久占用 Go Windows 运行时固定 2000 槽位的全局回调表。
var hideWindowFromTaskbarCB = syscall.NewCallback(func(hwnd uintptr, lparam uintptr) uintptr {
	target := uint32(lparam)
	if target == 0 {
		return 1
	}
	var wpid uint32
	_, _, _ = procGetWindowThreadProcessID.Call(hwnd, uintptr(unsafe.Pointer(&wpid)))
	if wpid != target {
		return 1
	}
	before, _, _ := procGetWindowLongPtrW.Call(hwnd, gwlExStyle)
	if before == 0 {
		return 1
	}
	next := (before | wsExToolWindow | wsExNoActivate) &^ wsExAppWindow
	_, _, _ = procSetWindowLongPtrW.Call(hwnd, gwlExStyle, next)
	return 1
})

// hideWindowFromTaskbar 为指定 PID 的顶级窗口加上 WS_EX_TOOLWINDOW | WS_EX_NOACTIVATE
// 并移除 WS_EX_APPWINDOW，避免后台隐身会话在 Windows 任务栏闪烁。
// 属于尽力而为的体验优化，失败时静默忽略。
func hideWindowFromTaskbar(pid int) {
	if pid <= 0 {
		return
	}
	_, _, _ = procEnumWindows.Call(hideWindowFromTaskbarCB, uintptr(uint32(pid)))
}
