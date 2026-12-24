//go:build !windows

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
)

type managedProc struct {
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	stdout   io.ReadCloser
	stderr   io.ReadCloser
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
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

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
	if err := cmd.Start(); err != nil {
		if stdin != nil {
			_ = stdin.Close()
		}
		_ = stdout.Close()
		_ = stderr.Close()
		return nil, fmt.Errorf("%w: 启动驱动子进程失败: %v", ErrStartFailed, err)
	}
	return &managedProc{
		cmd:      cmd,
		stdin:    stdin,
		stdout:   stdout,
		stderr:   stderr,
		waitDone: make(chan struct{}),
		exitCode: -1,
	}, nil
}

func (p *managedProc) wait() (int, error) {
	p.waitOnce.Do(func() {
		defer close(p.waitDone)
		err := p.cmd.Wait()
		if p.stdin != nil {
			_ = p.stdin.Close()
		}
		p.waitErr = err
		if err == nil {
			p.exitCode = 0
			return
		}
		if ee, ok := err.(*exec.ExitError); ok {
			p.exitCode = ee.ExitCode()
		} else {
			p.exitCode = -1
		}
	})
	<-p.waitDone
	return p.exitCode, p.waitErr
}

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
		if p.cmd.Process != nil {
			_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
			_ = p.cmd.Process.Kill()
		}
	})
}

func (p *managedProc) kill() { p.stop(0) }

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
	buf := make([]byte, 64*1024)
	scanner.Buffer(buf, 2*1024*1024)
	for scanner.Scan() {
		if fn != nil {
			fn(scanner.Text())
		}
	}
}
