// Package core 实现 Agent 工具注册表、8 点 Hook 链、循环防护与 Turn/Step 核心执行循环。
// 本包仅依赖 internal/llm 与 internal/session。
package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/ljx5346-pixel/L-Agent/internal/llm"
)

var (
	// ErrInvalidTool 表示注册的工具为 nil 或名称非法。
	ErrInvalidTool = errors.New("core: 非法工具定义")
	// ErrDuplicateTool 表示同名工具已注册。
	ErrDuplicateTool = errors.New("core: 工具名称重复")
)

// Tool 定义可供 Agent 模型调用的工具接口。
type Tool interface {
	Name() string
	Description() string
	Parameters() json.RawMessage
	Execute(ctx context.Context, args json.RawMessage) (string, error)
}

// Registry 管理已注册的工具集合，支持并发安全的注册、查询与模型声明导出。
type Registry struct {
	mu    sync.RWMutex
	tools map[string]Tool
}

// NewRegistry 创建空的工具注册表。
func NewRegistry() *Registry {
	return &Registry{
		tools: make(map[string]Tool),
	}
}

// Register 注册一个工具；名称为空或已存在时返回错误。
func (r *Registry) Register(t Tool) error {
	if r == nil {
		return errors.New("core: 工具注册表为空")
	}
	if t == nil {
		return fmt.Errorf("%w: 工具不能为 nil", ErrInvalidTool)
	}
	name := strings.TrimSpace(t.Name())
	if name == "" {
		return fmt.Errorf("%w: 工具名称不能为空", ErrInvalidTool)
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.tools[name]; exists {
		return fmt.Errorf("%w: %q", ErrDuplicateTool, name)
	}
	r.tools[name] = t
	return nil
}

// Unregister 按名称移除已注册工具。
func (r *Registry) Unregister(name string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	delete(r.tools, name)
	r.mu.Unlock()
}

// Get 按名称查询工具。
func (r *Registry) Get(name string) (Tool, bool) {
	if r == nil {
		return nil, false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	t, ok := r.tools[name]
	return t, ok
}

// Has 判断指定名称的工具是否已注册。
func (r *Registry) Has(name string) bool {
	_, ok := r.Get(name)
	return ok
}

// Names 返回按字典序排列的已注册工具名列表。
func (r *Registry) Names() []string {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	names := make([]string, 0, len(r.tools))
	for name := range r.tools {
		names = append(names, name)
	}
	r.mu.RUnlock()
	slices.Sort(names)
	return names
}

// Definitions 导出供模型使用的工具定义列表，按工具名稳定排序以利于提示词缓存命中。
func (r *Registry) Definitions() []llm.ToolDef {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	names := make([]string, 0, len(r.tools))
	for name := range r.tools {
		names = append(names, name)
	}
	slices.Sort(names)

	defs := make([]llm.ToolDef, 0, len(names))
	for _, name := range names {
		t := r.tools[name]
		params := bytes.TrimSpace(t.Parameters())
		if len(params) == 0 {
			params = json.RawMessage("{}")
		} else {
			params = bytes.Clone(params)
		}
		defs = append(defs, llm.ToolDef{
			Name:        name,
			Description: t.Description(),
			Parameters:  params,
		})
	}
	r.mu.RUnlock()
	return defs
}

// Clone 复制当前注册表的浅拷贝，供子会话或执行器按需裁剪工具集。
func (r *Registry) Clone() *Registry {
	next := NewRegistry()
	if r == nil {
		return next
	}
	r.mu.RLock()
	for name, t := range r.tools {
		next.tools[name] = t
	}
	r.mu.RUnlock()
	return next
}
