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
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
)

// dispatchExitInvalid 对应表 5-3 的 1：参数或环境错误，执行器未启动。
// 0、2、3 复用 dispatch.go 中与表 5-3 对齐的同名常量。
const dispatchExitInvalid = 1

const (
	// dispatchCLIDialTimeout 是连接命名管道并完成 system.hello 握手的等待上限；
	// 服务未运行时管道不会出现，短超时可避免命令行长时间无响应。
	dispatchCLIDialTimeout = 3 * time.Second
	// dispatchCLIRPCTimeout 是单次普通 RPC 调用的等待上限。
	dispatchCLIRPCTimeout = 5 * time.Second
	// dispatchCLICancelTimeout 是 Ctrl+C 后取消请求的等待上限：
	// 用户已要求中断，不能因服务端无响应而卡住退出。
	dispatchCLICancelTimeout = 3 * time.Second
	// dispatchCLIPollInterval 是兜底查询 dispatch.get 的间隔；
	// 订阅早于提交，正常路径不会漏事件，轮询只兜住事件通道异常的情况。
	dispatchCLIPollInterval = 2 * time.Second
)

const dispatchCLIUsage = `用法：
  myagent dispatch plan --project <项目根> [--input <任务规划JSON文件，默认标准输入>]
  myagent dispatch (--list <清单编号> --slice <切片编号> | --request-id <独立任务请求键>) --project <项目根> --scratchpad <目录> --prompt-file <文件> [--user-model <档位> --instruction <指令> | --agent-model <档位> --reason <理由>] [--facts <文件>] [--delegation <文件>] [--title <标题>] [--timeout <秒>]
  myagent dispatch wait [--project <工作目录>] [--mode all|any] [--timeout <秒>] [--no-result] [--run-id <runId> ...] [runId ...]
  myagent dispatch decision --run-id <runId>
  myagent dispatch review --run-id <runId> --review-file <文件> [--idempotency-key <键>]`

// dispatchCLIParams 是校验并归一化后的下发参数，字段与表 5-2 一一对应。
// 有指派时按名称解析目录档位，省略时沿用规划或自动选择。
type dispatchCLIParams struct {
	userAssignment  *api.UserAssignment
	agentAssignment *api.AgentAssignment
	requestID       string
	listID          string
	sliceID         string
	project         string
	scratchpad      string
	promptFile      string
	factsFile       string
	delegFile       string
	title           string
	timeoutSec      int
}

// dispatchCLISummary 是成功时 stdout 的唯一一行，固定 5 个字段。
type dispatchCLISummary struct {
	// Status 是执行器自报的结构化结果状态：done、partial 或 blocked。
	Status       string          `json:"status"`
	FilesChanged int             `json:"files_changed"`
	Log          string          `json:"log"`
	Result       string          `json:"result"`
	Elapsed      dispatchElapsed `json:"elapsed"`
}

// dispatchElapsed 以固定 1 位小数编码耗时秒数；
// float64 的默认编码会把 12.0 写成 12，与「保留 1 位小数」的输出约定不符。
type dispatchElapsed float64

func (e dispatchElapsed) MarshalJSON() ([]byte, error) {
	return []byte(strconv.FormatFloat(float64(e), 'f', 1, 64)), nil
}

// dispatchFlagValues 保存命令行原始取值，由 resolve 完成必填校验与路径归一化。
// tier、executor、coord 仅用于识别旧脚本并给出迁移提示，不再参与选型。
type dispatchFlagValues struct {
	userModel, agentModel, instruction, reason string
	tier                                       string
	executor                                   string
	coord                                      string
	requestID                                  string
	listID                                     string
	sliceID                                    string
	project                                    string
	scratchpad                                 string
	promptFile                                 string
	factsFile                                  string
	delegFile                                  string
	title                                      string
	timeoutSec                                 int
}

// RunDispatchCLI 处理 dispatch 子命令及其后参数，返回进程退出码。
// plan 只保存选型。wait、decision 或 review 分别走等待、决策查询与验收评价路径。
// 其余参数走旧提交并等待路径，参数与退出码遵循架构设计表 5-2、表 5-3。
func RunDispatchCLI(args []string) int {
	if len(args) > 0 {
		switch strings.ToLower(strings.TrimSpace(args[0])) {
		case "plan":
			return runTaskPlanCLI(args[1:])
		case "wait":
			return runDispatchWaitCLI(args[1:])
		case "decision":
			return runDispatchDecisionCLI(args[1:])
		case "review":
			return runDispatchReviewCLI(args[1:])
		}
	}
	fs, values := newDispatchFlagSet()
	if err := fs.Parse(args); err != nil {
		// flag 已把原因与用法写入 stderr；-h 打印用法后返回 ErrHelp，属正常退出。
		if errors.Is(err, flag.ErrHelp) {
			return dispatchExitDone
		}
		return dispatchExitInvalid
	}
	params, err := values.resolve()
	if err != nil {
		return dispatchCLIErrorf("%v", err)
	}
	return runDispatch(params)
}

// newDispatchFlagSet 按表 5-2 注册参数，不引入表外的 --mode、--list-tiers、--max-timeout。
// --tier、--executor 与 --coord 仍被接受但只用于给出迁移错误。
func newDispatchFlagSet() (*flag.FlagSet, *dispatchFlagValues) {
	values := &dispatchFlagValues{}
	fs := flag.NewFlagSet("dispatch", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.Usage = func() { fmt.Fprintln(os.Stderr, dispatchCLIUsage) }
	fs.StringVar(&values.tier, "tier", "", "已废弃：请使用 --user-model 或 --agent-model")
	fs.StringVar(&values.executor, "executor", "", "已废弃：请使用 --user-model 或 --agent-model")
	fs.StringVar(&values.coord, "coord", "", "已废弃：请使用 --user-model 或 --agent-model")
	fs.StringVar(&values.requestID, "request-id", "", "幂等请求键，独立任务沿用规划时的请求键")
	fs.StringVar(&values.listID, "list", "", "切片清单编号")
	fs.StringVar(&values.sliceID, "slice", "", "切片编号")
	fs.StringVar(&values.project, "project", "", "项目根绝对路径")
	fs.StringVar(&values.scratchpad, "scratchpad", "", "日志与结果落盘目录")
	fs.StringVar(&values.promptFile, "prompt-file", "", "下发 prompt 文件")
	fs.StringVar(&values.userModel, "user-model", "", "用户明确指定的目录档位")
	fs.StringVar(&values.instruction, "instruction", "", "用户指令依据")
	fs.StringVar(&values.agentModel, "agent-model", "", "主 Agent 指定的目录档位")
	fs.StringVar(&values.reason, "reason", "", "主 Agent 调整推荐的理由")
	fs.StringVar(&values.factsFile, "facts", "", "任务事实 JSON 文件（相对项目根或绝对路径）")
	fs.StringVar(&values.delegFile, "delegation", "", "委派快照 JSON 文件（相对项目根或绝对路径）")
	fs.StringVar(&values.title, "title", "", "任务标题，留空取切片清单中的切片描述")
	fs.IntVar(&values.timeoutSec, "timeout", api.DefaultDispatchTimeoutSec, "空闲超时秒数")
	return fs, values
}

// resolve 校验必填参数、项目目录与 prompt 文件，返回可直接提交的参数。
func (v *dispatchFlagValues) resolve() (dispatchCLIParams, error) {
	// 旧脚本仍传强制选型参数时给出明确迁移错误，而不是静默忽略。
	var legacy []string
	for _, item := range []struct{ name, value string }{
		{"--tier", v.tier}, {"--executor", v.executor}, {"--coord", v.coord},
	} {
		if strings.TrimSpace(item.value) != "" {
			legacy = append(legacy, item.name)
		}
	}
	if len(legacy) > 0 {
		return dispatchCLIParams{}, fmt.Errorf("提交阶段不接受 %s，请使用 --user-model 或 --agent-model", strings.Join(legacy, "、"))
	}
	id := strings.TrimSpace(v.requestID)
	if id != "" {
		if err := validateRequestID(id); err != nil {
			return dispatchCLIParams{}, err
		}
	}
	if (strings.TrimSpace(v.listID) == "") != (strings.TrimSpace(v.sliceID) == "") || (id == "" && strings.TrimSpace(v.listID) == "") {
		return dispatchCLIParams{}, fmt.Errorf("请同时提供 --list 和 --slice，独立任务请提供 --request-id")
	}
	required := []struct{ name, value string }{
		{"--project", v.project},
		{"--scratchpad", v.scratchpad},
		{"--prompt-file", v.promptFile},
	}
	for _, item := range required {
		if strings.TrimSpace(item.value) == "" {
			return dispatchCLIParams{}, fmt.Errorf("缺少必填参数 %s", item.name)
		}
	}
	if v.timeoutSec <= 0 {
		return dispatchCLIParams{}, fmt.Errorf("--timeout 必须为正整数秒数：%d", v.timeoutSec)
	}

	project, err := filepath.Abs(strings.TrimSpace(v.project))
	if err != nil {
		return dispatchCLIParams{}, fmt.Errorf("解析 --project 路径失败：%w", err)
	}
	if info, statErr := os.Stat(project); statErr != nil || !info.IsDir() {
		return dispatchCLIParams{}, fmt.Errorf("--project 目录不存在：%s", project)
	}

	// 相对 prompt 路径按项目根解析，与服务端 composePrompt 的规则一致。
	promptPath := strings.TrimSpace(v.promptFile)
	if !filepath.IsAbs(promptPath) {
		promptPath = filepath.Join(project, promptPath)
	}
	if info, statErr := os.Stat(promptPath); statErr != nil || info.IsDir() {
		return dispatchCLIParams{}, fmt.Errorf("--prompt-file 文件不存在：%s", promptPath)
	}
	raw, readErr := os.ReadFile(promptPath)
	if readErr != nil {
		return dispatchCLIParams{}, fmt.Errorf("读取 --prompt-file 失败：%w", readErr)
	}
	if strings.TrimSpace(string(raw)) == "" {
		return dispatchCLIParams{}, fmt.Errorf("--prompt-file 内容为空：%s", promptPath)
	}
	factsPath, factsErr := resolveCLIJSONFile(project, v.factsFile, "--facts")
	if factsErr != nil {
		return dispatchCLIParams{}, factsErr
	}
	delegPath, delegErr := resolveCLIJSONFile(project, v.delegFile, "--delegation")
	if delegErr != nil {
		return dispatchCLIParams{}, delegErr
	}

	var user *api.UserAssignment
	var agent *api.AgentAssignment
	if v.userModel != "" || v.instruction != "" {
		user = &api.UserAssignment{Model: v.userModel, Instruction: v.instruction}
	}
	if v.agentModel != "" || v.reason != "" {
		agent = &api.AgentAssignment{Model: v.agentModel, Reason: v.reason}
	}
	return dispatchCLIParams{
		userAssignment: user, agentAssignment: agent,
		requestID:  id,
		listID:     strings.TrimSpace(v.listID),
		sliceID:    strings.TrimSpace(v.sliceID),
		project:    project,
		scratchpad: strings.TrimSpace(v.scratchpad),
		promptFile: promptPath,
		factsFile:  factsPath,
		delegFile:  delegPath,
		title:      strings.TrimSpace(v.title),
		timeoutSec: v.timeoutSec,
	}, nil
}

// resolveCLIJSONFile 解析可选的 JSON 对象文件参数：相对路径按项目根解析，
// 内容必须是 JSON 对象，避免把非对象原文送到服务端才发现类型错误。
func resolveCLIJSONFile(project, rawPath, flagName string) (string, error) {
	path := strings.TrimSpace(rawPath)
	if path == "" {
		return "", nil
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(project, path)
	}
	info, statErr := os.Stat(path)
	if statErr != nil || info.IsDir() {
		return "", fmt.Errorf("%s 文件不存在：%s", flagName, path)
	}
	raw, readErr := os.ReadFile(path)
	if readErr != nil {
		return "", fmt.Errorf("读取 %s 失败：%w", flagName, readErr)
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return "", fmt.Errorf("%s 必须是 JSON 对象：%w", flagName, err)
	}
	return path, nil
}

// runDispatch 连接 daemon、先订阅终态事件再提交下发，随后阻塞等待结果。
func runDispatch(p dispatchCLIParams) int {
	client, err := dialDispatchCLI()
	if err != nil {
		return dispatchCLIErrorf("连接 myagent daemon 失败（服务可能未运行，可先执行 myagent daemon start）：%v", err)
	}
	defer func() { _ = client.Close() }()

	if err := subscribeDispatchFinished(client); err != nil {
		return dispatchCLIErrorf("订阅下发事件失败：%v", err)
	}

	rec, err := submitDispatch(client, p)
	if err != nil {
		return dispatchCLIErrorf("提交下发失败：%v", err)
	}
	return waitDispatch(client, rec)
}

// dialDispatchCLI 以 CLI 身份连接服务；rpc.Dial 内部完成 system.hello 握手。
func dialDispatchCLI() (*rpc.Client, error) {
	ctx, cancel := context.WithTimeout(context.Background(), dispatchCLIDialTimeout)
	defer cancel()
	return rpc.Dial(ctx, "", api.ClientCLI, 0)
}

// subscribeDispatchFinished 先订阅 dispatch.finished 与 daemon.stopping，再提交任务，
// 避免任务在订阅前就结束而漏收终态事件。
func subscribeDispatchFinished(c *rpc.Client) error {
	ctx, cancel := context.WithTimeout(context.Background(), dispatchCLIRPCTimeout)
	defer cancel()
	_, err := rpc.Call(ctx, c, api.EventsSubscribe, api.SubscribeParams{
		Topics: []string{api.TopicDispatchFinished, api.TopicDaemonStopping},
	})
	return err
}

// submitDispatch 提交一条下发，返回运行中的下发记录。
// 指派只携带档位和依据，服务端负责解析。
func submitDispatch(c *rpc.Client, p dispatchCLIParams) (api.DispatchRecord, error) {
	ctx, cancel := context.WithTimeout(context.Background(), dispatchCLIRPCTimeout)
	defer cancel()
	facts, err := readCLIJSONFile[api.TaskFacts](p.factsFile, "--facts")
	if err != nil {
		return api.DispatchRecord{}, err
	}
	delegation, err := readCLIJSONFile[api.DelegationSnapshot](p.delegFile, "--delegation")
	if err != nil {
		return api.DispatchRecord{}, err
	}
	return rpc.Call(ctx, c, api.DispatchSubmit, api.DispatchSubmitParams{
		RequestID:      p.requestID,
		ListID:         p.listID,
		SliceID:        p.sliceID,
		Project:        p.project,
		Scratchpad:     p.scratchpad,
		PromptFile:     p.promptFile,
		Title:          p.title,
		TimeoutSec:     p.timeoutSec,
		UserAssignment: p.userAssignment, AgentAssignment: p.agentAssignment,
		Facts:      facts,
		Delegation: delegation,
	})
}

// readCLIJSONFile 读取可选的 JSON 对象文件并还原为服务端契约结构；未提供时返回 nil。
func readCLIJSONFile[T any](path, flagName string) (*T, error) {
	if strings.TrimSpace(path) == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取 %s 失败：%w", flagName, err)
	}
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("%s 解析失败：%w", flagName, err)
	}
	return &out, nil
}

// waitDispatch 阻塞等待匹配 runId 的 dispatch.finished；收到中断信号时取消服务端会话。
func waitDispatch(c *rpc.Client, submitted api.DispatchRecord) int {
	started := time.Now()
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)

	poll := time.NewTicker(dispatchCLIPollInterval)
	defer poll.Stop()

	events := c.Events()
	for {
		select {
		case <-signals:
			return cancelDispatch(c, submitted)
		case ev, ok := <-events:
			if !ok {
				// 连接先于终态事件断开（如服务关闭）：换一条连接兜底查询记录。
				return recoverDispatchResult(submitted, started)
			}
			switch ev.Topic {
			case api.TopicDispatchFinished:
				var payload api.DispatchFinishedEvent
				if err := json.Unmarshal(ev.Data, &payload); err != nil || payload.RunID != submitted.RunID {
					continue
				}
				elapsed := payload.ElapsedSec
				if elapsed <= 0 {
					elapsed = time.Since(started).Seconds()
				}
				return reportDispatch(payload.ExitCode, payload.Status, payload.FilesChanged,
					payload.LogPath, payload.ResultPath, elapsed, payload.Error, payload.StderrDetail)
			case api.TopicDaemonStopping:
				// 服务关闭会先取消本下发并广播 dispatch.finished，继续等待收尾事件即可。
			}
		case <-poll.C:
			if code, done := pollDispatchRecord(c, submitted.RunID, started); done {
				return code
			}
		}
	}
}

// recoverDispatchResult 在事件通道断开后新建连接查询终态，避免漏事件时误报失败。
func recoverDispatchResult(submitted api.DispatchRecord, started time.Time) int {
	client, err := dialDispatchCLI()
	if err != nil {
		return dispatchCLIErrorf("与 myagent daemon 的连接已断开，且无法重新连接：%v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), dispatchCLIRPCTimeout)
	defer cancel()
	defer func() { _ = client.Close() }()

	rec, err := rpc.Call(ctx, client, api.DispatchGet, api.DispatchGetParams{RunID: submitted.RunID})
	if err != nil {
		return dispatchCLIErrorf("与 myagent daemon 的连接已断开，且查询下发结果失败：%v", err)
	}
	if rec.Status == api.DispatchStatusRunning {
		return dispatchCLIErrorf("与 myagent daemon 的连接已断开，下发 %s 仍在运行", submitted.RunID)
	}
	return reportDispatchRecord(rec, started)
}

// pollDispatchRecord 兜底查询下发记录：已出终态时按记录内容输出，运行中返回 done=false。
func pollDispatchRecord(c *rpc.Client, runID string, started time.Time) (int, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), dispatchCLIRPCTimeout)
	defer cancel()
	rec, err := rpc.Call(ctx, c, api.DispatchGet, api.DispatchGetParams{RunID: runID})
	if err != nil || rec.Status == api.DispatchStatusRunning {
		return 0, false
	}
	return reportDispatchRecord(rec, started), true
}

// reportDispatchRecord 按记录中的终态字段输出；耗时缺失时按本地计时补齐。
func reportDispatchRecord(rec api.DispatchRecord, started time.Time) int {
	elapsed := rec.ElapsedSec
	if elapsed <= 0 {
		elapsed = time.Since(started).Seconds()
	}
	return reportDispatch(rec.ExitCode, rec.ResultStatus, rec.FilesChanged,
		rec.LogPath, rec.ResultPath, elapsed, rec.ErrorMessage, "")
}

// reportDispatch 按终态退出码决定输出：0 向 stdout 写一行 JSON，2、3 向 stderr 写原因。
func reportDispatch(exitCode int, status string, filesChanged int, logPath, resultPath string, elapsed float64, reason, detail string) int {
	switch exitCode {
	case dispatchExitDone:
		raw, err := json.Marshal(dispatchCLISummary{
			Status:       status,
			FilesChanged: filesChanged,
			Log:          logPath,
			Result:       resultPath,
			Elapsed:      dispatchElapsed(elapsed),
		})
		if err != nil {
			return dispatchCLIErrorf("编码下发结果失败：%v", err)
		}
		fmt.Fprintln(os.Stdout, string(raw))
		return dispatchExitDone
	case dispatchExitBadResult:
		printDispatchFailure(reason, detail)
		return dispatchExitBadResult
	default:
		printDispatchFailure(reason, detail)
		return dispatchExitAbnormal
	}
}

// cancelDispatch 在收到中断信号后取消服务端对应会话，输出取消说明并返回退出码 2。
func cancelDispatch(c *rpc.Client, rec api.DispatchRecord) int {
	ctx, cancel := context.WithTimeout(context.Background(), dispatchCLICancelTimeout)
	defer cancel()
	_, err := rpc.Call(ctx, c, api.DispatchCancel, api.DispatchCancelParams{RunID: rec.RunID})
	if err != nil {
		fmt.Fprintf(os.Stderr, "myagent dispatch: 取消下发 %s 失败：%v\n", rec.RunID, err)
		return dispatchExitAbnormal
	}
	fmt.Fprintf(os.Stderr, "myagent dispatch: 已取消下发 %s（%s/%s），等待服务端收尾\n",
		rec.RunID, rec.ListID, rec.SliceID)
	return dispatchExitAbnormal
}

// printDispatchFailure 向 stderr 输出事件中的真实原因；Error 与 StderrDetail 重复时只写一次。
func printDispatchFailure(reason, detail string) {
	reason = strings.TrimSpace(reason)
	detail = strings.TrimSpace(detail)
	switch {
	case reason != "" && detail != "" && reason != detail:
		fmt.Fprintf(os.Stderr, "myagent dispatch: %s；%s\n", reason, detail)
	case reason != "":
		fmt.Fprintf(os.Stderr, "myagent dispatch: %s\n", reason)
	case detail != "":
		fmt.Fprintf(os.Stderr, "myagent dispatch: %s\n", detail)
	default:
		fmt.Fprintln(os.Stderr, "myagent dispatch: 下发未通过校验，详见下发日志")
	}
}

// dispatchCLIErrorf 打印参数或环境错误并以退出码 1 返回。
func dispatchCLIErrorf(format string, a ...any) int {
	fmt.Fprintf(os.Stderr, "myagent dispatch: %s\n", fmt.Sprintf(format, a...))
	return dispatchExitInvalid
}
