package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
)

const dispatchWaitCLIUsage = `用法：myagent dispatch wait [--project <工作目录>] [--mode all|any] [--timeout <秒>] [--no-result] [--run-id <runId> ...] [runId ...]`

// repeatStringFlag 支持通过多次 --run-id 或逗号分隔传入多个 runId。
type repeatStringFlag []string

func (f *repeatStringFlag) String() string { return strings.Join(*f, ",") }

func (f *repeatStringFlag) Set(value string) error {
	for _, part := range strings.Split(value, ",") {
		trimmed := strings.TrimSpace(part)
		if trimmed == "" {
			return fmt.Errorf("run-id 不能为空")
		}
		*f = append(*f, trimmed)
	}
	return nil
}

// dispatchWaitCLIParams 是校验并归一化后的只读等待参数。
type dispatchWaitCLIParams struct {
	project       string
	runIDs        []string
	mode          string
	timeoutSec    int
	includeResult bool
}

// dispatchWaitFlagValues 保存 dispatch wait 的原始命令行取值。
type dispatchWaitFlagValues struct {
	project    string
	mode       string
	timeoutSec int
	noResult   bool
	runIDs     repeatStringFlag
}

// runDispatchWaitCLI 实现只读子命令 `myagent dispatch wait`：
// 复用服务端 task.wait 的同一套等待逻辑，与旧提交后等待路径完全分离；
// 收到中断信号（Ctrl+C / SIGTERM）时只关闭连接并释放等待监听，绝不调用 dispatch.cancel 或 task.cancel。
func runDispatchWaitCLI(args []string) int {
	fs, values := newDispatchWaitFlagSet()
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return dispatchExitDone
		}
		return dispatchExitInvalid
	}
	params, err := values.resolve(fs.Args())
	if err != nil {
		return dispatchWaitCLIErrorf("%v", err)
	}
	return runDispatchWait(params)
}

func newDispatchWaitFlagSet() (*flag.FlagSet, *dispatchWaitFlagValues) {
	values := &dispatchWaitFlagValues{}
	fs := flag.NewFlagSet("dispatch wait", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.Usage = func() { fmt.Fprintln(os.Stderr, dispatchWaitCLIUsage) }
	fs.StringVar(&values.project, "project", "", "绑定工作目录，留空取当前工作目录")
	fs.StringVar(&values.mode, "mode", api.TaskWaitModeAll, "等待模式：all（全部完成）或 any（任意一条完成）")
	fs.IntVar(&values.timeoutSec, "timeout", 0, "等待限时秒数，0 表示不设额外等待限时")
	fs.BoolVar(&values.noResult, "no-result", false, "为 true 时不附带结果文件原文")
	fs.Var(&values.runIDs, "run-id", "待等待的 runId，可重复传入或用逗号分隔")
	return fs, values
}

func (v *dispatchWaitFlagValues) resolve(positional []string) (dispatchWaitCLIParams, error) {
	rawIDs := make([]string, 0, len(v.runIDs)+len(positional))
	rawIDs = append(rawIDs, v.runIDs...)
	for _, arg := range positional {
		for _, part := range strings.Split(arg, ",") {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				rawIDs = append(rawIDs, trimmed)
			}
		}
	}
	ids, err := normalizeWaitRunIDs("", rawIDs)
	if err != nil {
		return dispatchWaitCLIParams{}, err
	}
	mode, err := normalizeWaitMode(v.mode)
	if err != nil {
		return dispatchWaitCLIParams{}, err
	}
	if _, err := normalizeWaitTimeout(v.timeoutSec); err != nil {
		return dispatchWaitCLIParams{}, err
	}

	project := strings.TrimSpace(v.project)
	if project == "" {
		wd, wdErr := os.Getwd()
		if wdErr != nil {
			return dispatchWaitCLIParams{}, fmt.Errorf("获取当前工作目录失败：%w", wdErr)
		}
		project = wd
	}
	absProject, err := filepath.Abs(project)
	if err != nil {
		return dispatchWaitCLIParams{}, fmt.Errorf("解析 --project 路径失败：%w", err)
	}
	if info, statErr := os.Stat(absProject); statErr != nil || !info.IsDir() {
		return dispatchWaitCLIParams{}, fmt.Errorf("--project 目录不存在：%s", absProject)
	}

	return dispatchWaitCLIParams{
		project:       absProject,
		runIDs:        ids,
		mode:          mode,
		timeoutSec:    v.timeoutSec,
		includeResult: !v.noResult,
	}, nil
}

// runDispatchWait 连接 daemon 并调用 task.wait；中断时只关闭连接，不触发任何取消 RPC。
func runDispatchWait(p dispatchWaitCLIParams) int {
	client, err := dialDispatchCLI()
	if err != nil {
		return dispatchWaitCLIErrorf("连接 myagent daemon 失败（服务可能未运行，可先执行 myagent daemon start）：%v", err)
	}
	defer func() { _ = client.Close() }()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// 中断时立刻关闭命名管道连接，促发服务端 connCtx 取消并释放 task.wait 监听；
	// 只读等待绝不调用 dispatch.cancel 或 task.cancel。
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = client.Close()
		case <-done:
		}
	}()

	includeResult := p.includeResult
	res, err := rpc.Call(ctx, client, api.TaskWait, api.TaskWaitParams{
		WorkspacePath: p.project,
		RunIDs:        p.runIDs,
		Mode:          p.mode,
		TimeoutSec:    p.timeoutSec,
		IncludeResult: &includeResult,
	})
	if err != nil {
		if ctx.Err() != nil {
			fmt.Fprintln(os.Stderr, "myagent dispatch wait: 已中断等待，目标任务未受影响")
			return dispatchExitAbnormal
		}
		return dispatchWaitCLIErrorf("等待任务失败：%v", err)
	}

	raw, marshalErr := json.Marshal(res)
	if marshalErr != nil {
		return dispatchWaitCLIErrorf("编码等待结果失败：%v", marshalErr)
	}
	fmt.Fprintln(os.Stdout, string(raw))
	if res.TimedOut {
		return dispatchExitAbnormal
	}
	return dispatchExitDone
}

func dispatchWaitCLIErrorf(format string, a ...any) int {
	fmt.Fprintf(os.Stderr, "myagent dispatch wait: %s\n", fmt.Sprintf(format, a...))
	return dispatchExitInvalid
}
