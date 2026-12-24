//go:build windows

package runtime

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// procJob 封装带 JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE 的 Windows Job Object，
// 复用 internal/term 的进程树托管思路，确保关闭租约、重建驱动或退出 daemon 时
// Vite 与其派生的 esbuild/子进程整棵树一并回收。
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
		return ErrClosed
	}
	proc, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, pid)
	if err != nil {
		return fmt.Errorf("打开子进程 %d 失败: %w", pid, err)
	}
	defer windows.CloseHandle(proc)
	if err := windows.AssignProcessToJobObject(h, proc); err != nil {
		return fmt.Errorf("将进程 %d 纳入 Job Object 失败: %w", pid, err)
	}
	return nil
}

func (j *procJob) terminate() {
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
	_ = windows.TerminateJobObject(h, 1)
	_ = windows.CloseHandle(h)
}

func (j *procJob) close() {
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

// managedProc 托管一个普通驱动子进程（无 ConPTY，使用标准管道传输 NDJSON 事件）
// 并绑定独立 Job Object 回收整棵进程树。
type managedProc struct {
	cmd   *exec.Cmd
	job   *procJob
	stdin io.WriteCloser

	stdout io.ReadCloser
	stderr io.ReadCloser

	stopOnce sync.Once
	waitOnce sync.Once
	waitDone chan struct{}
	exitCode int
	waitErr  error
}

type procSpec struct {
	Executable string
	Args       []string
	WorkDir    string
	Env        []string
	KeepStdin  bool
}

func startManagedProc(spec procSpec) (*managedProc, error) {
	if strings.TrimSpace(spec.Executable) == "" {
		return nil, fmt.Errorf("%w: 可执行文件路径不能为空", ErrStartFailed)
	}
	cmd := exec.Command(spec.Executable, spec.Args...)
	cmd.Dir = spec.WorkDir
	if len(spec.Env) > 0 {
		cmd.Env = spec.Env
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: windows.CREATE_NO_WINDOW,
	}

	var (
		stdin io.WriteCloser
		err   error
	)
	if spec.KeepStdin {
		stdin, err = cmd.StdinPipe()
		if err != nil {
			return nil, fmt.Errorf("%w: 创建 stdin 管道失败: %v", ErrStartFailed, err)
		}
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		if stdin != nil {
			_ = stdin.Close()
		}
		return nil, fmt.Errorf("%w: 创建 stdout 管道失败: %v", ErrStartFailed, err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		if stdin != nil {
			_ = stdin.Close()
		}
		_ = stdout.Close()
		return nil, fmt.Errorf("%w: 创建 stderr 管道失败: %v", ErrStartFailed, err)
	}

	job, err := newProcJob()
	if err != nil {
		if stdin != nil {
			_ = stdin.Close()
		}
		_ = stdout.Close()
		_ = stderr.Close()
		return nil, fmt.Errorf("%w: %v", ErrStartFailed, err)
	}

	if err := cmd.Start(); err != nil {
		job.close()
		if stdin != nil {
			_ = stdin.Close()
		}
		_ = stdout.Close()
		_ = stderr.Close()
		return nil, fmt.Errorf("%w: 启动驱动子进程失败: %v", ErrStartFailed, err)
	}
	if err := job.assign(uint32(cmd.Process.Pid)); err != nil {
		// 纳入作业失败时立即终止已启动子进程，避免脱离进程树管控。
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		job.close()
		if stdin != nil {
			_ = stdin.Close()
		}
		return nil, fmt.Errorf("%w: %v", ErrStartFailed, err)
	}

	p := &managedProc{
		cmd:      cmd,
		job:      job,
		stdin:    stdin,
		stdout:   stdout,
		stderr:   stderr,
		waitDone: make(chan struct{}),
		exitCode: -1,
	}
	return p, nil
}

// runWait 等待子进程结束并释放 Job Object；须在 stdout/stderr 读完或并行读时调用。
func (p *managedProc) wait() (int, error) {
	p.waitOnce.Do(func() {
		defer close(p.waitDone)
		err := p.cmd.Wait()
		p.job.close()
		if p.stdin != nil {
			_ = p.stdin.Close()
		}
		p.waitErr = err
		if err == nil {
			p.exitCode = 0
			return
		}
		var exitErr *exec.ExitError
		if err != nil {
			if ee, ok := err.(*exec.ExitError); ok {
				exitErr = ee
			}
		}
		if exitErr != nil {
			p.exitCode = exitErr.ExitCode()
		} else {
			p.exitCode = -1
		}
	})
	<-p.waitDone
	return p.exitCode, p.waitErr
}

// stop 优雅关闭（先关闭 stdin 触发 driver --watch-stdin 自行退出），超时后通过 Job Object 强杀整棵进程树。
func (p *managedProc) stop(gracefulWait time.Duration) {
	if p == nil {
		return
	}
	p.stopOnce.Do(func() {
		if p.stdin != nil {
			_ = p.stdin.Close()
		}
		if gracefulWait > 0 {
			timer := time.NewTimer(gracefulWait)
			select {
			case <-p.waitDone:
				timer.Stop()
				return
			case <-timer.C:
			}
		}
		p.job.terminate()
		if p.cmd.Process != nil {
			_ = p.cmd.Process.Kill()
		}
	})
}

// kill 立即终止整棵进程树，不等待优雅退出。
func (p *managedProc) kill() {
	p.stop(0)
}

// runManagedCommand 同步执行一次性受管子进程（如 vite build），按行回调 stdout/stderr，
// 上下文取消时通过 Job Object 立即终止整棵进程树。
func runManagedCommand(ctx context.Context, spec procSpec, onStdout, onStderr func(line string)) (int, error) {
	p, err := startManagedProc(spec)
	if err != nil {
		return -1, err
	}

	doneCancel := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			p.kill()
		case <-doneCancel:
		}
	}()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		scanLines(p.stdout, onStdout)
	}()
	go func() {
		defer wg.Done()
		scanLines(p.stderr, onStderr)
	}()

	wg.Wait()
	code, waitErr := p.wait()
	close(doneCancel)
	if ctx.Err() != nil {
		return code, ctx.Err()
	}
	return code, waitErr
}

func scanLines(r io.Reader, fn func(line string)) {
	if r == nil {
		return
	}
	scanner := bufio.NewScanner(r)
	// 单行诊断或构建事件可能包含较长堆栈与文件清单，放宽缓冲区至 2 MiB。
	buf := make([]byte, 64*1024)
	scanner.Buffer(buf, 2*1024*1024)
	for scanner.Scan() {
		if fn != nil {
			fn(scanner.Text())
		}
	}
}
