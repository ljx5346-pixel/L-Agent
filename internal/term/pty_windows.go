//go:build windows

package term

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

var procUpdateProcThreadAttribute = windows.NewLazySystemDLL("kernel32.dll").NewProc("UpdateProcThreadAttribute")

// job 封装带 JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE 的 Windows Job Object，
// 确保关闭终端或销毁管理器时整棵子进程树无残留。
type job struct {
	mu     sync.Mutex
	handle windows.Handle
}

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

func (j *job) assignProcess(proc windows.Handle) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.handle == 0 {
		return ErrClosed
	}
	if err := windows.AssignProcessToJobObject(j.handle, proc); err != nil {
		return fmt.Errorf("把进程纳入 Job Object 失败: %w", err)
	}
	return nil
}

func (j *job) terminate() {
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

type ptySession struct {
	pcMu     sync.Mutex
	hPC      windows.Handle
	pcClosed bool

	inputMu     sync.Mutex
	writeMu     sync.Mutex
	writeClosed bool
	writeWG     sync.WaitGroup

	handleMu sync.Mutex
	inWrite  windows.Handle
	outRead  windows.Handle
	proc     windows.Handle
	job      *job
}

func startPTY(workDir, command string, args []string, env map[string]string, cols, rows int) (*ptySession, error) {
	cmdLine, err := resolveCommandLine(command, args)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrStartFailed, err)
	}
	cmdLine16, err := windows.UTF16PtrFromString(cmdLine)
	if err != nil {
		return nil, fmt.Errorf("%w: 命令行含非法字符: %v", ErrStartFailed, err)
	}
	workDir16, err := windows.UTF16PtrFromString(workDir)
	if err != nil {
		return nil, fmt.Errorf("%w: 工作目录含非法字符: %v", ErrStartFailed, err)
	}
	envSlice, envPtr, err := buildEnvBlock(env)
	if err != nil {
		return nil, fmt.Errorf("%w: 构造环境变量失败: %v", ErrStartFailed, err)
	}

	var inRead, inWrite, outRead, outWrite windows.Handle
	if err := windows.CreatePipe(&inRead, &inWrite, nil, 0); err != nil {
		return nil, fmt.Errorf("%w: 创建输入管道失败: %v", ErrStartFailed, err)
	}
	if err := windows.CreatePipe(&outRead, &outWrite, nil, 0); err != nil {
		_ = windows.CloseHandle(inRead)
		_ = windows.CloseHandle(inWrite)
		return nil, fmt.Errorf("%w: 创建输出管道失败: %v", ErrStartFailed, err)
	}

	// 无论后续启动成功与否，均在返回前释放父进程侧的 PTY 端点句柄，确保 ClosePseudoConsole 后能触发 EOF。
	defer func() {
		if inRead != 0 {
			_ = windows.CloseHandle(inRead)
		}
		if outWrite != 0 {
			_ = windows.CloseHandle(outWrite)
		}
	}()

	var hPC windows.Handle
	size := windows.Coord{X: int16(cols), Y: int16(rows)}
	if err := windows.CreatePseudoConsole(size, inRead, outWrite, 0, &hPC); err != nil {
		_ = windows.CloseHandle(inWrite)
		_ = windows.CloseHandle(outRead)
		return nil, fmt.Errorf("%w: CreatePseudoConsole 失败: %v", ErrStartFailed, err)
	}

	cleanupOnErr := func() {
		windows.ClosePseudoConsole(hPC)
		_ = windows.CloseHandle(inWrite)
		_ = windows.CloseHandle(outRead)
	}

	j, err := newJob()
	if err != nil {
		cleanupOnErr()
		return nil, fmt.Errorf("%w: %v", ErrStartFailed, err)
	}

	attrList, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		j.close()
		cleanupOnErr()
		return nil, fmt.Errorf("%w: InitializeProcThreadAttributeList 失败: %v", ErrStartFailed, err)
	}
	defer attrList.Delete()

	// PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE 要求直接传入 HPCON 句柄值而非句柄指针；
	// 经 LazyProc.Call 传递 uintptr(hPC)，避免 uintptr->unsafe.Pointer 引发 GC 与 go vet 风险。
	r1, _, callErr := procUpdateProcThreadAttribute.Call(
		uintptr(unsafe.Pointer(attrList.List())),
		0,
		windows.PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE,
		uintptr(hPC),
		unsafe.Sizeof(hPC),
		0,
		0,
	)
	if r1 == 0 {
		j.close()
		cleanupOnErr()
		return nil, fmt.Errorf("%w: UpdateProcThreadAttribute 失败: %v", ErrStartFailed, callErr)
	}

	si := windows.StartupInfoEx{
		StartupInfo: windows.StartupInfo{
			Cb: uint32(unsafe.Sizeof(windows.StartupInfoEx{})),
			// 显式启用 STARTF_USESTDHANDLES 并保持 Std* 为 0，避免父进程（如后台服务）
			// 重定向后的管道句柄被子进程继承而绕过 ConPTY。
			Flags: windows.STARTF_USESTDHANDLES,
		},
		ProcThreadAttributeList: attrList.List(),
	}
	var pi windows.ProcessInformation
	flags := uint32(windows.EXTENDED_STARTUPINFO_PRESENT | windows.CREATE_UNICODE_ENVIRONMENT | windows.CREATE_SUSPENDED)
	err = windows.CreateProcess(
		nil,
		cmdLine16,
		nil,
		nil,
		false,
		flags,
		envPtr,
		workDir16,
		&si.StartupInfo,
		&pi,
	)
	runtime.KeepAlive(envSlice)
	runtime.KeepAlive(cmdLine16)
	runtime.KeepAlive(workDir16)
	if err != nil {
		j.close()
		cleanupOnErr()
		return nil, fmt.Errorf("%w: CreateProcessW 失败: %v", ErrStartFailed, err)
	}

	if err := j.assignProcess(pi.Process); err != nil {
		_ = windows.TerminateProcess(pi.Process, 1)
		_ = windows.CloseHandle(pi.Thread)
		_ = windows.CloseHandle(pi.Process)
		j.close()
		cleanupOnErr()
		return nil, fmt.Errorf("%w: %v", ErrStartFailed, err)
	}

	if _, err := windows.ResumeThread(pi.Thread); err != nil {
		j.terminate()
		_ = windows.CloseHandle(pi.Thread)
		_ = windows.CloseHandle(pi.Process)
		cleanupOnErr()
		return nil, fmt.Errorf("%w: ResumeThread 失败: %v", ErrStartFailed, err)
	}
	_ = windows.CloseHandle(pi.Thread)

	return &ptySession{
		hPC:     hPC,
		inWrite: inWrite,
		outRead: outRead,
		proc:    pi.Process,
		job:     j,
	}, nil
}

func (p *ptySession) read(buf []byte) (int, error) {
	if len(buf) == 0 {
		return 0, nil
	}
	var n uint32
	err := windows.ReadFile(p.outRead, buf, &n, nil)
	if err != nil {
		if errors.Is(err, windows.ERROR_BROKEN_PIPE) || errors.Is(err, windows.ERROR_PIPE_NOT_CONNECTED) {
			return int(n), io.EOF
		}
		return int(n), err
	}
	if n == 0 {
		return 0, io.EOF
	}
	return int(n), nil
}

func (p *ptySession) beginWrite() bool {
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	if p.writeClosed {
		return false
	}
	p.writeWG.Add(1)
	return true
}

func (p *ptySession) endWrite() {
	p.writeWG.Done()
}

func (p *ptySession) closeWriters() {
	p.writeMu.Lock()
	p.writeClosed = true
	p.writeMu.Unlock()
	p.writeWG.Wait()
}

func (p *ptySession) write(data []byte) error {
	// 同一管道同时只允许一笔写入，超时取消时不能误伤下一笔输入。
	p.inputMu.Lock()
	defer p.inputMu.Unlock()
	// 子进程停止消费时同步管道会一直等待。给大段粘贴留出 5 秒，取消后不重放已写入的前缀。
	done := make(chan struct{})
	deadline := time.Now().Add(5 * time.Second)
	timer := time.AfterFunc(time.Until(deadline), func() {
		_ = windows.CancelIoEx(p.inWrite, nil)
		close(done)
	})
	defer func() {
		if !timer.Stop() {
			<-done
		}
	}()
	for len(data) > 0 {
		if time.Now().After(deadline) {
			return errors.New("终端输入超时，请检查前台进程")
		}
		var written uint32
		err := windows.WriteFile(p.inWrite, data, &written, nil)
		if err != nil {
			if errors.Is(err, windows.ERROR_OPERATION_ABORTED) {
				return errors.New("终端输入超时，请检查前台进程")
			}
			if errors.Is(err, windows.ERROR_BROKEN_PIPE) || errors.Is(err, windows.ERROR_NO_DATA) {
				return ErrClosed
			}
			return fmt.Errorf("写入 ConPTY 输入失败: %w", err)
		}
		if written == 0 {
			return io.ErrShortWrite
		}
		data = data[written:]
	}
	return nil
}

func (p *ptySession) resize(cols, rows int) error {
	p.pcMu.Lock()
	defer p.pcMu.Unlock()
	if p.pcClosed || p.hPC == 0 {
		return ErrClosed
	}
	size := windows.Coord{X: int16(cols), Y: int16(rows)}
	if err := windows.ResizePseudoConsole(p.hPC, size); err != nil {
		return fmt.Errorf("ResizePseudoConsole 失败: %w", err)
	}
	return nil
}

func (p *ptySession) wait() (int, error) {
	event, err := windows.WaitForSingleObject(p.proc, windows.INFINITE)
	if err != nil {
		return -1, fmt.Errorf("等待进程退出失败: %w", err)
	}
	if event != windows.WAIT_OBJECT_0 {
		return -1, fmt.Errorf("等待进程退出返回异常状态: %d", event)
	}
	var code uint32
	if err := windows.GetExitCodeProcess(p.proc, &code); err != nil {
		return -1, fmt.Errorf("读取进程退出码失败: %w", err)
	}
	return int(code), nil
}

func (p *ptySession) terminate() {
	if p == nil {
		return
	}
	// 自然退出可能同时释放句柄，取出引用后由 job 自身串行化终止和关闭。
	p.handleMu.Lock()
	j := p.job
	p.handleMu.Unlock()
	j.terminate()
}

func (p *ptySession) closeConPTY() {
	if p == nil {
		return
	}
	p.pcMu.Lock()
	if p.pcClosed || p.hPC == 0 {
		p.pcMu.Unlock()
		return
	}
	p.pcClosed = true
	h := p.hPC
	p.hPC = 0
	p.pcMu.Unlock()
	windows.ClosePseudoConsole(h)
}

func (p *ptySession) closeHandles() {
	if p == nil {
		return
	}
	p.handleMu.Lock()
	inW := p.inWrite
	outR := p.outRead
	proc := p.proc
	j := p.job
	p.inWrite = 0
	p.outRead = 0
	p.proc = 0
	p.job = nil
	p.handleMu.Unlock()

	if inW != 0 {
		_ = windows.CloseHandle(inW)
	}
	if outR != 0 {
		_ = windows.CloseHandle(outR)
	}
	if proc != 0 {
		_ = windows.CloseHandle(proc)
	}
	if j != nil {
		j.close()
	}
}

func resolveCommandLine(command string, args []string) (string, error) {
	exe, err := exec.LookPath(command)
	if err != nil {
		return "", fmt.Errorf("找不到可执行命令 %q: %w", command, err)
	}
	var argv []string
	if ext := strings.ToLower(filepath.Ext(exe)); ext == ".cmd" || ext == ".bat" {
		comspec := os.Getenv("COMSPEC")
		if strings.TrimSpace(comspec) == "" {
			comspec = "cmd.exe"
		}
		argv = make([]string, 0, 3+len(args))
		argv = append(argv, comspec, "/c", exe)
		argv = append(argv, args...)
	} else {
		argv = make([]string, 0, 1+len(args))
		argv = append(argv, exe)
		argv = append(argv, args...)
	}
	return windows.ComposeCommandLine(argv), nil
}

// buildEnvBlock 把当前进程环境变量与自定义覆盖项合并为 CreateProcessW 所需的 UTF-16 环境块。
func buildEnvBlock(overrides map[string]string) ([]uint16, *uint16, error) {
	merged := make(map[string]string)
	for _, entry := range os.Environ() {
		k, v, ok := strings.Cut(entry, "=")
		if !ok || k == "" {
			continue
		}
		merged[strings.ToUpper(k)] = k + "=" + v
	}
	// 后台服务可能从无色的命令行环境启动。内置 xterm 支持真彩色，仍允许预设显式覆盖。
	delete(merged, "NO_COLOR")
	merged["TERM"] = "TERM=xterm-256color"
	merged["COLORTERM"] = "COLORTERM=truecolor"
	for k, v := range overrides {
		if k == "" || strings.ContainsAny(k, "=\x00") || strings.ContainsRune(v, '\x00') {
			return nil, nil, fmt.Errorf("环境变量键值对非法: %q", k)
		}
		merged[strings.ToUpper(k)] = k + "=" + v
	}
	entries := make([]string, 0, len(merged))
	for _, entry := range merged {
		entries = append(entries, entry)
	}
	slices.SortFunc(entries, func(a, b string) int {
		return strings.Compare(strings.ToUpper(a), strings.ToUpper(b))
	})

	var block strings.Builder
	for _, entry := range entries {
		block.WriteString(entry)
		block.WriteByte(0)
	}
	block.WriteByte(0)
	encoded := utf16.Encode([]rune(block.String()))
	if len(encoded) == 0 {
		encoded = []uint16{0, 0}
	}
	return encoded, &encoded[0], nil
}
