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
	"time"
	"unicode/utf8"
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
	// 64 KiB 截断可能切开最后一个汉字，不能因此把前面完整的 UTF-8 误判为本机编码。
	if w.truncated && !utf8.Valid(data) {
		for n := 1; n < utf8.UTFMax && n < len(data); n++ {
			tail := data[len(data)-n:]
			if !utf8.FullRune(tail) && utf8.Valid(data[:len(data)-n]) {
				data = data[:len(data)-n]
				break
			}
		}
	}
	text := decodeShellOutput(data)
	if w.truncated {
		text += fmt.Sprintf("\n... [输出已截断：单流上限 %d 字节] ...", w.limit)
	}
	return text
}

type shellTool struct{ ts *toolset }

func (t *shellTool) Name() string { return ToolShell }

func (t *shellTool) Description() string {
	return "在 Windows Job Object 托管下执行命令行，整棵子进程树在超时或取消时被强制终止。shell 取 powershell（默认）、pwsh 或 bash。"
}

func (t *shellTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "properties": {
    "command": { "type": "string", "description": "要执行的命令行" },
    "shell": { "type": "string", "enum": ["powershell", "pwsh", "bash"], "description": "解释器，默认 powershell" },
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

	name, argv, err := shellCommandLine(strings.ToLower(strings.TrimSpace(args.Shell)), args.Command)
	if err != nil {
		return "", err
	}

	runCtx, cancel := context.WithTimeout(ctx, time.Duration(args.TimeoutSec)*time.Second)
	defer cancel()

	cmd := exec.Command(name, argv...)
	cmd.Dir = cwd
	stdout := &capWriter{limit: outputCapBytes}
	stderr := &capWriter{limit: outputCapBytes}
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	job, startErr := startInJob(cmd)
	if startErr != nil {
		return "", fmt.Errorf("启动命令失败: %w", startErr)
	}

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
			runErr = errors.New("进程树未在宽限时间内退出")
		}
	}
	// 关闭作业句柄后仍存活的进程由 KILL_ON_JOB_CLOSE 兜底终止，不会留下孤儿进程。
	job.close()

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

// shellCommandLine 按解释器类型拼出可执行文件与参数。
func shellCommandLine(shell, command string) (string, []string, error) {
	// Windows PowerShell 重定向到管道时默认使用 OEM 代码页，统一双向管道的文本编码。
	if shell == "" || shell == "powershell" || shell == "pwsh" {
		command = "[Console]::OutputEncoding = $OutputEncoding = [System.Text.UTF8Encoding]::new($false); " + command
	}
	switch shell {
	case "", "powershell":
		return "powershell", []string{"-NoProfile", "-NonInteractive", "-Command", command}, nil
	case "pwsh":
		return "pwsh", []string{"-NoProfile", "-NonInteractive", "-Command", command}, nil
	case "bash":
		return "bash", []string{"-c", command}, nil
	}
	return "", nil, fmt.Errorf("不支持的 shell %q，只接受 powershell、pwsh 或 bash", shell)
}
