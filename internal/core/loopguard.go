package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
)

// DefaultLoopLimit 是同一 (toolName, canonicalArgs) 连续调用触发拦截的默认次数上限。
const DefaultLoopLimit = 3

// LoopGuard 监控连续相同的工具调用并在达到上限时拒绝执行，防止模型陷入死循环。
type LoopGuard struct {
	mu      sync.Mutex
	limit   int
	lastKey string
	streak  int
}

// NewLoopGuard 创建循环防护器；limit <= 0 时采用 DefaultLoopLimit（3）。
func NewLoopGuard(limit int) *LoopGuard {
	if limit <= 0 {
		limit = DefaultLoopLimit
	}
	return &LoopGuard{
		limit: limit,
	}
}

// Limit 返回当前的连续重复调用上限。
func (g *LoopGuard) Limit() int {
	if g == nil || g.limit <= 0 {
		return DefaultLoopLimit
	}
	return g.limit
}

// Reset 清空当前连续调用计数（例如新一轮 Turn 开始时）。
func (g *LoopGuard) Reset() {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.lastKey = ""
	g.streak = 0
	g.mu.Unlock()
}

// Check 记录本次 (toolName, canonicalArgsJSON) 调用并判断是否触发循环拦截。
// 当连续调用次数达到 limit 时返回 allowed=false 与面向模型的提示语。
func (g *LoopGuard) Check(toolName, rawArgs string) (allowed bool, reason string) {
	if g == nil {
		return true, ""
	}
	canonical := CanonicalizeArgs(rawArgs)
	key := toolName + "\x00" + canonical

	g.mu.Lock()
	defer g.mu.Unlock()

	if key == g.lastKey {
		g.streak++
	} else {
		g.lastKey = key
		g.streak = 1
	}

	if g.streak >= g.limit {
		return false, fmt.Sprintf(
			"检测到重复调用循环：工具 %q 使用相同参数已连续调用 %d 次（上限 %d 次），本次调用已被拒绝。请停止重复相同调用，检查已有结果并调整思路或改用其他操作。",
			toolName, g.streak, g.limit,
		)
	}
	return true, ""
}

// Hook 返回可挂载到 tool/pre-execute 的循环防护 Hook 函数。
func (g *LoopGuard) Hook() HookFunc {
	return func(_ context.Context, ev *HookEvent) (HookResult, error) {
		if ev == nil {
			return AllowResult(), nil
		}
		if allowed, reason := g.Check(ev.ToolCall.Name, ev.ToolCall.Arguments); !allowed {
			return DenyResult(reason), nil
		}
		return AllowResult(), nil
	}
}

// Attach 将循环防护挂载到 Hook 链的 tool/pre-execute，并在 turn/start 时自动重置计数。
func (g *LoopGuard) Attach(chain *HookChain) {
	if g == nil || chain == nil {
		return
	}
	chain.Register(HookTurnStart, func(_ context.Context, _ *HookEvent) (HookResult, error) {
		g.Reset()
		return AllowResult(), nil
	})
	chain.Register(HookToolPreExecute, g.Hook())
}

// CanonicalizeArgs 将工具参数 JSON 规范化（键按字典序递归排序并去除多余空白），
// 使等价 JSON 对象产生一致字符串；非合法 JSON 时退回去除首尾空白的原文。
func CanonicalizeArgs(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "{}"
	}

	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.UseNumber()
	var val any
	if err := dec.Decode(&val); err != nil {
		return trimmed
	}
	// 若首段 JSON 后还有多余非空白字符，视为非标准 JSON，直接回退原文。
	var trailing any
	if err := dec.Decode(&trailing); err == nil {
		return trimmed
	}

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(val); err != nil {
		return trimmed
	}
	return strings.TrimRight(buf.String(), "\n")
}
