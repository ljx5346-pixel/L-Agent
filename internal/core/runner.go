package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/llm"
	"github.com/ljx5346-pixel/L-Agent/internal/session"
)

// ErrSessionRunning 表示同一会话已有正在执行的 Turn。
var ErrSessionRunning = errors.New("core: 会话正在运行中")

// RunnerConfig 配置 Agent 核心执行循环。
// 注意：NewRunner 会自动向 Hooks 挂载内置的 step/pre 自动压缩与 tool/pre-execute 循环防护
// （可通过 DisableAutoCompact / DisableLoopGuard 显式关闭）。
type RunnerConfig struct {
	// RunID 仅下发的 self 会话可在轮次内接收补充指令。
	RunID              string
	Log                *session.Log
	Client             llm.Client
	Tools              *Registry
	Hooks              *HookChain
	SystemPrompt       string
	Model              string
	ReasoningEffort    string
	MaxTokens          int
	Temperature        *float64
	Stop               []string
	ContextWindow      int
	SpillBytes         int
	SpillDir           string
	CompactRatio       float64
	KeepRecentSteps    int
	LoopLimit          int
	DisableLoopGuard   bool
	DisableAutoCompact bool
}

// TurnResult 汇总单次 RunTurn 的执行结果与累计 Token 用量。
type TurnResult struct {
	TurnID         int
	Steps          int
	Reason         string
	FinalText      string
	FinalReasoning string
	Usage          llm.Usage
}

// Runner 执行阶段常量，供外部观测器（如 task.wait 探活）判断 self 任务当前所处状态。
const (
	PhaseIdle          = "idle"
	PhaseLLMRequesting = "llm_requesting"
	PhaseLLMStreaming  = "llm_streaming"
	PhaseToolRunning   = "tool_running"
)

// Runner 驱动单个会话的 Turn/Step 循环，协调模型流式响应、Hook 链、工具并发执行、超长落盘与自动压缩。
type Runner struct {
	log             *session.Log
	tools           *Registry
	hooks           *HookChain
	spillBytes      int
	spillDir        string
	compactRatio    float64
	keepRecentSteps int
	loopGuard       *LoopGuard

	mu              sync.RWMutex
	client          llm.Client
	systemPrompt    string
	model           string
	reasoningEffort string
	maxTokens       int
	temperature     *float64
	stop            []string
	contextWindow   int
	turnSeq         int
	running         bool
	runID           string
	accepting       bool
	inputSeq        int
	pending         []session.UserMessage
	phase           string
	phaseTool       string
	phaseSince      time.Time
	lastStreamAt    time.Time
}

// NewRunner 创建 Agent 执行器实例，并按配置接入内置的 step/pre 自动压缩与循环防护 Hook。
func NewRunner(cfg RunnerConfig) (*Runner, error) {
	if cfg.Log == nil {
		return nil, errors.New("core: 会话日志不能为空")
	}
	if cfg.Client == nil {
		return nil, errors.New("core: 模型客户端不能为空")
	}

	tools := cfg.Tools
	if tools == nil {
		tools = NewRegistry()
	}
	hooks := cfg.Hooks
	if hooks == nil {
		hooks = NewHookChain()
	}

	spillBytes := cfg.SpillBytes
	if spillBytes <= 0 {
		spillBytes = session.DefaultSpillBytes
	}
	compactRatio := cfg.CompactRatio
	if compactRatio <= 0 || compactRatio > 1 {
		compactRatio = session.DefaultCompactRatio
	}
	keepRecentSteps := cfg.KeepRecentSteps
	if keepRecentSteps <= 0 {
		keepRecentSteps = session.DefaultKeepRecentSteps
	}

	r := &Runner{
		runID:           cfg.RunID,
		log:             cfg.Log,
		tools:           tools,
		hooks:           hooks,
		spillBytes:      spillBytes,
		spillDir:        cfg.SpillDir,
		compactRatio:    compactRatio,
		keepRecentSteps: keepRecentSteps,
		client:          cfg.Client,
		systemPrompt:    cfg.SystemPrompt,
		model:           cfg.Model,
		reasoningEffort: cfg.ReasoningEffort,
		maxTokens:       cfg.MaxTokens,
		temperature:     cfg.Temperature,
		stop:            slices.Clone(cfg.Stop),
		contextWindow:   cfg.ContextWindow,
		turnSeq:         recoverTurnSeq(cfg.Log),
	}

	if !cfg.DisableAutoCompact {
		r.hooks.Register(HookStepPre, r.autoCompactHook())
	}
	if !cfg.DisableLoopGuard {
		r.loopGuard = NewLoopGuard(cfg.LoopLimit)
		r.loopGuard.Attach(r.hooks)
	}

	return r, nil
}

// Log 返回关联的会话日志。
func (r *Runner) Log() *session.Log { return r.log }

// Tools 返回关联的工具注册表。
func (r *Runner) Tools() *Registry { return r.tools }

// Hooks 返回关联的 Hook 链。
func (r *Runner) Hooks() *HookChain { return r.hooks }

// SetModel 在运行期间切换模型客户端、模型名、推理档与上下文窗口（用于会话切换档位）。
func (r *Runner) SetModel(client llm.Client, model, reasoningEffort string, contextWindow int) {
	r.mu.Lock()
	if client != nil {
		r.client = client
	}
	r.model = model
	r.reasoningEffort = reasoningEffort
	r.contextWindow = contextWindow
	r.mu.Unlock()
}

// SetReasoningEffort 动态更新后续 Step 使用的思考强度。
func (r *Runner) SetReasoningEffort(effort string) {
	r.mu.Lock()
	r.reasoningEffort = effort
	r.mu.Unlock()
}

// ReasoningEffort 返回当前配置的思考强度。
func (r *Runner) ReasoningEffort() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.reasoningEffort
}

// RuntimePhase 返回当前执行阶段、运行中的工具名、阶段起点与最近一次流式事件到达时间。
func (r *Runner) RuntimePhase() (phase, toolName string, phaseSince, lastStream time.Time) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.phase == "" {
		return PhaseIdle, "", r.phaseSince, r.lastStreamAt
	}
	return r.phase, r.phaseTool, r.phaseSince, r.lastStreamAt
}

func (r *Runner) setPhase(phase, toolName string) {
	now := time.Now()
	r.mu.Lock()
	r.phase = phase
	r.phaseTool = toolName
	r.phaseSince = now
	r.mu.Unlock()
}

func (r *Runner) touchStream() {
	now := time.Now()
	r.mu.Lock()
	if r.phase != PhaseLLMStreaming {
		r.phase = PhaseLLMStreaming
		r.phaseTool = ""
		r.phaseSince = now
	}
	r.lastStreamAt = now
	r.mu.Unlock()
}

// SetSystemPrompt 更新后续 Step 使用的系统提示词。
func (r *Runner) SetSystemPrompt(prompt string) {
	r.mu.Lock()
	r.systemPrompt = prompt
	r.mu.Unlock()
}

// TurnOption 配置单轮 RunTurn 的可选参数。
type TurnOption func(*turnOptions)

type turnOptions struct {
	attachments []session.Attachment
}

// WithAttachments 为本轮用户消息附加已落盘的会话附件列表。
func WithAttachments(attachments []session.Attachment) TurnOption {
	return func(o *turnOptions) {
		if len(attachments) > 0 {
			o.attachments = slices.Clone(attachments)
		}
	}
}

// QueueInput 的回执只表示排队成功。消费和收尾均由当前轮次串行写入日志。
func (r *Runner) QueueInput(content string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.accepting {
		return "", errors.New("执行轮次尚未开始或已结束，补充指令未投递")
	}
	// 限制单次模型调用前的积压，避免长工具调用期间无界占用内存。
	const maxPendingInputs = 32
	if len(r.pending) >= maxPendingInputs {
		return "", errors.New("补充指令队列已满，请等待当前步骤完成")
	}
	r.inputSeq++
	id := fmt.Sprintf("%s:%d", r.runID, r.inputSeq)
	r.pending = append(r.pending, session.UserMessage{InputID: id, Content: content})
	return id, nil
}

// consumeInputs 只在上一批工具全部配对后调用。取走这一批后到达的指令留给下一步。
func (r *Runner) consumeInputs(ctx context.Context) error {
	r.mu.Lock()
	batch := r.pending
	r.pending = nil
	r.mu.Unlock()
	for i, msg := range batch {
		err := ctx.Err()
		if err == nil {
			_, err = r.log.Append(session.EventUserMessage, msg)
		}
		if err != nil {
			// 已刷盘的前缀不能重复投递，未写入的尾部交给 turn.end 统一回执。
			r.mu.Lock()
			r.accepting = false
			r.pending = append(batch[i:], r.pending...)
			r.mu.Unlock()
			return fmt.Errorf("core: 补充指令未投递: %w", err)
		}
	}
	return nil
}

// RunTurn 执行一次完整的用户输入 Turn：
// 写入 turn.start 与 message.user → 触发 turn/start → 迭代 Step →
// 写入 turn.end 并触发 turn/end。
func (r *Runner) RunTurn(ctx context.Context, userInput string, opts ...TurnOption) (TurnResult, error) {
	var opt turnOptions
	for _, fn := range opts {
		if fn != nil {
			fn(&opt)
		}
	}

	r.mu.Lock()
	if r.running {
		r.mu.Unlock()
		return TurnResult{}, ErrSessionRunning
	}
	r.running = true
	r.turnSeq++
	turnID := r.turnSeq
	r.mu.Unlock()

	defer func() {
		r.mu.Lock()
		r.running = false
		r.accepting = false
		r.pending = nil
		r.mu.Unlock()
	}()

	res := TurnResult{
		TurnID: turnID,
	}

	if _, err := r.log.Append(session.EventTurnStart, session.TurnStart{
		RunID:  r.runID,
		TurnID: turnID,
		Input:  userInput,
	}); err != nil {
		return res, fmt.Errorf("core: 写入 turn.start 失败: %w", err)
	}
	if _, err := r.log.Append(session.EventUserMessage, session.UserMessage{
		Content:     userInput,
		Attachments: opt.attachments,
	}); err != nil {
		return res, fmt.Errorf("core: 写入 message.user 失败: %w", err)
	}

	r.mu.Lock()
	r.accepting = r.runID != ""
	r.mu.Unlock()

	finishTurn := func(reason string, turnErr error) (TurnResult, error) {
		r.mu.Lock()
		r.accepting = false
		r.phase = PhaseIdle
		r.phaseTool = ""
		var undelivered []string
		for _, msg := range r.pending {
			undelivered = append(undelivered, msg.InputID)
		}
		r.mu.Unlock()
		res.Reason = reason
		errMsg := ""
		if turnErr != nil {
			errMsg = turnErr.Error()
		}
		_, appendErr := r.log.Append(session.EventTurnEnd, session.TurnEnd{
			Undelivered: undelivered,
			TurnID:      turnID,
			Reason:      reason,
			Error:       errMsg,
			Steps:       res.Steps,
			Usage:       res.Usage,
		})
		endEv := r.newHookEvent(HookTurnEnd, turnID, res.Steps)
		endEv.UserInput = userInput
		endEv.TurnReason = reason
		endEv.TurnUsage = res.Usage
		endEv.TurnError = turnErr
		_, _ = r.hooks.Trigger(context.WithoutCancel(ctx), endEv)

		if turnErr == nil && appendErr != nil {
			return res, fmt.Errorf("core: 写入 turn.end 失败: %w", appendErr)
		}
		return res, turnErr
	}

	startEv := r.newHookEvent(HookTurnStart, turnID, 0)
	startEv.UserInput = userInput
	if _, err := r.hooks.Trigger(ctx, startEv); err != nil {
		return finishTurn(classifyTurnReason(ctx, err), err)
	}

	for step := 1; ; step++ {
		if err := ctx.Err(); err != nil {
			return finishTurn(session.TurnReasonCancelled, err)
		}

		res.Steps = step
		done, assistantMsg, stepUsage, stepErr := r.runStep(ctx, turnID, step)
		addUsage(&res.Usage, stepUsage)
		if assistantMsg != nil {
			res.FinalText = assistantMsg.Content
			res.FinalReasoning = assistantMsg.Reasoning
		}

		if stepErr != nil {
			return finishTurn(classifyTurnReason(ctx, stepErr), stepErr)
		}
		if done {
			// 最后一段回复流出期间仍可能入队。判空和封口必须与入队互斥。
			r.mu.Lock()
			more := len(r.pending) > 0
			if !more {
				r.accepting = false
			}
			r.mu.Unlock()
			if more {
				continue
			}
			return finishTurn(session.TurnReasonCompleted, nil)
		}
	}

}

func (r *Runner) runStep(ctx context.Context, turnID, step int) (done bool, assistant *session.AssistantMessage, stepUsage llm.Usage, err error) {
	triggerStepPost := func(a *session.AssistantMessage, u llm.Usage, stepErr error) error {
		postEv := r.newHookEvent(HookStepPost, turnID, step)
		postEv.Assistant = a
		postEv.StepUsage = u
		postEv.StepError = stepErr
		postCtx := ctx
		if ctx.Err() != nil {
			postCtx = context.WithoutCancel(ctx)
		}
		_, hookErr := r.hooks.Trigger(postCtx, postEv)
		if stepErr != nil {
			return stepErr
		}
		return hookErr
	}

	// 1. 触发 step/pre（内置自动压缩 Hook 在此执行）。
	preEv := r.newHookEvent(HookStepPre, turnID, step)
	if _, preErr := r.hooks.Trigger(ctx, preEv); preErr != nil {
		return false, nil, llm.Usage{}, triggerStepPost(nil, llm.Usage{}, preErr)
	}

	// 2. 推导模型消息并构造 ChatRequest。
	if inputErr := r.consumeInputs(ctx); inputErr != nil {
		return false, nil, llm.Usage{}, triggerStepPost(nil, llm.Usage{}, inputErr)
	}
	snap := r.snapshotModelConfig()
	messages := session.DeriveMessages(snap.systemPrompt, r.log.Events(0))
	req := llm.ChatRequest{
		Model:           snap.model,
		Messages:        messages,
		Tools:           r.tools.Definitions(),
		ReasoningEffort: snap.reasoningEffort,
		MaxTokens:       snap.maxTokens,
		Temperature:     snap.temperature,
		Stop:            snap.stop,
	}

	// 3. 触发 llm/request。
	reqEv := r.newHookEvent(HookLLMRequest, turnID, step)
	reqEv.Request = &req
	if _, reqErr := r.hooks.Trigger(ctx, reqEv); reqErr != nil {
		return false, nil, llm.Usage{}, triggerStepPost(nil, llm.Usage{}, reqErr)
	}

	// 4. 发起流式请求并逐片触发 llm/stream。
	assistantMsg, usage, streamErr := r.streamStep(ctx, snap.client, req, turnID, step)
	if streamErr != nil {
		return false, nil, usage, triggerStepPost(nil, usage, streamErr)
	}

	// 5. 写入 message.assistant 事件。
	if _, appendErr := r.log.Append(session.EventAssistantMessage, assistantMsg); appendErr != nil {
		wrapErr := fmt.Errorf("core: 写入 message.assistant 失败: %w", appendErr)
		return false, &assistantMsg, usage, triggerStepPost(&assistantMsg, usage, wrapErr)
	}

	// 6. 无工具调用时由 RunTurn 核对是否仍有补充指令。
	if len(assistantMsg.ToolCalls) == 0 {
		if postErr := triggerStepPost(&assistantMsg, usage, nil); postErr != nil {
			return false, &assistantMsg, usage, postErr
		}
		return true, &assistantMsg, usage, nil
	}

	// 7. 并发执行全部 tool_calls，按原始调用顺序写入 tool.result；异常或取消时补写失败结果。
	toolNames := make([]string, 0, len(assistantMsg.ToolCalls))
	for _, tc := range assistantMsg.ToolCalls {
		toolNames = append(toolNames, tc.Name)
	}
	r.setPhase(PhaseToolRunning, strings.Join(toolNames, ","))
	toolErr := r.executeToolsOrdered(ctx, turnID, step, assistantMsg.ToolCalls)
	if toolErr != nil {
		return false, &assistantMsg, usage, triggerStepPost(&assistantMsg, usage, toolErr)
	}

	// 8. 触发 step/post。
	if postErr := triggerStepPost(&assistantMsg, usage, nil); postErr != nil {
		return false, &assistantMsg, usage, postErr
	}
	return false, &assistantMsg, usage, nil
}

type streamToolAcc struct {
	index int
	id    string
	name  string
	args  strings.Builder
}

func (r *Runner) streamStep(ctx context.Context, client llm.Client, req llm.ChatRequest, turnID, step int) (session.AssistantMessage, llm.Usage, error) {
	for {
		r.setPhase(PhaseLLMRequesting, "")
		stream, err := client.Stream(ctx, req)
		if err != nil {
			return session.AssistantMessage{}, llm.Usage{}, err
		}
		msg, usage, err := r.readStream(ctx, stream, turnID, step)
		retry, ok := stream.(interface {
			RetryContext(context.Context) (context.Context, bool)
		})
		if err == nil || !ok {
			return msg, usage, err
		}
		next, ok := retry.RetryContext(ctx)
		if !ok {
			return msg, usage, err
		}
		// 工具只在整条消息落盘后执行。换源时撤回本步预览，重新累积正文、推理和工具参数。
		reset := r.newHookEvent(HookLLMStream, turnID, step)
		reset.StreamEvent = &llm.StreamEvent{Type: llm.EventReset}
		if _, hookErr := r.hooks.Trigger(ctx, reset); hookErr != nil {
			return session.AssistantMessage{}, usage, hookErr
		}
		ctx = next
	}
}

func (r *Runner) readStream(ctx context.Context, stream llm.Stream, turnID, step int) (session.AssistantMessage, llm.Usage, error) {
	defer stream.Close()

	var (
		textBuf      strings.Builder
		reasoningBuf strings.Builder
		toolsByIdx   = make(map[int]*streamToolAcc)
		usage        llm.Usage
		hasUsage     bool
		finishReason string
	)

	getTool := func(idx int) *streamToolAcc {
		acc, ok := toolsByIdx[idx]
		if !ok {
			acc = &streamToolAcc{index: idx}
			toolsByIdx[idx] = acc
		}
		return acc
	}

	for {
		se, nextErr := stream.Next()
		if nextErr == io.EOF {
			break
		}
		if nextErr != nil {
			return session.AssistantMessage{}, usage, nextErr
		}
		r.touchStream()

		streamEv := r.newHookEvent(HookLLMStream, turnID, step)
		seCopy := se
		streamEv.StreamEvent = &seCopy
		if _, hookErr := r.hooks.Trigger(ctx, streamEv); hookErr != nil {
			return session.AssistantMessage{}, usage, hookErr
		}

		switch se.Type {
		case llm.EventTextDelta:
			textBuf.WriteString(se.Text)
		case llm.EventReasoningDelta:
			reasoningBuf.WriteString(se.Text)
		case llm.EventToolCallStart:
			acc := getTool(se.ToolIndex)
			if se.ToolCallID != "" {
				acc.id = se.ToolCallID
			}
			if se.ToolName != "" {
				acc.name = se.ToolName
			}
		case llm.EventToolCallDelta:
			acc := getTool(se.ToolIndex)
			if se.ToolCallID != "" {
				acc.id = se.ToolCallID
			}
			if se.ToolName != "" {
				acc.name = se.ToolName
			}
			acc.args.WriteString(se.ArgsDelta)
		case llm.EventUsage:
			if se.Usage != nil {
				usage = *se.Usage
				hasUsage = true
			}
		case llm.EventDone:
			if se.FinishReason != "" {
				finishReason = se.FinishReason
			}
		}
	}

	var toolCalls []llm.ToolCall
	if len(toolsByIdx) > 0 {
		indices := make([]int, 0, len(toolsByIdx))
		for idx := range toolsByIdx {
			indices = append(indices, idx)
		}
		slices.Sort(indices)

		toolCalls = make([]llm.ToolCall, 0, len(indices))
		for i, idx := range indices {
			acc := toolsByIdx[idx]
			id := acc.id
			if id == "" {
				id = fmt.Sprintf("call_%d_%d_%d", turnID, step, i)
			}
			toolCalls = append(toolCalls, llm.ToolCall{
				ID:        id,
				Name:      acc.name,
				Arguments: acc.args.String(),
			})
		}
	}

	msg := session.AssistantMessage{
		Content:      textBuf.String(),
		Reasoning:    reasoningBuf.String(),
		ToolCalls:    toolCalls,
		FinishReason: finishReason,
	}
	if hasUsage {
		u := usage
		msg.Usage = &u
	}
	return msg, usage, nil
}

type toolOutcome struct {
	output    string
	isError   bool
	completed bool
	fatalErr  error
}

// executeToolsOrdered 并发执行当前 Step 的全部工具调用，并严格按原始顺序写回 tool.result。
// 无论发生取消、Hook 异常还是工具 panic，均确保每个 tool_call 都有对应的 tool.result 写入日志。
func (r *Runner) executeToolsOrdered(ctx context.Context, turnID, step int, toolCalls []llm.ToolCall) error {
	stepCtx, cancelStep := context.WithCancel(ctx)
	defer cancelStep()

	outcomes := make([]toolOutcome, len(toolCalls))
	var wg sync.WaitGroup

	for i, tc := range toolCalls {
		wg.Add(1)
		go func(idx int, call llm.ToolCall) {
			defer wg.Done()
			outcome := r.executeSingleTool(stepCtx, turnID, step, call)
			if outcome.fatalErr != nil {
				cancelStep()
			}
			outcomes[idx] = outcome
		}(i, tc)
	}
	wg.Wait()

	var firstErr error
	for i, tc := range toolCalls {
		out := outcomes[i]
		if out.fatalErr != nil && firstErr == nil {
			firstErr = out.fatalErr
		}

		// Step 取消或工具未完成时，强制补写 is_error: true 的失败结果，保证消息序列合法。
		if !out.completed {
			out.isError = true
			if out.output == "" {
				switch {
				case out.fatalErr != nil:
					out.output = fmt.Sprintf("工具调用异常中断: %v", out.fatalErr)
				case ctx.Err() != nil:
					out.output = fmt.Sprintf("工具调用已取消: %v", ctx.Err())
				default:
					out.output = "工具调用未完成（步骤异常中断）"
				}
			}
		}

		content, spilledPath := r.applySpill(tc.Name, out.output)

		postEv := r.newHookEvent(HookToolPostExecute, turnID, step)
		postEv.ToolCall = tc
		postEv.ToolOutput = content
		postEv.ToolIsError = out.isError
		postEv.SpilledPath = spilledPath

		postCtx := ctx
		if ctx.Err() != nil || firstErr != nil {
			postCtx = context.WithoutCancel(ctx)
		}
		if _, postErr := r.hooks.Trigger(postCtx, postEv); postErr != nil && firstErr == nil {
			firstErr = postErr
		}

		if _, appendErr := r.log.Append(session.EventToolResult, session.ToolResult{
			ToolCallID:  tc.ID,
			Name:        tc.Name,
			Content:     postEv.ToolOutput,
			IsError:     postEv.ToolIsError,
			SpilledPath: postEv.SpilledPath,
		}); appendErr != nil && firstErr == nil {
			firstErr = fmt.Errorf("core: 写入 tool.result(%s) 失败: %w", tc.ID, appendErr)
		}
	}

	if firstErr != nil {
		return firstErr
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return nil
}

func (r *Runner) executeSingleTool(ctx context.Context, turnID, step int, tc llm.ToolCall) (out toolOutcome) {
	defer func() {
		if rec := recover(); rec != nil {
			out = toolOutcome{
				output:    fmt.Sprintf("工具 %s 执行发生 panic: %v", tc.Name, rec),
				isError:   true,
				completed: true,
			}
		}
	}()

	if err := ctx.Err(); err != nil {
		return toolOutcome{
			output:    fmt.Sprintf("工具调用已取消: %v", err),
			isError:   true,
			completed: false,
		}
	}

	preEv := r.newHookEvent(HookToolPreExecute, turnID, step)
	preEv.ToolCall = tc
	res, err := r.hooks.Trigger(ctx, preEv)
	if err != nil {
		return toolOutcome{
			output:    fmt.Sprintf("工具调用前置检查失败: %v", err),
			isError:   true,
			completed: false,
			fatalErr:  err,
		}
	}
	if res.Decision == DecisionDeny {
		return toolOutcome{
			output:    res.Reason,
			isError:   true,
			completed: true,
		}
	}

	tool, ok := r.tools.Get(tc.Name)
	if !ok {
		return toolOutcome{
			output:    fmt.Sprintf("未知工具: %s", tc.Name),
			isError:   true,
			completed: true,
		}
	}

	rawArgs := json.RawMessage(strings.TrimSpace(tc.Arguments))
	if len(rawArgs) == 0 {
		rawArgs = json.RawMessage("{}")
	}

	result, execErr := tool.Execute(ctx, rawArgs)
	if execErr != nil {
		msg := fmt.Sprintf("工具执行失败: %v", execErr)
		if result != "" {
			msg = fmt.Sprintf("%s\n错误: %v", result, execErr)
		}
		return toolOutcome{
			output:    msg,
			isError:   true,
			completed: true,
		}
	}

	return toolOutcome{
		output:    result,
		isError:   false,
		completed: true,
	}
}

func (r *Runner) applySpill(toolName, content string) (string, string) {
	seq := r.log.NextSeq()
	var (
		res session.SpillResult
		err error
	)
	if r.spillDir != "" {
		res, err = session.SpillOutputToDir(r.spillDir, r.log.ID(), seq, toolName, content, r.spillBytes)
	} else {
		res, err = session.SpillOutput(r.log.ID(), seq, toolName, content, r.spillBytes)
	}
	if err != nil {
		// 落盘失败时不阻断 tool.result 写入，避免破坏会话消息配对完整性。
		return fmt.Sprintf("%s\n\n[警告: 超长输出落盘失败: %v]", content, err), ""
	}
	return res.Content, res.SpilledPath
}

func (r *Runner) autoCompactHook() HookFunc {
	return func(ctx context.Context, _ *HookEvent) (HookResult, error) {
		snap := r.snapshotModelConfig()
		if snap.contextWindow <= 0 {
			return AllowResult(), nil
		}
		_, err := session.CompactIfNeeded(ctx, r.log, snap.systemPrompt, session.CompactConfig{
			Client:          snap.client,
			Model:           snap.model,
			ReasoningEffort: snap.reasoningEffort,
			ContextWindow:   snap.contextWindow,
			CompactRatio:    r.compactRatio,
			KeepRecentSteps: r.keepRecentSteps,
		})
		if err != nil {
			return HookResult{}, err
		}
		return AllowResult(), nil
	}
}

type modelSnapshot struct {
	client          llm.Client
	systemPrompt    string
	model           string
	reasoningEffort string
	maxTokens       int
	temperature     *float64
	stop            []string
	contextWindow   int
}

// ContextWindow 返回当前客户端的有效上限，供界面快照与自动压缩共用。
func (r *Runner) ContextWindow() int {
	return r.snapshotModelConfig().contextWindow
}

func (r *Runner) snapshotModelConfig() modelSnapshot {
	r.mu.RLock()
	defer r.mu.RUnlock()
	// 上限绑定当前客户端，切换模型后旧请求的迟到响应不会覆盖新模型。
	window := r.contextWindow
	if dynamic, ok := r.client.(interface{ ContextWindow() int }); ok {
		window = dynamic.ContextWindow()
	}
	return modelSnapshot{
		client:          r.client,
		systemPrompt:    r.systemPrompt,
		model:           r.model,
		reasoningEffort: r.reasoningEffort,
		maxTokens:       r.maxTokens,
		temperature:     r.temperature,
		stop:            slices.Clone(r.stop),
		contextWindow:   window,
	}
}

func (r *Runner) newHookEvent(point HookPoint, turnID, step int) *HookEvent {
	meta := r.log.Meta()
	return &HookEvent{
		Point:     point,
		SessionID: r.log.ID(),
		Mode:      meta.Mode,
		Workspace: meta.WorkspacePath,
		TurnID:    turnID,
		Step:      step,
		Log:       r.log,
	}
}

func recoverTurnSeq(log *session.Log) int {
	maxTurn := 0
	for _, ev := range log.Events(0) {
		if ev.Type != session.EventTurnStart {
			continue
		}
		var ts session.TurnStart
		if err := ev.DecodeData(&ts); err == nil && ts.TurnID > maxTurn {
			maxTurn = ts.TurnID
		} else {
			maxTurn++
		}
	}
	return maxTurn
}

func classifyTurnReason(ctx context.Context, err error) string {
	if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return session.TurnReasonCancelled
	}
	return session.TurnReasonError
}

func addUsage(dst *llm.Usage, delta llm.Usage) {
	dst.InputTokens += delta.InputTokens
	dst.OutputTokens += delta.OutputTokens
	dst.CacheReadTokens += delta.CacheReadTokens
	dst.CacheWriteTokens += delta.CacheWriteTokens
}
