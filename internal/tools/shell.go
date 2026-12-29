package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/transform"
)

// shellDefaultTimeout 是 shell 工具未指定超时时的默认时限。
const shellDefaultTimeout = 120 * time.Second

// killGrace 是超时或取消后等待进程自然退出的宽限时间，到点即强制终止整棵进程树。
const killGrace = 2 * time.Second

// outputCapBytes 限制单个流（stdout / stderr）回传给模型的最大字节数，超出部分截断并提示。
const outputCapBytes = 64 * 1024

// capWriter 写入内存并在超过上限后丢弃后续内容，避免子进程大量输出撑爆内存。
type capWriter struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (w *capWriter) Write(p []byte) (int, error) {
	if remaining := w.limit - w.buf.Len(); remaining > 0 {
		if len(p) <= remaining {
			w.buf.Write(p)
		} else {
			w.buf.Write(p[:remaining])
			w.truncated = true
		}
	} else {
		w.truncated = true
	}
	return len(p), nil
}

func (w *capWriter) Len() int { return w.buf.Len() }

func (w *capWriter) String() string {
	data := w.buf.Bytes()
	var text strings.Builder
	// 同一流可由多个程序写入，不让某一行的本机编码污染其他 UTF-8 行。
	if !utf8.Valid(data) {
		for {
			i := bytes.IndexByte(data, '\n')
			if i < 0 {
				break
			}
			text.WriteString(decodeShellOutput(data[:i+1]))
			data = data[i+1:]
		}
	}
	// 64 KiB 截断可能切开最后一个汉字，不能因此把前面完整的 UTF-8 误判为本机编码。
	if w.truncated && !utf8.Valid(data) {
		for n := 1; n < utf8.UTFMax && n <= len(data); n++ {
			tail := data[len(data)-n:]
			if !utf8.FullRune(tail) && utf8.Valid(data[:len(data)-n]) {
				data = data[:len(data)-n]
				break
			}
		}
		// 按非 EOF 解码时短输入只表示末尾还有未闭合的 GB18030 字符。
		if !utf8.Valid(data) {
			dst := make([]byte, len(data)*utf8.UTFMax)
			_, used, err := simplifiedchinese.GB18030.NewDecoder().Transform(dst, data, false)
			if err == transform.ErrShortSrc {
				data = data[:used]
			}
		}
	}
	text.WriteString(decodeShellOutput(data))
	if w.truncated {
		fmt.Fprintf(&text, "\n... [输出已截断：单流上限 %d 字节] ...", w.limit)
	}
	return text.String()
}

type shellTool struct{ ts *toolset }

func (t *shellTool) Name() string { return ToolShell }

func (t *shellTool) Description() string {
	return "执行构建、运行程序或组合命令，超时或取消时终止整棵子进程树。读取文件、搜索内容、查找路径优先分别用 read、grep、glob。PowerShell 默认按 UTF-8 读取文本。"
}

func (t *shellTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "properties": {
    "command": { "type": "string", "description": "要执行的命令行" },
    "shell": { "type": "string", "enum": ["powershell", "pwsh", "bash"], "description": "通常省略，自动优先使用 pwsh，找不到时使用 Windows PowerShell 5.1。显式指定时只使用指定解释器。" },
    "cwd": { "type": "string", "description": "工作目录，默认会话工作目录" },
    "timeout_sec": { "type": "integer", "description": "超时秒数，默认 120" }
  },
  "required": ["command"]
}`)
}

func (t *shellTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	var args struct {
		Command    string `json:"command"`
		Shell      string `json:"shell"`
		CWD        string `json:"cwd"`
		TimeoutSec int    `json:"timeout_sec"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return "", err
	}
	if err := requireText("command", args.Command); err != nil {
		return "", err
	}
	if args.TimeoutSec <= 0 {
		args.TimeoutSec = int(shellDefaultTimeout.Seconds())
	}

	cwd := t.ts.resolve(args.CWD)
	if info, err := os.Stat(cwd); err != nil || !info.IsDir() {
		return "", fmt.Errorf("工作目录不存在或不是目录: %s", cwd)
	}

	cmd, err := shellCommand(strings.ToLower(strings.TrimSpace(args.Shell)), args.Command)
	if err != nil {
		return "", err
	}

	runCtx, cancel := context.WithTimeout(ctx, time.Duration(args.TimeoutSec)*time.Second)
	defer cancel()

	cmd.Dir = cwd
	// 后代可能继承输出管道，限制主进程退出后 os/exec 等待管道关闭的时间。
	cmd.WaitDelay = killGrace / 2
	stdout := &capWriter{limit: outputCapBytes}
	stderr := &capWriter{limit: outputCapBytes}
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	job, startErr := startInJob(cmd)
	if startErr != nil {
		return "", fmt.Errorf("启动命令失败: %w", startErr)
	}
	defer job.close()

	waitDone := make(chan error, 1)
	go func() { waitDone <- cmd.Wait() }()

	var (
		runErr   error
		timedOut bool
		canceled bool
	)
	select {
	case runErr = <-waitDone:
	case <-runCtx.Done():
		timedOut = errors.Is(runCtx.Err(), context.DeadlineExceeded)
		canceled = !timedOut
		job.terminate()
		select {
		case runErr = <-waitDone:
		case <-time.After(killGrace):
			// Wait 未完成时复制协程仍可能写缓冲区，不能并发读取。
			return "", fmt.Errorf("%w：进程树未在宽限时间内退出", runCtx.Err())
		}
	}
	var b strings.Builder
	if stdout.Len() > 0 {
		b.WriteString(stdout.String())
	}
	if stderr.Len() > 0 {
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString("[stderr]\n")
		b.WriteString(stderr.String())
	}

	switch {
	case timedOut:
		return b.String(), fmt.Errorf("命令超时（%d 秒），已强制终止全部子进程", args.TimeoutSec)
	case canceled:
		return b.String(), errors.New("命令已取消，已强制终止全部子进程")
	case runErr != nil:
		return b.String(), fmt.Errorf("命令退出异常: %w", runErr)
	}
	if b.Len() == 0 {
		return "（无输出，退出码 0）", nil
	}
	return b.String(), nil
}

// 默认解释器在首次使用时按守护进程的 PATH 选定，所有会话共用。
var defaultPowerShell = sync.OnceValue(func() string {
	if path, err := exec.LookPath("pwsh.exe"); err == nil {
		return path
	}
	return "powershell"
})

// Windows PowerShell 5.1 读取无 BOM 文件时使用系统代码页，管道编码无法纠正已误读的文本。
// 只设置读取命令的默认值，保留显式 -Encoding 和各版本的写入行为。
const powerShellPrefix = `[Console]::InputEncoding = [Console]::OutputEncoding = $OutputEncoding = [System.Text.UTF8Encoding]::new($false)
$PSDefaultParameterValues['Get-Content:Encoding'] = 'UTF8'
$PSDefaultParameterValues['Select-String:Encoding'] = 'UTF8'
`

// 先解析审批过的完整原文，防止状态检查令残缺脚本变得可执行。
// 调用运算符会掩盖块内最后一条命令的失败，必须在块内读取 $?，显式 exit 则直接保留。
// 命名块外不允许普通语句，检查放在最后一个执行块的右花括号前。
const powerShellBootstrap = powerShellPrefix + `& (& {
try {
    $reader = [IO.StreamReader]::new([Console]::OpenStandardInput(), [Text.UTF8Encoding]::new($false, $true), $false)
    try { $source = $reader.ReadToEnd() } finally { $reader.Dispose() }
    $ast = [scriptblock]::Create($source).Ast
    $check = [Environment]::NewLine + 'if (-not $?) { exit 1 }' + [Environment]::NewLine
    $last = $ast.EndBlock
    if (!$last) { $last = $ast.ProcessBlock }
    if (!$last) { $last = $ast.BeginBlock }
    if ($last -and !$last.Unnamed) {
        $source = $source.Insert($last.Extent.EndOffset - 1, $check)
    } elseif ($last) {
        $source += $check
    }
    [scriptblock]::Create($source)
} catch {
    [Console]::Error.WriteLine($_.Exception.Message)
    exit 1
}
})`

// 每次调用独占一个输入管道，正文不经过 Windows 命令行长度限制和参数转义。
func shellCommand(shell, command string) (*exec.Cmd, error) {
	switch shell {
	case "":
		shell = defaultPowerShell()
	case "powershell", "pwsh":
	case "bash":
		return exec.Command("bash", "-c", command), nil
	default:
		return nil, fmt.Errorf("不支持的 shell %q，只接受 powershell、pwsh 或 bash", shell)
	}
	cmd := exec.Command(shell, "-NoProfile", "-NonInteractive", "-Command", powerShellBootstrap)
	cmd.Stdin = strings.NewReader(command)
	cmd.Env = os.Environ()
	// Python 在重定向时可能沿用本机代码页，显式配置始终优先。
	for _, setting := range []string{"PYTHONUTF8=1", "PYTHONIOENCODING=utf-8"} {
		key, _, _ := strings.Cut(setting, "=")
		if _, ok := os.LookupEnv(key); !ok {
			cmd.Env = append(cmd.Env, setting)
		}
	}
	return cmd, nil
}
