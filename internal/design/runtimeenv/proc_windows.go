//go:build windows

package runtimeenv

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const exeSuffix = ".exe"

// hideWindow 禁止 Node 与包管理器子进程弹出控制台窗口。
func hideWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
}

// resolveLaunch 返回实际启动的命令与参数。
// Windows 下 CreateProcess 不能直接把 .cmd/.bat 当作映像启动，npm/pnpm/yarn 垫片
// 必须经 cmd.exe /c 执行；参数仍按各参数独立传入，避免整条命令行被 shell 重新拼接。
func resolveLaunch(name string, args []string) (string, []string) {
	ext := strings.ToLower(filepath.Ext(name))
	if ext != ".cmd" && ext != ".bat" {
		return name, args
	}
	comspec := strings.TrimSpace(os.Getenv("COMSPEC"))
	if comspec == "" {
		comspec = "cmd.exe"
	}
	argv := make([]string, 0, 3+len(args))
	argv = append(argv, "/c", name)
	argv = append(argv, args...)
	return comspec, argv
}

// procJob 封装带 JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE 的 Windows Job Object，
// 沿用 internal/term 的进程退出约定：取消或超时时终止整棵子进程树，
// 句柄关闭后不留残留进程（npm.cmd 会派生 cmd.exe 与 node 子进程）。
type procJob struct {
	mu     sync.Mutex
	handle windows.Handle
}

func newProcJob() (*procJob, error) {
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
	return &procJob{handle: h}, nil
}

func (j *procJob) assign(pid uint32) error {
	if j == nil {
		return nil
	}
	j.mu.Lock()
	h := j.handle
	j.mu.Unlock()
	if h == 0 {
		return fmt.Errorf("Job Object 已关闭")
	}
	proc, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, pid)
	if err != nil {
		return fmt.Errorf("打开进程 %d 失败: %w", pid, err)
	}
	defer windows.CloseHandle(proc)
	return windows.AssignProcessToJobObject(h, proc)
}

func (j *procJob) terminate() {
	if j == nil {
		return
	}
	j.mu.Lock()
	h := j.handle
	j.mu.Unlock()
	if h != 0 {
		_ = windows.TerminateJobObject(h, 1)
	}
}

func (j *procJob) close() {
	if j == nil {
		return
	}
	j.mu.Lock()
	h := j.handle
	j.handle = 0
	j.mu.Unlock()
	if h != 0 {
		_ = windows.CloseHandle(h)
	}
}

// runProcess 启动子进程并纳入 Job Object，取消或超时时整棵进程树一并终止。
// 返回合并输出与等待错误；进程退出后关闭 Job Object 回收可能残留的后代进程。
func runProcess(ctx context.Context, name string, args []string, dir string, env []string) ([]byte, error) {
	exe, argv := resolveLaunch(name, args)
	cmd := exec.CommandContext(ctx, exe, argv...)
	hideWindow(cmd)
	if dir != "" {
		cmd.Dir = dir
	}
	if len(env) > 0 {
		cmd.Env = env
	}
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf

	j, err := newProcJob()
	if err != nil {
		// 无法创建 Job Object 时退化为仅终止直接子进程，仍保证不阻塞调用方。
		err = cmd.Run()
		return buf.Bytes(), err
	}
	defer j.close()
	cmd.Cancel = func() error {
		j.terminate()
		if cmd.Process != nil {
			return cmd.Process.Kill()
		}
		return nil
	}
	if err := cmd.Start(); err != nil {
		return buf.Bytes(), err
	}
	// 启动后立即纳入作业；进程退出前由 Cancel 终止整棵进程树。
	_ = j.assign(uint32(cmd.Process.Pid))
	err = cmd.Wait()
	return buf.Bytes(), err
}
