package executor

import (
	"fmt"
	"os/exec"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// job 封装一个带 JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE 的 Windows Job Object。
// 子进程及其全部后代进程都留在该作业内：超时、取消或句柄关闭时整棵进程树一并终止。
// 与 internal/tools 中的同名实现等价；internal/executor 不得依赖 internal/tools，故在此独立保留一份。
type job struct {
	mu     sync.Mutex
	handle windows.Handle
}

// newJob 创建匿名作业对象并设置关闭句柄即终止全部进程的限制。
func newJob() (*job, error) {
	h, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, fmt.Errorf("创建 Job Object 失败: %w", err)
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
		return nil, fmt.Errorf("设置 Job Object 限制失败: %w", err)
	}
	return &job{handle: h}, nil
}

// assign 把指定进程纳入作业；进程须处于挂起状态，避免其先行派生出逃逸作业的后代进程。
func (j *job) assign(pid uint32) error {
	h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, pid)
	if err != nil {
		return fmt.Errorf("打开进程 %d 失败: %w", pid, err)
	}
	defer windows.CloseHandle(h)

	if err := windows.AssignProcessToJobObject(j.handle, h); err != nil {
		return fmt.Errorf("把进程 %d 纳入 Job Object 失败: %w", pid, err)
	}
	return nil
}

// terminate 强制终止作业内的全部进程。
func (j *job) terminate() {
	if j == nil {
		return
	}
	j.mu.Lock()
	h := j.handle
	j.mu.Unlock()
	if h == 0 {
		return
	}
	_ = windows.TerminateJobObject(h, 1)
}

// close 关闭作业句柄；KILL_ON_JOB_CLOSE 保证此时仍存活的进程全部终止。
func (j *job) close() {
	if j == nil {
		return
	}
	j.mu.Lock()
	h := j.handle
	j.handle = 0
	j.mu.Unlock()
	if h == 0 {
		return
	}
	_ = windows.CloseHandle(h)
}

// jobBasicAccountingInfo 对应 Win32 JOBOBJECT_BASIC_ACCOUNTING_INFORMATION。
type jobBasicAccountingInfo struct {
	TotalUserTime             int64
	TotalKernelTime           int64
	ThisPeriodTotalUserTime   int64
	ThisPeriodTotalKernelTime int64
	TotalPageFaultCount       uint32
	TotalProcesses            uint32
	ActiveProcesses           uint32
	TotalTerminatedProcesses  uint32
}

// queryAccounting 查询作业内当前存活进程数与累计 CPU 时间（100ns 单位）。
func (j *job) queryAccounting() (activeProcs uint32, cpuTotal int64, ok bool) {
	if j == nil {
		return 0, 0, false
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.handle == 0 {
		return 0, 0, false
	}
	var info jobBasicAccountingInfo
	var retLen uint32
	err := windows.QueryInformationJobObject(
		j.handle,
		windows.JobObjectBasicAccountingInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
		&retLen,
	)
	if err != nil {
		return 0, 0, false
	}
	return info.ActiveProcesses, info.TotalUserTime + info.TotalKernelTime, true
}

// startInJob 以挂起方式启动命令，纳入新建作业后恢复其主线程。
// 失败时终止已启动的进程并关闭作业，不留残余进程。
func startInJob(cmd *exec.Cmd) (*job, error) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	// CREATE_SUSPENDED 让进程在纳入作业前不执行任何代码；CREATE_NO_WINDOW 避免后台服务弹出控制台窗口。
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_SUSPENDED | windows.CREATE_NO_WINDOW

	j, err := newJob()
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

// resumeMainThread 恢复指定进程的主线程。
// os/exec 在 CreateProcess 返回后即关闭线程句柄，故此处经线程快照重新定位主线程。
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
				return fmt.Errorf("打开主线程 %d 失败: %w", entry.ThreadID, err)
			}
			_, resumeErr := windows.ResumeThread(h)
			_ = windows.CloseHandle(h)
			if resumeErr != nil {
				return fmt.Errorf("恢复主线程 %d 失败: %w", entry.ThreadID, resumeErr)
			}
			return nil
		}
		if err := windows.Thread32Next(snap, &entry); err != nil {
			return fmt.Errorf("未找到进程 %d 的主线程: %w", pid, err)
		}
	}
}
