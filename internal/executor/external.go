package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"

	"github.com/ljx5346-pixel/L-Agent/internal/logwatch"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
	"golang.org/x/sys/windows"
)

// ExternalKind 是外部执行器的模板名，取值与架构设计表 5-1 的执行器名及 executor_templates 表的 name 一致。
// 它只在调用方按名字选模板时有意义；具体命令形态一律取自模板，本包不按名字分支。
type ExternalKind string

// 内置执行器模板的模板名取值；数据库里新增的自定义模板直接用其 name 即可。
const (
	ExternalClaude ExternalKind = "claude"
	ExternalAgy    ExternalKind = "agy"
	ExternalAgyWSL ExternalKind = "agy-wsl"
	ExternalCodex  ExternalKind = "codex"
	ExternalKimi   ExternalKind = "kimi"
)

const (
	// DefaultExternalIdleTimeout 是外部执行器的默认空闲超时，与架构设计表 5-2 的 900 秒一致。
	DefaultExternalIdleTimeout = 15 * time.Minute
	// maxCommandLineUnits 是命令行长度上限（UTF-16 码元）。Windows 的硬上限为 32767，
	// 此处留出余量给程序名与结尾 NUL，超出即改走 stdin 投递提示词。
	maxCommandLineUnits = 30000
	// externalKillGrace 是强制终止进程树后等待 Wait 返回的宽限时间，到点即放弃等待。
	externalKillGrace = 2 * time.Second
	// externalWaitDelay 是主进程退出后仍等待输出管道收尾的上限，防止后代进程持有管道导致 Wait 无限阻塞。
	externalWaitDelay = 5 * time.Second
	// stdoutCaptureBytes 是为结果提取保留的 stdout 尾部字节数，结果信封总在输出末尾。
	stdoutCaptureBytes = 8 << 20
	// stderrTailLines 是 StderrTail 保留的末尾行数。
	stderrTailLines = 20
	// maxPendingLineBytes 是单行未换行时的缓冲上限，超过即强制切行，避免缓冲无限增长。
	maxPendingLineBytes = 4 << 20
)

var (
	// ErrUnsupportedKind 表示请求的外部执行器类型不在支持范围内。
	ErrUnsupportedKind = errors.New("executor: 不支持的外部执行器类型")
	// ErrInvalidCoord 表示下发坐标的引号不配对，无法切分为参数。
	ErrInvalidCoord = errors.New("executor: 下发坐标格式非法")
	// ErrPromptTooLong 表示提示词超出命令行长度上限，且该执行器不支持从 stdin 读取提示词。
	ErrPromptTooLong = errors.New("executor: 提示词超出命令行长度上限")
	// ErrBatchShim 表示只找到批处理垫片，且该执行器没有可用的 stdin 提示词通道。
	ErrBatchShim = errors.New("executor: 执行器只以批处理垫片形式存在，参数会被 cmd.exe 重新解析")
	// ErrInvalidTemplate 表示执行器模板自身不完整，无法渲染出可执行的命令行。
	ErrInvalidTemplate = errors.New("executor: 执行器模板不合法")
)

// ExternalRequest 是一次外部执行器调用的全部入参。
type ExternalRequest struct {
	// Kind 是模板名：按名字从 Templates 查模板，取得命令形态、投递方式与结果提取规则。
	Kind ExternalKind
	// Template 是直接给出的模板，非空时优先于 Kind；用于调用方自己拼出的临时模板。
	Template *store.ExecutorTemplateConfig
	// Templates 是下发器模板仓库（executor_templates 表）；为空时退回内置缺省模板。
	// 每次解析直接查库，不做内存缓存，因此模板改动立即生效。
	Templates store.ExecutorRepo
	// Coord 是整段下发坐标（如 `--model claude-opus-5-5`、`-p dev-pro-sol`），
	// 按空白切分为参数后原样并入命令行，坐标值本身不拆开重拼。
	Coord string
	// ProjectDir 是项目根绝对路径，同时作为子进程工作目录。
	ProjectDir string
	// Prompt 是下发给执行器的任务提示词。
	Prompt string
	// SchemaPath 是结果 schema 文件路径；模板未声明 require_schema 时可为空。
	SchemaPath string
	// Slice 是切片编号（如 S03），用于给 WSL 侧提示词临时文件命名。
	Slice string
	// LogPath 是执行器日志落盘路径，stdout 与 stderr 逐行写入该文件。
	LogPath string
	// ResultPath 是结构化结果落盘路径；result_mode 为 file 的模板把它作为输出文件参数。
	ResultPath string
	// IdleTimeout 是空闲超时，输出流连续这么久没有新行即终止整棵进程树；非正数取 DefaultExternalIdleTimeout。
	IdleTimeout time.Duration
	// OnLine 在读到每一行输出时回调，在输出读取协程上串行调用，不得阻塞。
	OnLine func(line string)
	// Follower 是可选的直推跟随器，非空时每行输出额外调用 PushRawLine，不经磁盘轮询。
	Follower *logwatch.Follower
	// Contract 是本次执行的结果契约；nil 时按 dev-pro 六字段校验以兼容旧调用方。
	Contract *ResultContract
	// OnProbeReady 在外部子进程启动后回调，提供按需复核进程存活与 CPU 活跃度的探针函数。
	OnProbeReady func(probe func(ctx context.Context) ProcessProbeResult)
}

// ProcessProbeResult 是外部执行器静默复核时的进程与 CPU 探针结果。
type ProcessProbeResult struct {
	Alive           bool
	ActiveProcesses int
	CPUActive       bool
	Detail          string
}

// ExternalOutcome 是一次外部执行器调用的结果。
type ExternalOutcome struct {
	// Outcome 是按结果契约校验后的统一输出；文本与自定义 schema 模式以此为准。
	Outcome *Outcome
	// Result 是校验通过的结构化结果；仅 dev-pro 模式且校验通过时非空。
	Result *Result
	// ExitCode 是子进程退出码；进程未取得退出状态时为 -1。
	ExitCode int
	// Elapsed 是从启动到结束的耗时。
	Elapsed time.Duration
	// TimedOut 表示因空闲超时被终止。
	TimedOut bool
	// Cancelled 表示因 ctx 取消被终止。
	Cancelled bool
	// StderrTail 是 stderr 末尾若干行，供失败排查。
	StderrTail string
	// Err 是执行器异常退出或结果校验失败的错误；Result 非空时为 nil。
	Err error
}

// externalCommand 描述一次调用的可执行文件名、参数、环境变量与标准输入内容。
type externalCommand struct {
	name  string
	args  []string
	env   []string
	stdin string
}

// RunExternal 按模板启动外部执行器子进程（命令形态见 dev-pro 执行器下发协议第 4 节），
// 在 Job Object 托管下实时读取输出并落盘，结束后提取并校验结构化结果。
// 模板取自 req.Template，其次按 req.Kind 从 req.Templates 查库，未提供仓库时用内置默认模板。
// 返回的 error 只表示执行器未能启动（参数或环境错误）；启动之后的失败记在 ExternalOutcome.Err。
func RunExternal(ctx context.Context, req ExternalRequest) (*ExternalOutcome, error) {
	name, tpl, err := resolveTemplate(ctx, req, req.Templates)
	if err != nil {
		return nil, err
	}
	resolvedTpl, usesSchema := ResolveTaskTemplate(tpl, req.Contract)
	if err := validateExternalRequest(req, name, resolvedTpl, usesSchema); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if req.IdleTimeout <= 0 {
		req.IdleTimeout = resolvedTpl.idleTimeout()
	}

	exe, isBatch := resolveExecutable(resolvedTpl.Command)
	spec, err := buildExternalCommand(ctx, name, resolvedTpl, req, isBatch)
	if err != nil {
		return nil, err
	}

	logFile, err := openLogFile(req.LogPath)
	if err != nil {
		return nil, err
	}
	defer logFile.Close()

	idle := newIdleWatch(req.IdleTimeout)
	sink := &lineSink{
		log:      logFile,
		onLine:   req.OnLine,
		follower: req.Follower,
		idle:     idle,
		stdout:   &tailBuffer{limit: stdoutCaptureBytes},
		stderr:   &lineTail{limit: stderrTailLines},
	}
	stdout := &lineWriter{sink: sink}
	stderr := &lineWriter{sink: sink, isStderr: true}

	cmd := exec.Command(exe, spec.args...)
	cmd.Dir = req.ProjectDir
	cmd.Env = spec.env
	cmd.Stdin = strings.NewReader(spec.stdin)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.WaitDelay = externalWaitDelay

	started := time.Now()
	j, err := startInJob(cmd)
	if err != nil {
		return nil, fmt.Errorf("executor: 启动外部执行器 %s 失败: %w", name, err)
	}
	if req.OnProbeReady != nil {
		pidFile := ""
		if resolvedTpl.WSL {
			pidFile = wslPidFilePath(req.LogPath)
		}
		req.OnProbeReady(makeExternalProbe(j, resolvedTpl.WSL, pidFile))
	}

	waitDone := make(chan error, 1)
	go func() { waitDone <- cmd.Wait() }()

	var (
		waitErr   error
		reaped    bool
		timedOut  bool
		cancelled bool
	)
	for !reaped && !timedOut && !cancelled {
		if idle.expired() {
			timedOut = true
			j.terminate()
			waitErr, reaped = waitWithGrace(waitDone)
			break
		}
		timer := time.NewTimer(idle.remaining())
		select {
		case waitErr = <-waitDone:
			reaped = true
		case <-ctx.Done():
			cancelled = true
			j.terminate()
			waitErr, reaped = waitWithGrace(waitDone)
		case <-timer.C:
			// 计时器到点后回环复核最后活跃时间，避免与刚到达的输出竞争导致误判超时。
		}
		timer.Stop()
	}
	idle.stop()
	// 关闭作业句柄后仍存活的进程由 KILL_ON_JOB_CLOSE 兜底终止，不会留下孤儿进程。
	j.close()
	if !reaped {
		// 作业关闭后给管道读取协程短暂收尾时间，确保进程退出前的尾行排空。
		waitErr, reaped = waitWithTimeout(waitDone, 200*time.Millisecond)
	}

	stdout.flush()
	stderr.flush()
	_ = logFile.Sync()

	outcome := &ExternalOutcome{
		ExitCode:   exitCodeOf(cmd, reaped),
		Elapsed:    time.Since(started),
		TimedOut:   timedOut,
		Cancelled:  cancelled,
		StderrTail: sink.stderr.String(),
	}

	switch {
	case timedOut:
		outcome.Err = fmt.Errorf("executor: 外部执行器 %s 空闲超过 %s，已强制终止全部子进程", name, req.IdleTimeout)
		return outcome, nil
	case cancelled:
		outcome.Err = fmt.Errorf("executor: 外部执行器 %s 已取消，已强制终止全部子进程", name)
		return outcome, nil
	case outcome.ExitCode != 0:
		if waitErr == nil {
			waitErr = errors.New("未取得退出原因")
		}
		outcome.Err = fmt.Errorf("executor: 外部执行器 %s 异常退出（退出码 %d）: %w", name, outcome.ExitCode, waitErr)
		return outcome, nil
	}

	extOutcome, verr := ExtractExternalOutcome(resolvedTpl, req.Contract, req.ResultPath, sink.stdout.String())
	if verr != nil {
		outcome.Err = fmt.Errorf("executor: 外部执行器 %s 的结果不可用: %w", name, verr)
		return outcome, nil
	}
	if err := writeExternalOutcome(req.ResultPath, extOutcome); err != nil {
		outcome.Err = err
		return outcome, nil
	}
	outcome.Outcome = extOutcome
	outcome.Result = extOutcome.Result
	return outcome, nil
}

// validateExternalRequest 校验入参完整性；任一项不满足都属于执行器未启动的环境错误。
func validateExternalRequest(req ExternalRequest, name string, tpl Template, usesSchema bool) error {
	if strings.TrimSpace(tpl.Command) == "" {
		return fmt.Errorf("%w: %s 的 command 为空", ErrInvalidTemplate, name)
	}
	if strings.TrimSpace(req.Prompt) == "" {
		return errors.New("executor: Prompt 不能为空")
	}
	if info, err := os.Stat(req.ProjectDir); err != nil || !info.IsDir() {
		return fmt.Errorf("executor: 项目目录不存在或不是目录: %s", req.ProjectDir)
	}
	if req.LogPath == "" {
		return errors.New("executor: LogPath 不能为空")
	}
	if req.ResultPath == "" {
		return errors.New("executor: ResultPath 不能为空")
	}
	// 仅在模板与任务模式共同需要 schema 时要求文件存在，普通文本任务跳过。
	if usesSchema {
		if info, err := os.Stat(req.SchemaPath); err != nil || info.IsDir() {
			return fmt.Errorf("executor: 结果 schema 文件不存在: %s", req.SchemaPath)
		}
	}
	return nil
}

// buildExternalCommand 按模板渲染出可执行文件名、参数表、环境与标准输入内容。
// 提示词按模板的 prompt_mode 投递：arg 走命令行参数，stdin 与 stdin_agy_stream 走标准输入，
// file 写入临时文件并以路径参数传出；命令行超长或可执行文件是批处理垫片时，配置了 stdin_args
// 的模板自动改走 stdin 通道；模板声明 WSL 时改由 wsl.exe 起登录 shell 执行。
func buildExternalCommand(ctx context.Context, name string, tpl Template, req ExternalRequest, forceStdin bool) (*externalCommand, error) {
	coord, err := splitCoord(req.Coord)
	if err != nil {
		return nil, err
	}

	slots := newTemplateSlots(req)
	slots.multi[phCoord] = coord
	// WSL 模板经 wsl.exe 执行：路径类占位符转成 /mnt/<盘符>/... 形式，提示词改走临时文件，
	// 正文因此不进入 Windows 命令行，也不受 wsl.exe 参数转义影响。
	program := ""
	if tpl.WSL {
		if err := slots.toWSL(); err != nil {
			return nil, err
		}
		program = wslProgram(ctx, name, req.Templates)
	}
	// 模板需要提示词文件时（WSL 固定需要，file 投递方式与引用 {prompt_file} 的模板同样需要）先写盘。
	if tpl.WSL || tpl.PromptMode == store.PromptModeFile || referencesPlaceholder(tpl, phPromptFile) {
		if err := slots.writePrompt(req.LogPath, req.Slice, req.Prompt); err != nil {
			return nil, err
		}
		if tpl.WSL {
			slots.values[phPromptFile] = slots.wslPromptFile
		} else {
			slots.values[phPromptFile] = slots.promptFile
		}
	}

	spec := &externalCommand{name: tpl.Command, env: templateEnv(tpl)}

	// WSL 模板的提示词一律经临时文件投递，走脚本渲染，不再看 stdin_args。
	if tpl.WSL {
		pidFileWSL := ""
		if pidPath := wslPidFilePath(req.LogPath); pidPath != "" {
			if converted, convErr := toWSLPath(pidPath); convErr == nil {
				pidFileWSL = converted
			}
		}
		return buildWSLCommand(tpl, program, slots, spec, pidFileWSL)
	}

	// stdin 两种投递方式不渲染 args：命令行取 stdin_args，提示词内容由调用方写入标准输入。
	if tpl.PromptMode == store.PromptModeStdin || tpl.PromptMode == store.PromptModeStdinAgyStream {
		return buildStdinCommand(name, tpl, slots, spec)
	}

	withPrompt, err := renderArgs(tpl.Args, slots.values, slots.multi)
	if err != nil {
		return nil, err
	}
	if !forceStdin && commandLineUnits(spec.name, withPrompt) <= maxCommandLineUnits {
		spec.args = withPrompt
		return spec, nil
	}
	if len(tpl.StdinArgs) == 0 {
		if forceStdin {
			return nil, fmt.Errorf("%w: %s 只提供批处理垫片且未配置 stdin_args", ErrBatchShim, name)
		}
		return nil, fmt.Errorf("%w: %s 的提示词须作为命令行参数，请缩短提示词", ErrPromptTooLong, name)
	}
	return buildStdinCommand(name, tpl, slots, spec)
}

// buildStdinCommand 渲染 stdin 投递方式的命令行：参数取模板的 stdin_args，提示词内容写入标准输入。
func buildStdinCommand(name string, tpl Template, slots *templateSlots, spec *externalCommand) (*externalCommand, error) {
	if len(tpl.StdinArgs) == 0 {
		return nil, fmt.Errorf("%w: %s 未配置 stdin_args", ErrInvalidTemplate, name)
	}
	rendered, err := renderArgs(tpl.StdinArgs, slots.values, slots.multi)
	if err != nil {
		return nil, err
	}
	stdin, err := stdinPayload(tpl, rendered, slots.values[phPrompt])
	if err != nil {
		return nil, err
	}
	spec.args = rendered
	spec.stdin = stdin
	return spec, nil
}

// buildWSLCommand 让 WSL 直接启动登录 Bash。脚本只走标准输入，避免外层 shell 提前展开
// 读取提示词的命令替换，把 dev-pro 约束里的换行和管道符解释成命令。
func buildWSLCommand(tpl Template, program string, slots *templateSlots, spec *externalCommand, pidFileWSL string) (*externalCommand, error) {
	inner, err := renderArgs(stripWSLShellPrefix(tpl.Args), slots.values, slots.multi)
	if err != nil {
		return nil, err
	}
	script, err := buildWSLScript(tpl, program, slots.values[phProject], inner, slots.wslPromptFile, pidFileWSL)
	if err != nil {
		return nil, err
	}
	spec.args = []string{"--exec", "bash", "-l", "-s", "--"}
	spec.stdin = script
	return spec, nil
}

func wslPidFilePath(logPath string) string {
	trimmed := strings.TrimSpace(logPath)
	if trimmed == "" {
		return ""
	}
	return trimmed + ".wslpid"
}

const (
	probeSampleInterval = 2 * time.Second
	// 10ms（单位 100ns），低于此值认为采样窗口内进程树基本没有消耗 CPU。
	winCPUActiveThreshold = 100_000
)

// makeExternalProbe 构造外部执行器的按需活性探针：
// Windows 原生执行器直接查询 Job Object 进程数与 CPU 增量；
// WSL 执行器优先在 Linux 侧通过 /proc 查询该 PID 进程树的存活数与 CPU jiffies 增量，失败时回退到 Windows Job Object。
func makeExternalProbe(j *job, isWSL bool, pidFile string) func(ctx context.Context) ProcessProbeResult {
	return func(ctx context.Context) ProcessProbeResult {
		if isWSL && pidFile != "" {
			if res, ok := probeWSLProcessTree(ctx, pidFile); ok {
				return res
			}
		}
		return probeWindowsJob(ctx, j)
	}
}

func probeWindowsJob(ctx context.Context, j *job) ProcessProbeResult {
	procs1, cpu1, ok := j.queryAccounting()
	if !ok {
		return ProcessProbeResult{Alive: false, Detail: "作业句柄已关闭或无法查询"}
	}
	if procs1 == 0 {
		return ProcessProbeResult{Alive: false, ActiveProcesses: 0, Detail: "作业内已无存活进程"}
	}
	timer := time.NewTimer(probeSampleInterval)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ProcessProbeResult{Alive: true, ActiveProcesses: int(procs1), CPUActive: true, Detail: "探测被取消"}
	case <-timer.C:
	}
	procs2, cpu2, ok := j.queryAccounting()
	if !ok || procs2 == 0 {
		return ProcessProbeResult{Alive: false, ActiveProcesses: 0, Detail: "采样结束时作业内已无存活进程"}
	}
	delta := cpu2 - cpu1
	cpuActive := delta >= winCPUActiveThreshold
	detail := fmt.Sprintf("存活进程 %d，2s 内 CPU 耗时 %.1fms", procs2, float64(delta)/10000.0)
	return ProcessProbeResult{
		Alive:           true,
		ActiveProcesses: int(procs2),
		CPUActive:       cpuActive,
		Detail:          detail,
	}
}

// probeWSLProcessTree 通过 wsl.exe 轻量采样 Linux 侧进程树的存活进程数与 CPU jiffies 增量。
// 仅在静默达到阈值时触发，平时不产生额外 WSL 调用。
func probeWSLProcessTree(ctx context.Context, pidFile string) (ProcessProbeResult, bool) {
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		return ProcessProbeResult{}, false
	}
	pidStr := strings.TrimSpace(string(raw))
	pid, err := strconv.Atoi(pidStr)
	if err != nil || pid <= 0 {
		return ProcessProbeResult{}, false
	}
	probeCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()

	// 在 Linux 侧采样两次（间隔 2s）：遍历以 root PID 为根的进程树，累加 /proc/<p>/stat 第 14、15 项（utime+stime）。
	script := fmt.Sprintf(`
sample() {
  local root=%d
  if [ ! -d "/proc/$root" ]; then
    echo "0 0"
    return
  fi
  awk -v root="$root" '
  BEGIN {
    cmd = "ps -eo pid=,ppid="
    while ((cmd | getline line) > 0) {
      split(line, a)
      p = a[1]+0; pp = a[2]+0
      if (p > 0) parent[p] = pp
    }
    close(cmd)
    in_tree[root] = 1
    changed = 1
    while (changed) {
      changed = 0
      for (p in parent) {
        if (!(p in in_tree) && (parent[p] in in_tree)) {
          in_tree[p] = 1
          changed = 1
        }
      }
    }
    cnt = 0; cpu = 0
    for (p in in_tree) {
      f = "/proc/" p "/stat"
      if ((getline st < f) > 0) {
        close(f)
        sub(/^[^)]*\) /, "", st)
        split(st, flds)
        cnt++
        cpu += flds[12] + flds[13]
      }
    }
    printf "%%d %%d\n", cnt, cpu
  }'
}
s1=$(sample)
c1=${s1%% *}
if [ "$c1" = "0" ]; then
  echo "0 0 0"
  exit 0
fi
sleep 2
s2=$(sample)
echo "$s1 $s2"
`, pid)

	cmd := exec.CommandContext(probeCtx, "wsl.exe", "--exec", "bash", "-c", script)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	out, err := cmd.Output()
	if err != nil {
		return ProcessProbeResult{}, false
	}
	fields := strings.Fields(strings.TrimSpace(string(out)))
	if len(fields) < 3 {
		return ProcessProbeResult{}, false
	}
	if fields[0] == "0" {
		return ProcessProbeResult{Alive: false, ActiveProcesses: 0, Detail: fmt.Sprintf("WSL 进程树（PID %d）已退出", pid)}, true
	}
	if len(fields) < 4 {
		return ProcessProbeResult{}, false
	}
	cpu1, err1 := strconv.ParseInt(fields[1], 10, 64)
	procs2, err2 := strconv.Atoi(fields[2])
	cpu2, err3 := strconv.ParseInt(fields[3], 10, 64)
	if err1 != nil || err2 != nil || err3 != nil {
		return ProcessProbeResult{}, false
	}
	if procs2 == 0 {
		return ProcessProbeResult{Alive: false, ActiveProcesses: 0, Detail: fmt.Sprintf("WSL 进程树（PID %d）采样结束时已退出", pid)}, true
	}
	delta := cpu2 - cpu1
	cpuActive := delta > 0
	detail := fmt.Sprintf("WSL 存活进程 %d（根 PID %d），2s 内 CPU 增量 %d jiffies", procs2, pid, delta)
	return ProcessProbeResult{
		Alive:           true,
		ActiveProcesses: procs2,
		CPUActive:       cpuActive,
		Detail:          detail,
	}, true
}

// splitCoord 把整段下发坐标切分为参数表。
// 坐标按空白分隔，双引号与单引号内的空白保留在同一参数内，坐标值本身不拆开重拼。
func splitCoord(coord string) ([]string, error) {
	var (
		args   []string
		cur    strings.Builder
		quote  rune
		opened bool
	)
	for _, r := range coord {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
				continue
			}
			cur.WriteRune(r)
		case r == '"' || r == '\'':
			quote = r
			opened = true
		case r == ' ' || r == '\t' || r == '\r' || r == '\n':
			if opened || cur.Len() > 0 {
				args = append(args, cur.String())
				cur.Reset()
				opened = false
			}
		default:
			cur.WriteRune(r)
		}
	}
	if quote != 0 {
		return nil, fmt.Errorf("%w: 引号未闭合: %s", ErrInvalidCoord, coord)
	}
	if opened || cur.Len() > 0 {
		args = append(args, cur.String())
	}
	return args, nil
}

// agyUserEvent 把提示词包成 agy --input-format stream-json 所需的单条 NDJSON 用户消息。
func agyUserEvent(prompt string) (string, error) {
	event := map[string]any{
		"event": "user",
		"message": map[string]any{
			"role":    "user",
			"content": []map[string]string{{"type": "text", "text": prompt}},
		},
	}
	line, err := json.Marshal(event)
	if err != nil {
		return "", fmt.Errorf("executor: 编码 agy 输入消息失败: %w", err)
	}
	return string(line) + "\n", nil
}

// stdinPayload 生成经 stdin 投递的提示词内容：模板声明 stdin_agy_stream、或参数表以
// --input-format stream-json 读取提示词时（如 agy），包成 NDJSON 用户消息；其余原样投递正文。
func stdinPayload(tpl Template, rendered []string, prompt string) (string, error) {
	if tpl.PromptMode == store.PromptModeStdinAgyStream || wantsAgyStreamInput(rendered) {
		return agyUserEvent(prompt)
	}
	return prompt, nil
}

// commandLineUnits 返回按 Windows 规则转义拼接后的命令行长度（UTF-16 码元）。
func commandLineUnits(name string, args []string) int {
	line := windows.ComposeCommandLine(append([]string{name}, args...))
	return len(utf16.Encode([]rune(line)))
}

// resolveExecutable 定位执行器可执行文件，并报告它是否只是批处理垫片。
// 优先取同名 .exe：.cmd/.bat 垫片由 cmd.exe 重新解析参数，提示词中的 & | % 等字符会被二次解释；
// 只找到垫片时返回它，由调用方改用 stdin 投递提示词。
func resolveExecutable(name string) (string, bool) {
	if p, err := exec.LookPath(name + ".exe"); err == nil {
		return p, false
	}
	if p, err := exec.LookPath(name); err == nil {
		return p, isBatchFile(p)
	}
	return name, false
}

func isBatchFile(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".bat", ".cmd":
		return true
	default:
		return false
	}
}

func openLogFile(path string) (*os.File, error) {
	if dir := filepath.Dir(path); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("executor: 创建日志目录失败: %w", err)
		}
	}
	// 追加写入：日志文件可能已被跟随器预创建并打开，截断会丢掉跟随器已读到的内容。
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, fmt.Errorf("executor: 打开日志文件失败: %w", err)
	}
	return f, nil
}

func writeExternalOutcome(path string, outcome *Outcome) error {
	if outcome == nil {
		return errors.New("executor: 执行结果为空")
	}
	var (
		data []byte
		err  error
	)
	switch {
	case outcome.Mode == ResultModeText:
		data, err = json.Marshal(outcome.Text)
	case len(outcome.Raw) > 0:
		data, err = json.MarshalIndent(outcome.Raw, "", "  ")
	case outcome.Result != nil:
		data, err = json.MarshalIndent(outcome.Result, "", "  ")
	default:
		data, err = json.Marshal(outcome.Text)
	}
	if err != nil {
		return fmt.Errorf("executor: 序列化执行结果失败: %w", err)
	}
	if dir := filepath.Dir(path); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("executor: 创建结果目录失败: %w", err)
		}
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
		return fmt.Errorf("executor: 写入结果文件失败: %w", err)
	}
	return nil
}

// waitWithGrace 等待 Wait 返回；宽限时间内仍未返回即放弃，残留进程由作业句柄关闭兜底。
func waitWithGrace(done <-chan error) (error, bool) {
	return waitWithTimeout(done, externalKillGrace)
}

func waitWithTimeout(done <-chan error, timeout time.Duration) (error, bool) {
	select {
	case err := <-done:
		return err, true
	case <-time.After(timeout):
		return errors.New("进程树未在宽限时间内退出"), false
	}
}

// exitCodeOf 取子进程退出码；未取得退出状态时返回 -1。
// WaitDelay 到期会让 Wait 返回 ErrWaitDelay，但进程本身已退出，退出码仍以进程状态为准。
func exitCodeOf(cmd *exec.Cmd, reaped bool) int {
	if !reaped || cmd.ProcessState == nil {
		return -1
	}
	return cmd.ProcessState.ExitCode()
}

// idleWatch 按最后活跃时间判定空闲超时。
// touch 由两个输出读取协程并发调用；等待循环用 remaining 复核，避免计时器与新输出竞争造成误判。
type idleWatch struct {
	mu      sync.Mutex
	last    time.Time
	timeout time.Duration
	stopped bool
}

func newIdleWatch(timeout time.Duration) *idleWatch {
	return &idleWatch{last: time.Now(), timeout: timeout}
}

func (w *idleWatch) touch() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped {
		return
	}
	w.last = time.Now()
}

func (w *idleWatch) remaining() time.Duration {
	w.mu.Lock()
	defer w.mu.Unlock()
	if d := w.timeout - time.Since(w.last); d > 0 {
		return d
	}
	return 0
}

func (w *idleWatch) expired() bool { return w.remaining() <= 0 }

func (w *idleWatch) stop() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.stopped = true
}

// lineSink 汇总两个输出流的按行分发：落盘、实时回调、跟随器直推，并维护空闲计时与输出捕获。
// emit 由两个读取协程并发调用，故内部加锁串行化；回调在锁内执行，不得阻塞。
type lineSink struct {
	mu       sync.Mutex
	log      *os.File
	onLine   func(string)
	follower *logwatch.Follower
	idle     *idleWatch
	stdout   *tailBuffer
	stderr   *lineTail
}

func (s *lineSink) emit(line string, isStderr bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.idle.touch()
	if isStderr {
		s.stderr.add(line)
	} else {
		_, _ = s.stdout.Write([]byte(line + "\n"))
	}
	// 日志落盘失败不影响执行器运行，实时回调与跟随器直推照常进行。
	if s.log != nil {
		_, _ = s.log.WriteString(line + "\n")
	}
	if s.onLine != nil {
		s.onLine(line)
	}
	if s.follower != nil {
		s.follower.PushRawLine(line)
	}
}

// lineWriter 把字节流切成行交给 lineSink；未以换行结尾的残段留待下一次写入。
type lineWriter struct {
	mu       sync.Mutex
	sink     *lineSink
	isStderr bool
	pending  []byte
}

func (w *lineWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.pending = append(w.pending, p...)
	for {
		idx := bytes.IndexByte(w.pending, '\n')
		if idx < 0 {
			break
		}
		line := strings.TrimSuffix(string(w.pending[:idx]), "\r")
		w.pending = w.pending[idx+1:]
		w.sink.emit(line, w.isStderr)
	}
	if len(w.pending) > maxPendingLineBytes {
		// 超长单行（如压缩后的 JSON 或进度条）强制切行，避免缓冲无限增长。
		w.sink.emit(string(w.pending), w.isStderr)
		w.pending = nil
	}
	return len(p), nil
}

func (w *lineWriter) flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.pending) == 0 {
		return
	}
	w.sink.emit(strings.TrimSuffix(string(w.pending), "\r"), w.isStderr)
	w.pending = nil
}

// tailBuffer 只保留最后 limit 字节，供结果提取取输出尾部。
type tailBuffer struct {
	mu    sync.Mutex
	buf   []byte
	limit int
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf = append(b.buf, p...)
	if len(b.buf) > b.limit {
		b.buf = append([]byte(nil), b.buf[len(b.buf)-b.limit:]...)
	}
	return len(p), nil
}

func (b *tailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}

// lineTail 只保留最后 limit 行。
type lineTail struct {
	mu    sync.Mutex
	limit int
	lines []string
}

func (t *lineTail) add(line string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.lines = append(t.lines, line)
	if len(t.lines) > t.limit {
		t.lines = t.lines[len(t.lines)-t.limit:]
	}
}

func (t *lineTail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.Join(t.lines, "\n")
}
