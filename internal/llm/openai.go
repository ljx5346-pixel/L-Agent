package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
)

// OpenAIClient 是 OpenAI Chat Completions 协议的流式客户端。
type OpenAIClient struct {
	cfg  EndpointConfig
	http *http.Client
}

// NewOpenAIClient 创建 OpenAI Chat Completions 适配器实例。
func NewOpenAIClient(cfg EndpointConfig) *OpenAIClient {
	return &OpenAIClient{
		cfg:  cfg,
		http: newStreamingHTTPClient(),
	}
}

type openAIRequest struct {
	Model           string            `json:"model"`
	Messages        []openAIMessage   `json:"messages"`
	Tools           []openAITool      `json:"tools,omitempty"`
	Stream          bool              `json:"stream"`
	StreamOptions   *openAIStreamOpts `json:"stream_options,omitempty"`
	ReasoningEffort string            `json:"reasoning_effort,omitempty"`
	MaxTokens       int               `json:"max_tokens,omitempty"`
	Temperature     *float64          `json:"temperature,omitempty"`
	Stop            []string          `json:"stop,omitempty"`
	// Thinking 是 DeepSeek 专属扩展字段：显式开关思考模式。
	// DeepSeek 官方文档（thinking_mode）明确要求关闭思考需要
	// {"thinking":{"type":"disabled"}}，仅传 reasoning_effort 不保证真正关闭；
	// 仅在目标模型为 DeepSeek 系列时才序列化该字段，避免污染其他 OpenAI 协议供应商的请求体。
	Thinking *openAIThinking `json:"thinking,omitempty"`
}

type openAIThinking struct {
	Type string `json:"type"`
}

// isDeepSeekModel 判断目标模型名是否属于 DeepSeek 系列（大小写不敏感）。
func isDeepSeekModel(model string) bool {
	return strings.Contains(strings.ToLower(strings.TrimSpace(model)), "deepseek")
}

type openAIStreamOpts struct {
	IncludeUsage bool `json:"include_usage"`
}

type openAIMessage struct {
	Role       string           `json:"role"`
	Content    any              `json:"content,omitempty"`
	ToolCalls  []openAIToolCall `json:"tool_calls,omitempty"`
	ToolCallID string           `json:"tool_call_id,omitempty"`
	Name       string           `json:"name,omitempty"`
}

type openAITool struct {
	Type     string             `json:"type"`
	Function openAIToolFunction `json:"function"`
}

type openAIToolFunction struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

type openAIToolCall struct {
	Index    int                `json:"index,omitempty"`
	ID       string             `json:"id,omitempty"`
	Type     string             `json:"type,omitempty"`
	Function openAICallFunction `json:"function"`
}

type openAICallFunction struct {
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments"`
}

// Stream 向 OpenAI Chat Completions 端点发起流式对话请求。
func (c *OpenAIClient) Stream(ctx context.Context, req ChatRequest) (Stream, error) {
	baseURL := strings.TrimRight(strings.TrimSpace(c.cfg.BaseURL), "/")
	if baseURL == "" {
		return nil, fmt.Errorf("llm/openai: base_url 不能为空")
	}
	apiKey, err := resolveAPIKey(c.cfg.APIKey, c.cfg.APIKeyFile)
	if err != nil {
		return nil, err
	}

	payload := openAIRequest{
		Model:           req.Model,
		Messages:        toOpenAIMessages(req.Messages),
		Tools:           toOpenAITools(req.Tools),
		Stream:          true,
		StreamOptions:   &openAIStreamOpts{IncludeUsage: true},
		ReasoningEffort: req.ReasoningEffort,
		MaxTokens:       req.MaxTokens,
		Temperature:     req.Temperature,
		Stop:            req.Stop,
	}
	// DeepSeek 思考开关：reasoning_effort 为空或 none 时必须显式下发
	// thinking:disabled，否则 DeepSeek 按文档默认即为思考模式、强度 high，
	// 仅凭空缺的 reasoning_effort 字段不保证关闭思考。
	// 非 none 档位则显式 enabled，避免依赖服务端缺省行为。
	if isDeepSeekModel(req.Model) {
		effort := strings.ToLower(strings.TrimSpace(req.ReasoningEffort))
		if effort == "" || effort == "none" || effort == "off" {
			payload.Thinking = &openAIThinking{Type: "disabled"}
			payload.ReasoningEffort = "" // DeepSeek 关闭思考时不应再传 reasoning_effort
		} else {
			payload.Thinking = &openAIThinking{Type: "enabled"}
		}
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("llm/openai: 编码请求失败: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/chat/completions", bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, fmt.Errorf("llm/openai: 构造请求失败: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")
	if apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+apiKey)
	}

	resp, err := c.http.Do(httpReq)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("llm/openai: 请求失败: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		defer resp.Body.Close()
		return nil, readAPIError(resp)
	}

	return &openAIStream{
		ctx:   ctx,
		body:  resp.Body,
		sse:   newSSEReader(resp.Body),
		tools: make(map[int]*openAIToolState),
	}, nil
}

func toOpenAIMessages(msgs []Message) []openAIMessage {
	out := make([]openAIMessage, 0, len(msgs))
	for _, m := range msgs {
		msg := openAIMessage{
			Role:       m.Role,
			ToolCallID: m.ToolCallID,
			Name:       m.Name,
		}
		if len(m.Images) > 0 {
			// 带图片时 content 必须改用内容块数组；纯文本仍保持字符串形态以兼容旧上游。
			msg.Content = toOpenAIContentParts(m.Content, m.Images)
			if len(m.ToolCalls) > 0 {
				msg.ToolCalls = toOpenAIToolCalls(m.ToolCalls)
			}
			out = append(out, msg)
			continue
		}
		// assistant 仅发起工具调用且正文为空时省略 content；其余消息保留 content 字段。
		if !(m.Role == RoleAssistant && m.Content == "" && len(m.ToolCalls) > 0) {
			content := m.Content
			msg.Content = &content
		}
		if len(m.ToolCalls) > 0 {
			msg.ToolCalls = toOpenAIToolCalls(m.ToolCalls)
		}
		out = append(out, msg)
	}
	return out
}

// toOpenAIToolCalls 把统一工具调用转换为 OpenAI 协议形态。
func toOpenAIToolCalls(calls []ToolCall) []openAIToolCall {
	out := make([]openAIToolCall, 0, len(calls))
	for _, tc := range calls {
		out = append(out, openAIToolCall{
			ID:   tc.ID,
			Type: "function",
			Function: openAICallFunction{
				Name:      tc.Name,
				Arguments: tc.Arguments,
			},
		})
	}
	return out
}

// toOpenAIContentParts 把文本与图片附件拼成 OpenAI 内容块数组。
func toOpenAIContentParts(text string, images []ImagePart) []map[string]any {
	parts := make([]map[string]any, 0, len(images)+1)
	if text != "" {
		parts = append(parts, map[string]any{"type": "text", "text": text})
	}
	for _, img := range images {
		url := strings.TrimSpace(img.URL)
		if url == "" && strings.TrimSpace(img.Data) != "" {
			mediaType := strings.TrimSpace(img.MediaType)
			if mediaType == "" {
				mediaType = "application/octet-stream"
			}
			url = "data:" + mediaType + ";base64," + strings.TrimSpace(img.Data)
		}
		if url == "" {
			continue
		}
		parts = append(parts, map[string]any{
			"type":      "image_url",
			"image_url": map[string]any{"url": url},
		})
	}
	return parts
}

func toOpenAITools(tools []ToolDef) []openAITool {
	if len(tools) == 0 {
		return nil
	}
	out := make([]openAITool, 0, len(tools))
	for _, t := range tools {
		params := t.Parameters
		if len(bytes.TrimSpace(params)) == 0 {
			params = json.RawMessage("{}")
		}
		out = append(out, openAITool{
			Type: "function",
			Function: openAIToolFunction{
				Name:        t.Name,
				Description: t.Description,
				Parameters:  params,
			},
		})
	}
	return out
}

type openAIToolState struct {
	index       int
	id          string
	name        string
	started     bool
	pendingArgs string
}

type openAIChunk struct {
	Choices []struct {
		Index int `json:"index"`
		Delta struct {
			Content          string           `json:"content"`
			ReasoningContent string           `json:"reasoning_content"`
			Reasoning        string           `json:"reasoning"`
			ToolCalls        []openAIToolCall `json:"tool_calls"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens             int `json:"prompt_tokens"`
		CompletionTokens         int `json:"completion_tokens"`
		PromptCacheHitTokens     int `json:"prompt_cache_hit_tokens"`
		CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
		PromptTokensDetails      struct {
			CachedTokens        int `json:"cached_tokens"`
			CacheCreationTokens int `json:"cache_creation_tokens"`
		} `json:"prompt_tokens_details"`
	} `json:"usage"`
	Error *struct {
		Message string `json:"message"`
		Type    string `json:"type"`
		Code    string `json:"code"`
		Status  int    `json:"status"`
	} `json:"error"`
}

type openAIStream struct {
	ctx          context.Context
	body         io.ReadCloser
	sse          *sseReader
	tools        map[int]*openAIToolState
	pending      []StreamEvent
	finishReason string
	done         bool
	emittedDone  bool
	closeOnce    sync.Once
}

func (s *openAIStream) Next() (StreamEvent, error) {
	for {
		if len(s.pending) > 0 {
			ev := s.pending[0]
			s.pending = s.pending[1:]
			return ev, nil
		}
		if s.done {
			return StreamEvent{}, io.EOF
		}
		if err := s.ctx.Err(); err != nil {
			return StreamEvent{}, err
		}

		rawEv, err := s.sse.Next()
		if err != nil {
			if err == io.EOF {
				s.finishStream()
				continue
			}
			if s.ctx.Err() != nil {
				return StreamEvent{}, s.ctx.Err()
			}
			return StreamEvent{}, fmt.Errorf("llm/openai: 读取流失败: %w", err)
		}

		data := strings.TrimSpace(rawEv.Data)
		if data == "" {
			continue
		}
		if data == "[DONE]" {
			s.finishStream()
			continue
		}

		var chunk openAIChunk
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			return StreamEvent{}, fmt.Errorf("llm/openai: 解析 SSE 数据失败: %w", err)
		}
		if chunk.Error != nil {
			status := chunk.Error.Status
			if status < 400 || status > 599 {
				status = http.StatusBadGateway
			}
			summary := strings.TrimSpace(chunk.Error.Message)
			if summary == "" {
				summary = "upstream stream error"
			}
			return StreamEvent{}, &APIError{
				StatusCode: status,
				Summary:    summary,
				Body:       data,
			}
		}

		if len(chunk.Choices) > 0 {
			choice := chunk.Choices[0]
			// 同时兼容 delta.reasoning_content（DeepSeek/JetHub）与 delta.reasoning（部分兼容网关）。
			if choice.Delta.ReasoningContent != "" {
				s.pending = append(s.pending, StreamEvent{
					Type: EventReasoningDelta,
					Text: choice.Delta.ReasoningContent,
				})
			} else if choice.Delta.Reasoning != "" {
				s.pending = append(s.pending, StreamEvent{
					Type: EventReasoningDelta,
					Text: choice.Delta.Reasoning,
				})
			}

			if choice.Delta.Content != "" {
				s.pending = append(s.pending, StreamEvent{
					Type: EventTextDelta,
					Text: choice.Delta.Content,
				})
			}

			for _, tc := range choice.Delta.ToolCalls {
				s.consumeToolDelta(tc)
			}

			if choice.FinishReason != "" {
				s.finishReason = choice.FinishReason
			}
		}

		if chunk.Usage != nil {
			cached := chunk.Usage.PromptTokensDetails.CachedTokens
			if cached == 0 {
				cached = chunk.Usage.PromptCacheHitTokens
			}
			cacheWrite := chunk.Usage.PromptTokensDetails.CacheCreationTokens
			if cacheWrite == 0 {
				cacheWrite = chunk.Usage.CacheCreationInputTokens
			}
			s.pending = append(s.pending, StreamEvent{
				Type: EventUsage,
				Usage: &Usage{
					InputTokens:      chunk.Usage.PromptTokens,
					OutputTokens:     chunk.Usage.CompletionTokens,
					CacheReadTokens:  cached,
					CacheWriteTokens: cacheWrite,
				},
			})
		}
	}
}

func (s *openAIStream) consumeToolDelta(tc openAIToolCall) {
	st, ok := s.tools[tc.Index]
	if !ok {
		st = &openAIToolState{index: tc.Index}
		s.tools[tc.Index] = st
	}
	if tc.ID != "" {
		st.id = tc.ID
	}
	if tc.Function.Name != "" {
		st.name = tc.Function.Name
	}

	if !st.started {
		if tc.Function.Arguments != "" {
			st.pendingArgs += tc.Function.Arguments
		}
		if st.name != "" {
			st.started = true
			s.pending = append(s.pending, StreamEvent{
				Type:       EventToolCallStart,
				ToolIndex:  st.index,
				ToolCallID: st.id,
				ToolName:   st.name,
			})
			if st.pendingArgs != "" {
				s.pending = append(s.pending, StreamEvent{
					Type:       EventToolCallDelta,
					ToolIndex:  st.index,
					ToolCallID: st.id,
					ToolName:   st.name,
					ArgsDelta:  st.pendingArgs,
				})
				st.pendingArgs = ""
			}
		}
		return
	}

	if tc.Function.Arguments != "" {
		s.pending = append(s.pending, StreamEvent{
			Type:       EventToolCallDelta,
			ToolIndex:  st.index,
			ToolCallID: st.id,
			ToolName:   st.name,
			ArgsDelta:  tc.Function.Arguments,
		})
	}
}

func (s *openAIStream) finishStream() {
	if len(s.tools) > 0 {
		indices := make([]int, 0, len(s.tools))
		for idx, st := range s.tools {
			if !st.started {
				indices = append(indices, idx)
			}
		}
		sort.Ints(indices)
		for _, idx := range indices {
			st := s.tools[idx]
			st.started = true
			s.pending = append(s.pending, StreamEvent{
				Type:       EventToolCallStart,
				ToolIndex:  st.index,
				ToolCallID: st.id,
				ToolName:   st.name,
			})
			if st.pendingArgs != "" {
				s.pending = append(s.pending, StreamEvent{
					Type:       EventToolCallDelta,
					ToolIndex:  st.index,
					ToolCallID: st.id,
					ToolName:   st.name,
					ArgsDelta:  st.pendingArgs,
				})
				st.pendingArgs = ""
			}
		}
	}

	s.done = true
	if !s.emittedDone {
		s.emittedDone = true
		s.pending = append(s.pending, StreamEvent{
			Type:         EventDone,
			FinishReason: s.finishReason,
		})
	}
}

func (s *openAIStream) Close() error {
	var err error
	s.closeOnce.Do(func() {
		if s.body != nil {
			err = s.body.Close()
		}
	})
	return err
}
