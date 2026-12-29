// Package tools 实现内置工具（含 dispatch 下发工具与 design 本地设计工作台工具）与 Windows Job Object 进程树托管。
// 本包仅依赖 internal/core、internal/skills 与 internal/session；下发与设计工作台能力分别经 DispatchBackend、DesignBackend 注入。
package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/ljx5346-pixel/L-Agent/internal/core"
	"github.com/ljx5346-pixel/L-Agent/internal/session"
	"github.com/ljx5346-pixel/L-Agent/internal/skills"
)

// 内置工具名常量，与 M1 技术方案表 7-1 一致；dispatch 是 M4 新增的原生下发工具。
const (
	ToolRead     = "read"
	ToolWrite    = "write"
	ToolEdit     = "edit"
	ToolGlob     = "glob"
	ToolGrep     = "grep"
	ToolShell    = "shell"
	ToolTodo     = "todo"
	ToolAskUser  = "ask_user"
	ToolSkill    = "skill"
	ToolSubagent = "subagent"
	ToolDispatch = "dispatch"
)

// TodoFunc 更新本会话待办清单并写入 todo.updated 事件。
type TodoFunc func(ctx context.Context, items []session.TodoItem) error

// Asker 向用户发出提问并挂起等待回答；options 为空表示自由作答。
type Asker func(ctx context.Context, question string, options []string) (string, error)

// SubagentRequest 是启动子会话所需的参数。
type SubagentRequest struct {
	// Tier 是子会话使用的模型档位；空串表示沿用父会话档位。
	Tier string
	// Role 是子会话的角色约束说明。
	Role string
	// Prompt 是交给子会话的任务描述。
	Prompt string
}

// SubagentRunner 启动 mode == subagent 的子会话并返回其最终文本结论。
// 由调用方注入，避免本包反向依赖 daemon。
type SubagentRunner func(ctx context.Context, req SubagentRequest) (string, error)

// DispatchContext 保存内置 dispatch 工具绑定的工作区与发起会话标识，
// 由工具上下文注入并交给服务端核对，防止请求体伪造来源或跨工作区访问。
type DispatchContext struct {
	TargetProject string
	WorkspacePath string
	SessionID     string
}

type dispatchContextKey struct{}

// WithDispatchContext 将工作区与发起会话绑定到工具调用上下文。
func WithDispatchContext(ctx context.Context, dc DispatchContext) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, dispatchContextKey{}, DispatchContext{
		WorkspacePath: strings.TrimSpace(dc.WorkspacePath),
		TargetProject: strings.TrimSpace(dc.TargetProject),
		SessionID:     strings.TrimSpace(dc.SessionID),
	})
}

// DispatchContextFrom 从工具调用上下文提取绑定的工作区与发起会话。
func DispatchContextFrom(ctx context.Context) (DispatchContext, bool) {
	if ctx == nil {
		return DispatchContext{}, false
	}
	dc, ok := ctx.Value(dispatchContextKey{}).(DispatchContext)
	if !ok {
		return DispatchContext{}, false
	}
	return dc, dc.WorkspacePath != "" || dc.SessionID != ""
}

// Options 配置内置工具的运行上下文与注入回调。
type Options struct {
	// CWD 是相对路径的解析基准；为空时取进程当前工作目录。
	CWD string
	// Skills 是技能加载器；为空时按 CWD 与当前用户主目录新建。
	Skills *skills.Loader
	// ExecutorMode 与 SubagentMode 为 true 时不注册 ask_user。
	ExecutorMode bool
	SubagentMode bool
	// SessionID 是当前会话标识；非空时供会话关联的内置工具绑定来源会话。
	SessionID string
	// AllowTools 非空时按白名单过滤内置工具（比较忽略大小写与首尾空白），空时全量注册。
	AllowTools []string
	// Dispatch 是下发后端；非空时注册 dispatch 原生工具。
	Dispatch DispatchBackend
	// Design 是本地设计工作台后端；非空时注册 design_* 原生工具，并移除外部同名重复工具。
	Design DesignBackend
	// Schedule 是定时任务后端；非空时才按预设作用域注册 schedule_* 工具，不默认对所有 Agent 开放。
	Schedule ScheduleBackend
	// ScheduleTools 显式限定开放的定时任务工具名；非空时仅注册名单内的 schedule_* 工具。
	ScheduleTools []string
	// Todo、Asker、Subagent 是注入回调；为空的工具在执行时返回明确错误。
	Todo     TodoFunc
	Asker    Asker
	Subagent SubagentRunner
}

// toolset 是全部内置工具共享的运行上下文。
type toolset struct {
	opts Options
	cwd  string
}

// RegisterBuiltins 按方案表 7-1 注册全部内置工具；opts.ExecutorMode 或 opts.SubagentMode
// 为 true 时不注册 ask_user，opts.Dispatch 为空时不注册 dispatch，opts.Design 为空时不注册 design_*，
// opts.Schedule 为空时不注册 schedule_*。opts.AllowTools 非空时只注册白名单内的工具；
// opts.ScheduleTools 非空时进一步限定定时任务工具子集。任一工具注册失败（如名称重复）时返回错误。
func RegisterBuiltins(reg *core.Registry, opts Options) error {
	if reg == nil {
		return fmt.Errorf("tools: 工具注册表不能为空")
	}

	cwd := strings.TrimSpace(opts.CWD)
	if cwd == "" {
		wd, err := os.Getwd()
		if err != nil {
			return fmt.Errorf("tools: 无法确定当前工作目录: %w", err)
		}
		cwd = wd
	}
	if opts.Skills == nil {
		opts.Skills = skills.NewLoader(cwd, "")
	}

	ts := &toolset{opts: opts, cwd: cwd}

	all := []core.Tool{
		&readTool{ts: ts},
		&writeTool{ts: ts},
		&editTool{ts: ts},
		&globTool{ts: ts},
		&grepTool{ts: ts},
		&shellTool{ts: ts},
		&todoTool{ts: ts},
		&skillTool{ts: ts},
		&subagentTool{ts: ts},
	}
	if !opts.ExecutorMode && !opts.SubagentMode {
		all = append(all, &askUserTool{ts: ts})
		if opts.Dispatch != nil {
			all = append(all, &dispatchTool{ts: ts})
		}
	}
	if opts.Design != nil {
		StripExternalDesignDuplicates(reg)
		all = append(all, designTools(ts)...)
	}

	allow := newToolAllowlist(opts.AllowTools)
	for _, t := range all {
		if allow != nil && !allow[strings.ToLower(t.Name())] {
			continue
		}
		if err := reg.Register(t); err != nil {
			return fmt.Errorf("tools: 注册内置工具失败: %w", err)
		}
	}
	if opts.Schedule != nil {
		scheduleAllow := newToolAllowlist(opts.ScheduleTools)
		for _, t := range scheduleTools(ts) {
			key := strings.ToLower(t.Name())
			if scheduleAllow != nil {
				if !scheduleAllow[key] {
					continue
				}
			} else if allow != nil && !allow[key] {
				continue
			}
			if err := reg.Register(t); err != nil {
				return fmt.Errorf("tools: 注册定时任务工具失败: %w", err)
			}
		}
	}
	return nil
}

// newToolAllowlist 把工具白名单规整为查表结构；输入为空时返回 nil 表示不过滤。
func newToolAllowlist(names []string) map[string]bool {
	out := make(map[string]bool, len(names))
	for _, name := range names {
		if key := strings.ToLower(strings.TrimSpace(name)); key != "" {
			out[key] = true
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// resolve 把工具参数中的路径解析为绝对路径；相对路径相对工作目录。
func (t *toolset) resolve(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return t.cwd
	}
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Join(t.cwd, p)
}

// decodeArgs 解析工具参数 JSON；空参数按零值处理。
func decodeArgs(raw json.RawMessage, dst any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return nil
	}
	if err := json.Unmarshal(trimmed, dst); err != nil {
		return fmt.Errorf("参数解析失败: %w", err)
	}
	return nil
}

func requireText(name, value string) error {
	if strings.TrimSpace(value) == "" {
		return fmt.Errorf("参数 %s 不能为空", name)
	}
	return nil
}
