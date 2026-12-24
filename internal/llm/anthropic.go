package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
)

const (
	anthropicAPIVersion       = "2023-06-01"
	defaultAnthropicMaxTokens = 8192
)

// AnthropicClient 是 Anthropic Messages 协议的流式客户端。
type AnthropicClient struct {
	cfg  EndpointConfig
	http *http.Client
}

// NewAnthropicClient 创建 Anthropic Messages 适配器实例。
func NewAnthropicClient(cfg EndpointConfig) *AnthropicClient {
	return &AnthropicClient{
		cfg:  cfg,
		http: newStreamingHTTPClient(),
	}
}

type anthropicRequest struct {
	Model         string             `json:"model"`
	System        string             `json:"system,omitempty"`
	Messages      []anthropicMessage `json:"messages"`
	Tools         []anthropicTool    `json:"tools,omitempty"`
	MaxTokens     int                `json:"max_tokens"`
	Stream        bool               `json:"stream"`
	Temperature   *float64           `json:"temperature,omitempty"`
	StopSequences []string           `json:"stop_sequences,omitempty"`
}

type anthropicMessage struct {
	Role    string                  `json:"role"`
	Content []anthropicContentBlock `json:"content"`
}

type anthropicContentBlock struct {
	Type      string                `json:"type"`
	Text      string                `json:"text,omitempty"`
	Source    *anthropicImageSource `json:"source,omitempty"`
	ID        string                `json:"id,omitempty"`
	Name      string                `json:"name,omitempty"`
	Input     json.RawMessage       `json:"input,omitempty"`
	ToolUseID string                `json:"tool_use_id,omitempty"`
	Content   string                `json:"content,omitempty"`
}

type anthropicImageSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type,omitempty"`
	Data      string `json:"data,omitempty"`
	URL       string `json:"url,omitempty"`
}

type anthropicTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema"`
}

// Stream 向 Anthropic Messages 端点发起流式对话请求。
func (c *AnthropicClient) Stream(ctx context.Context, req ChatRequest) (Stream, error) {
	baseURL := strings.TrimRight(strings.TrimSpace(c.cfg.BaseURL), "/")
	if baseURL == "" {
		return nil, fmt.Errorf("llm/anthropic: base_url 不能为空")
	}
	apiKey, err := resolveAPIKey(c.cfg.APIKey, c.cfg.APIKeyFile)
	if err != nil {
		return nil, err
	}

	systemPrompt, messages := toAnthropicMessages(req.Messages)
	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		maxTokens = defaultAnthropicMaxTokens
	}

	payload := anthropicRequest{
		Model:         req.Model,
		System:        systemPrompt,
		Messages:      messages,
		Tools:         toAnthropicTools(req.Tools),
		MaxTokens:     maxTokens,
		Stream:        true,
		Temperature:   req.Temperature,
		StopSequences: req.Stop,
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("llm/anthropic: 编码请求失败: %w", err)
	}

	endpoint := baseURL + "/v1/messages"
	if strings.HasSuffix(baseURL, "/v1") {
		endpoint = baseURL + "/messages"
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, fmt.Errorf("llm/anthropic: 构造请求失败: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")
	httpReq.Header.Set("anthropic-version", anthropicAPIVersion)
	if apiKey != "" {
		httpReq.Header.Set("x-api-key", apiKey)
	}

	resp, err := c.http.Do(httpReq)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("llm/anthropic: 请求失败: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		defer resp.Body.Close()
		return nil, readAPIError(resp)
	}

	return &anthropicStream{
		ctx:   ctx,
		body:  resp.Body,
		sse:   newSSEReader(resp.Body),
		tools: make(map[int]anthropicToolState),
	}, nil
}

func toAnthropicMessages(msgs []Message) (string, []anthropicMessage) {
	var sysParts []string
	out := make([]anthropicMessage, 0, len(msgs))

	appendBlocks := func(role string, blocks []anthropicContentBlock) {
		if len(blocks) == 0 {
			return
		}
		// Anthropic 要求 user 与 assistant 交替出现，连续同角色（如多个 tool_result）需合并。
		if n := len(out); n > 0 && out[n-1].Role == role {
			out[n-1].Content = append(out[n-1].Content, blocks...)
			return
		}
		out = append(out, anthropicMessage{
			Role:    role,
			Content: blocks,
		})
	}

	for _, m := range msgs {
		switch m.Role {
		case RoleSystem:
			if m.Content != "" {
				sysParts = append(sysParts, m.Content)
			}
		case RoleUser:
			if len(m.Images) == 0 {
				appendBlocks("user", []anthropicContentBlock{{
					Type: "text",
					Text: m.Content,
				}})
				continue
			}
			blocks := make([]anthropicContentBlock, 0, len(m.Images)+1)
			if m.Content != "" {
				blocks = append(blocks, anthropicContentBlock{
					Type: "text",
					Text: m.Content,
				})
			}
			for _, img := range m.Images {
				if block, ok := toAnthropicImageBlock(img); ok {
					blocks = append(blocks, block)
				}
			}
			if len(blocks) == 0 {
				blocks = []anthropicContentBlock{{Type: "text", Text: ""}}
			}
			appendBlocks("user", blocks)
		case RoleTool:
			appendBlocks("user", []anthropicContentBlock{{
				Type:      "tool_result",
				ToolUseID: m.ToolCallID,
				Content:   m.Content,
			}})
		case RoleAssistant:
			var blocks []anthropicContentBlock
			if m.Content != "" {
				blocks = append(blocks, anthropicContentBlock{
					Type: "text",
					Text: m.Content,
				})
			}
			for _, tc := range m.ToolCalls {
				input := json.RawMessage(strings.TrimSpace(tc.Arguments))
				if len(input) == 0 || !json.Valid(input) {
					input = json.RawMessage("{}")
				}
				blocks = append(blocks, anthropicContentBlock{
					Type:  "tool_use",
					ID:    tc.ID,
					Name:  tc.Name,
					Input: input,
				})
			}
			if len(blocks) == 0 {
				blocks = []anthropicContentBlock{{Type: "text", Text: ""}}
			}
			appendBlocks("assistant", blocks)
		}
	}

	return strings.Join(sysParts, "\n\n"), out
}

func toAnthropicImageBlock(img ImagePart) (anthropicContentBlock, bool) {
	if data := strings.TrimSpace(img.Data); data != "" {
		mediaType := strings.TrimSpace(img.MediaType)
		if mediaType == "" {
			mediaType = "application/octet-stream"
		}
		return anthropicContentBlock{
			Type: "image",
			Source: &anthropicImageSource{
				Type:      "base64",
				MediaType: mediaType,
				Data:      data,
			},
		}, true
	}
	if url := strings.TrimSpace(img.URL); url != "" {
		return anthropicContentBlock{
			Type: "image",
			Source: &anthropicImageSource{
				Type: "url",
				URL:  url,
			},
		}, true
	}
	return anthropicContentBlock{}, false
}

func toAnthropicTools(tools []ToolDef) []anthropicTool {
	if len(tools) == 0 {
		return nil
	}
	out := make([]anthropicTool, 0, len(tools))
	for _, t := range tools {
		schema := t.Parameters
		if len(bytes.TrimSpace(schema)) == 0 {
			schema = json.RawMessage("{}")
		}
		out = append(out, anthropicTool{
			Name:        t.Name,
			Description: t.Description,
			InputSchema: schema,
		})
	}
	return out
}

type anthropicToolState struct {
	id   string
	name string
}

type anthropicSSEEnvelope struct {
	Type    string `json:"type"`
	Index   int    `json:"index"`
	Message *struct {
		Usage *anthropicUsage `json:"usage"`
	} `json:"message"`
	ContentBlock *struct {
		Type     string `json:"type"`
		ID       string `json:"id"`
		Name     string `json:"name"`
		Text     string `json:"text"`
		Thinking string `json:"thinking"`
	} `json:"content_block"`
	Delta *struct {
		Type        string `json:"type"`
		Text        string `json:"text"`
		Thinking    string `json:"thinking"`
		PartialJSON string `json:"partial_json"`
		StopReason  string `json:"stop_reason"`
	} `json:"delta"`
	Usage *anthropicUsage `json:"usage"`
	Error *struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

type anthropicUsage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
}

type anthropicStream struct {
	ctx          context.Context
	body         io.ReadCloser
	sse          *sseReader
	tools        map[int]anthropicToolState
	usage        Usage
	pending      []StreamEvent
	finishReason string
	done         bool
	emittedDone  bool
	closeOnce    sync.Once
}

func (s *anthropicStream) Next() (StreamEvent, error) {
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
			return StreamEvent{}, fmt.Errorf("llm/anthropic: 读取流失败: %w", err)
		}

		data := strings.TrimSpace(rawEv.Data)
		if data == "" {
			continue
		}

		var payload anthropicSSEEnvelope
		if err := json.Unmarshal([]byte(data), &payload); err != nil {
			return StreamEvent{}, fmt.Errorf("llm/anthropic: 解析 SSE 数据失败: %w", err)
		}

		evType := rawEv.Name
		if evType == "" {
			evType = payload.Type
		}

		switch evType {
		case "message_start":
			if payload.Message != nil && payload.Message.Usage != nil {
				s.applyUsage(payload.Message.Usage)
				u := s.usage
				s.pending = append(s.pending, StreamEvent{
					Type:  EventUsage,
					Usage: &u,
				})
			}

		case "content_block_start":
			if payload.ContentBlock != nil {
				switch payload.ContentBlock.Type {
				case "tool_use":
					s.tools[payload.Index] = anthropicToolState{
						id:   payload.ContentBlock.ID,
						name: payload.ContentBlock.Name,
					}
					s.pending = append(s.pending, StreamEvent{
						Type:       EventToolCallStart,
						ToolIndex:  payload.Index,
						ToolCallID: payload.ContentBlock.ID,
						ToolName:   payload.ContentBlock.Name,
					})
				case "text":
					if payload.ContentBlock.Text != "" {
						s.pending = append(s.pending, StreamEvent{
							Type: EventTextDelta,
							Text: payload.ContentBlock.Text,
						})
					}
				case "thinking":
					if payload.ContentBlock.Thinking != "" {
						s.pending = append(s.pending, StreamEvent{
							Type: EventReasoningDelta,
							Text: payload.ContentBlock.Thinking,
						})
					}
				}
			}

		case "content_block_delta":
			if payload.Delta != nil {
				switch payload.Delta.Type {
				case "text_delta":
					if payload.Delta.Text != "" {
						s.pending = append(s.pending, StreamEvent{
							Type: EventTextDelta,
							Text: payload.Delta.Text,
						})
					}
				case "thinking_delta":
					if payload.Delta.Thinking != "" {
						s.pending = append(s.pending, StreamEvent{
							Type: EventReasoningDelta,
							Text: payload.Delta.Thinking,
						})
					}
				case "input_json_delta":
					if payload.Delta.PartialJSON != "" {
						st := s.tools[payload.Index]
						s.pending = append(s.pending, StreamEvent{
							Type:       EventToolCallDelta,
							ToolIndex:  payload.Index,
							ToolCallID: st.id,
							ToolName:   st.name,
							ArgsDelta:  payload.Delta.PartialJSON,
						})
					}
				}
			}

		case "message_delta":
			if payload.Delta != nil && payload.Delta.StopReason != "" {
				s.finishReason = normalizeAnthropicStopReason(payload.Delta.StopReason)
			}
			if payload.Usage != nil {
				s.applyUsage(payload.Usage)
				u := s.usage
				s.pending = append(s.pending, StreamEvent{
					Type:  EventUsage,
					Usage: &u,
				})
			}

		case "message_stop":
			s.finishStream()

		case "error":
			summary := "upstream stream error"
			if payload.Error != nil && strings.TrimSpace(payload.Error.Message) != "" {
				summary = strings.TrimSpace(payload.Error.Message)
			}
			return StreamEvent{}, &APIError{
				StatusCode: http.StatusBadGateway,
				Summary:    summary,
				Body:       data,
			}
		}
	}
}

func (s *anthropicStream) applyUsage(u *anthropicUsage) {
	if u.InputTokens > 0 {
		s.usage.InputTokens = u.InputTokens
	}
	if u.OutputTokens > 0 {
		s.usage.OutputTokens = u.OutputTokens
	}
	if u.CacheReadInputTokens > 0 {
		s.usage.CacheReadTokens = u.CacheReadInputTokens
	}
	if u.CacheCreationInputTokens > 0 {
		s.usage.CacheWriteTokens = u.CacheCreationInputTokens
	}
}

func (s *anthropicStream) finishStream() {
	s.done = true
	if !s.emittedDone {
		s.emittedDone = true
		s.pending = append(s.pending, StreamEvent{
			Type:         EventDone,
			FinishReason: s.finishReason,
		})
	}
}

func (s *anthropicStream) Close() error {
	var err error
	s.closeOnce.Do(func() {
		if s.body != nil {
			err = s.body.Close()
		}
	})
	return err
}

func normalizeAnthropicStopReason(reason string) string {
	switch reason {
	case "end_turn":
		return "stop"
	case "tool_use":
		return "tool_calls"
	case "max_tokens":
		return "length"
	default:
		return reason
	}
}
