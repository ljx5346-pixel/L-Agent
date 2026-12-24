package core

import (
	"context"
	"slices"
	"strings"
	"sync"

	"github.com/ljx5346-pixel/L-Agent/internal/llm"
	"github.com/ljx5346-pixel/L-Agent/internal/session"
)

// HookPoint 标识 Agent 核心循环中的生命周期挂载点。
type HookPoint string

// M1 技术方案第 5 节定义的 8 个 Hook 点。
const (
	HookTurnStart       HookPoint = "turn/start"
	HookStepPre         HookPoint = "step/pre"
	HookLLMRequest      HookPoint = "llm/request"
	HookLLMStream       HookPoint = "llm/stream"
	HookToolPreExecute  HookPoint = "tool/pre-execute"
	HookToolPostExecute HookPoint = "tool/post-execute"
	HookStepPost        HookPoint = "step/post"
	HookTurnEnd         HookPoint = "turn/end"
)

// HookDecision 表示前置检查点（如 tool/pre-execute）的裁决结果。
type HookDecision string

const (
	// DecisionAllow 表示放行本次操作。
	DecisionAllow HookDecision = "allow"
	// DecisionDeny 表示拒绝本次操作，Runner 将跳过工具执行并把 Reason 作为错误结果返回模型。
	DecisionDeny HookDecision = "deny"
)

// HookResult 是单个 Hook 执行后的返回结果；零值等价于放行。
type HookResult struct {
	Decision HookDecision
	Reason   string
}

// AllowResult 返回放行裁决。
func AllowResult() HookResult {
	return HookResult{Decision: DecisionAllow}
}

// DenyResult 返回拒绝裁决及说明原因。
func DenyResult(reason string) HookResult {
	return HookResult{Decision: DecisionDeny, Reason: reason}
}

// HookEvent 承载单次 Hook 触发时的上下文信息；部分字段允许 Hook 在对应阶段读取或就地修改。
type HookEvent struct {
	Point     HookPoint
	SessionID string
	Mode      string
	Workspace string
	TurnID    int
	Step      int

	// turn/start、turn/end 阶段字段
	UserInput  string
	TurnReason string
	TurnUsage  llm.Usage
	TurnError  error

	// llm/request 阶段字段
	Request *llm.ChatRequest

	// llm/stream 阶段字段
	StreamEvent *llm.StreamEvent

	// tool/pre-execute、tool/post-execute 阶段字段
	ToolCall    llm.ToolCall
	ToolOutput  string
	ToolIsError bool
	SpilledPath string

	// step/post 阶段字段
	Assistant *session.AssistantMessage
	StepUsage llm.Usage
	StepError error

	// 会话日志引用，供自动压缩、审批记录等 Hook 访问历史或写入事件
	Log *session.Log
}

// HookFunc 是注册到指定 Hook 点的处理函数。
type HookFunc func(ctx context.Context, ev *HookEvent) (HookResult, error)

// HookChain 管理 8 个 Hook 点上的处理器列表，并发安全。
type HookChain struct {
	mu    sync.RWMutex
	hooks map[HookPoint][]HookFunc
}

// NewHookChain 创建空的 Hook 链。
func NewHookChain() *HookChain {
	return &HookChain{
		hooks: make(map[HookPoint][]HookFunc),
	}
}

// Register 在指定 Hook 点末尾追加一个处理函数。
func (c *HookChain) Register(point HookPoint, fn HookFunc) {
	if c == nil || fn == nil || point == "" {
		return
	}
	c.mu.Lock()
	c.hooks[point] = append(c.hooks[point], fn)
	c.mu.Unlock()
}

// Trigger 按注册顺序依次执行目标 Hook 点的所有处理器。
// 任一处理器返回错误时立即终止并返回该错误；
// 任一处理器返回 DecisionDeny 时立即短路并返回拒绝结果。
func (c *HookChain) Trigger(ctx context.Context, ev *HookEvent) (HookResult, error) {
	if c == nil || ev == nil {
		return AllowResult(), nil
	}

	c.mu.RLock()
	handlers := slices.Clone(c.hooks[ev.Point])
	c.mu.RUnlock()

	for _, fn := range handlers {
		res, err := fn(ctx, ev)
		if err != nil {
			return res, err
		}
		if res.Decision == DecisionDeny {
			if strings.TrimSpace(res.Reason) == "" {
				res.Reason = "工具调用被 Hook 拒绝"
			}
			return res, nil
		}
	}
	return AllowResult(), nil
}

// Has 判断指定 Hook 点是否已注册至少一个处理器。
func (c *HookChain) Has(point HookPoint) bool {
	return c.Count(point) > 0
}

// Count 返回指定 Hook 点已注册的处理器数量。
func (c *HookChain) Count(point HookPoint) int {
	if c == nil {
		return 0
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.hooks[point])
}

// Clone 复制当前 Hook 链，便于基于共享基础链派生独立会话链。
func (c *HookChain) Clone() *HookChain {
	next := NewHookChain()
	if c == nil {
		return next
	}
	c.mu.RLock()
	for pt, list := range c.hooks {
		next.hooks[pt] = slices.Clone(list)
	}
	c.mu.RUnlock()
	return next
}
