// Package llm 提供统一的流式模型对话接口、协议适配器与档位路由。
// 本包不依赖任何 internal/ 内部包。
package llm

import (
	"context"
	"encoding/json"
	"fmt"
)

// Client 是统一的流式模型客户端接口。
type Client interface {
	Stream(ctx context.Context, req ChatRequest) (Stream, error)
}

// Stream 表示一次流式模型响应，Next 在流正常结束时返回 io.EOF。
type Stream interface {
	Next() (StreamEvent, error)
	Close() error
}

// 统一消息角色常量。
const (
	RoleSystem    = "system"
	RoleUser      = "user"
	RoleAssistant = "assistant"
	RoleTool      = "tool"
)

// 流式事件类型常量。
const (
	EventTextDelta      = "text_delta"
	EventReasoningDelta = "reasoning_delta"
	EventToolCallStart  = "tool_call_start"
	EventToolCallDelta  = "tool_call_delta"
	EventUsage          = "usage"
	EventDone           = "done"
	// EventReset 仅由执行器在换源时发给流式钩子，不属于上游协议。
	EventReset = "reset"
)

// 支持的模型协议常量。
const (
	ProtocolOpenAI    = "openai"
	ProtocolAnthropic = "anthropic"
)

// Message 是与底层协议无关的统一对话消息。
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content,omitempty"`
	// Images 是随消息一起发送的图片附件；纯文本消息保持与既有行为完全兼容。
	Images     []ImagePart `json:"images,omitempty"`
	Reasoning  string      `json:"reasoning,omitempty"`
	ToolCalls  []ToolCall  `json:"tool_calls,omitempty"`
	ToolCallID string      `json:"tool_call_id,omitempty"`
	Name       string      `json:"name,omitempty"`
}

// ImagePart 是消息中的一个图片附件。
// URL 用于远程图片地址；内联图片使用 MediaType 与 Data（base64 编码的图片字节）。
type ImagePart struct {
	URL       string `json:"url,omitempty"`
	MediaType string `json:"media_type,omitempty"`
	Data      string `json:"data,omitempty"`
}

// ToolDef 描述可提供给模型调用的工具声明。
type ToolDef struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

// ToolCall 表示模型发起的一次工具调用。
type ToolCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// ChatRequest 是发起一次流式模型对话的请求参数。
type ChatRequest struct {
	Model           string    `json:"model"`
	Messages        []Message `json:"messages"`
	Tools           []ToolDef `json:"tools,omitempty"`
	ReasoningEffort string    `json:"reasoning_effort,omitempty"`
	MaxTokens       int       `json:"max_tokens,omitempty"`
	Temperature     *float64  `json:"temperature,omitempty"`
	Stop            []string  `json:"stop,omitempty"`
}

// StreamEvent 表示流式输出中的单个增量、用量或结束事件。
type StreamEvent struct {
	Type         string `json:"type"`
	Text         string `json:"text,omitempty"`
	ToolIndex    int    `json:"tool_index,omitempty"`
	ToolCallID   string `json:"tool_call_id,omitempty"`
	ToolName     string `json:"tool_name,omitempty"`
	ArgsDelta    string `json:"args_delta,omitempty"`
	Usage        *Usage `json:"usage,omitempty"`
	FinishReason string `json:"finish_reason,omitempty"`
}

// Usage 统计单次模型响应的 Token 用量。
type Usage struct {
	InputTokens      int `json:"input_tokens"`
	OutputTokens     int `json:"output_tokens"`
	CacheReadTokens  int `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens int `json:"cache_write_tokens,omitempty"`
}

// EndpointConfig 描述一个模型服务接入点配置。
type EndpointConfig struct {
	Protocol   string `yaml:"protocol" json:"protocol"`
	BaseURL    string `yaml:"base_url" json:"base_url"`
	APIKey     string `yaml:"api_key" json:"api_key"`
	APIKeyFile string `yaml:"api_key_file" json:"api_key_file"`
}

// TierConfig 描述一个模型档位路由配置。
type TierConfig struct {
	Endpoint      string `yaml:"endpoint" json:"endpoint"`
	Channel       string `yaml:"channel" json:"channel"`
	Model         string `yaml:"model" json:"model"`
	Reasoning     string `yaml:"reasoning" json:"reasoning"`
	ContextWindow int    `yaml:"context_window" json:"context_window"`
}

// APIError 表示模型服务端返回的非 2xx HTTP 错误或流内错误。
type APIError struct {
	StatusCode int
	Summary    string
	Body       string
}

func (e *APIError) Error() string {
	if e == nil {
		return "<nil>"
	}
	if e.Summary != "" {
		return fmt.Sprintf("llm: http %d: %s", e.StatusCode, e.Summary)
	}
	return fmt.Sprintf("llm: http %d", e.StatusCode)
}
