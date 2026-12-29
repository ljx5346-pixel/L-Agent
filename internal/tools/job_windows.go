package tools

import (
	"fmt"
	"os/exec"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// job 封装一个带 JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE 的 Windows Job Object。
// 保留根进程句柄，用于取消时核对作业外后代的父子关系。
type job struct {
	handle windows.Handle
	root   windows.Handle
	pid    uint32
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
	h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return fmt.Errorf("打开进程 %d 失败: %w", pid, err)
	}
	if err := windows.AssignProcessToJobObject(j.handle, h); err != nil {
		_ = windows.CloseHandle(h)
		return fmt.Errorf("把进程 %d 纳入 Job Object 失败: %w", pid, err)
	}
	j.root, j.pid = h, pid
	return nil
}

// terminate 强制终止作业内的全部进程。
func (j *job) terminate() {
	if j == nil || j.handle == 0 {
		return
	}
	// 商店版 pwsh 启动的 cmd 可能在作业终止后仍占用输出管道，取消时补收这些后代。
	beforeSnapshot := time.Now().UnixNano()
	lookup := processChildren()
	_ = windows.TerminateJobObject(j.handle, 1)
	terminateDescendants(lookup, j.pid, j.root, beforeSnapshot)
}

func processChildren() map[uint32][]uint32 {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(snapshot)
	children := make(map[uint32][]uint32)
	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		children[entry.ParentProcessID] = append(children[entry.ParentProcessID], entry.ProcessID)
	}
	return children
}

// 快照中的 PID 可能已被复用，仅处理创建时间位于父进程生命周期内的子进程。
func terminateDescendants(tree map[uint32][]uint32, pid uint32, parent windows.Handle, beforeSnapshot int64) {
	if len(tree[pid]) == 0 {
		return
	}
	var start, end, kernel, user windows.Filetime
	if windows.GetProcessTimes(parent, &start, &end, &kernel, &user) != nil {
		return
	}
	until := beforeSnapshot
	if end != (windows.Filetime{}) {
		until = min(until, end.Nanoseconds())
	}
	children := tree[pid]
	delete(tree, pid)
	for _, child := range children {
		h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.PROCESS_TERMINATE, false, child)
		if err != nil {
			continue
		}
		var born, exited windows.Filetime
		if windows.GetProcessTimes(h, &born, &exited, &kernel, &user) == nil && born.Nanoseconds() >= start.Nanoseconds() && born.Nanoseconds() <= until {
			_ = windows.TerminateProcess(h, 1)
			terminateDescendants(tree, child, h, beforeSnapshot)
		}
		_ = windows.CloseHandle(h)
	}
}

// close 关闭作业句柄；KILL_ON_JOB_CLOSE 保证此时仍存活的进程全部终止。
func (j *job) close() {
	if j == nil || j.handle == 0 {
		return
	}
	_ = windows.CloseHandle(j.handle)
	if j.root != 0 {
		_ = windows.CloseHandle(j.root)
		j.root = 0
	}
	j.handle = 0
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
