// OpenAI Chat Completions 协议的数据结构与内部统一结构的互转。
//
// 借鉴自 JetHub（MIT License, Copyright (c) 2026 Jet）的 openai-gateway/messages.ts
// 与 openai-gateway/usage.ts。
package gateway

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/ljx5346-pixel/L-Agent/internal/llm"
	"github.com/ljx5346-pixel/L-Agent/internal/providers/aggregate"
	"github.com/ljx5346-pixel/L-Agent/internal/providers/core"
)

// chatCompletionRequest 是 POST /v1/chat/completions 的请求体，只取本网关支持的字段。
type chatCompletionRequest struct {
	Model    string        `json:"model"`
	Messages []chatMessage `json:"messages"`
	Stream   bool          `json:"stream"`
	Tools    []chatTool    `json:"tools"`
	// ToolChoice 只接受 auto 与 none；对象形态的强制指定本网关无法表达。
	ToolChoice      json.RawMessage `json:"tool_choice"`
	ReasoningEffort string          `json:"reasoning_effort"`
	MaxTokens       *int            `json:"max_tokens"`
	// MaxCompletionTokens 是 max_tokens 的新版字段名，优先于旧字段。
	MaxCompletionTokens *int            `json:"max_completion_tokens"`
	Temperature         *float64        `json:"temperature"`
	Stop                json.RawMessage `json:"stop"`
}

type chatMessage struct {
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content"`
	ToolCalls  []chatToolCall  `json:"tool_calls"`
	ToolCallID string          `json:"tool_call_id"`
	Name       string          `json:"name"`
}

type chatTool struct {
	Type     string         `json:"type"`
	Function chatToolSchema `json:"function"`
}

type chatToolSchema struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

type chatToolCall struct {
	Index    int              `json:"index"`
	ID       string           `json:"id"`
	Type     string           `json:"type"`
	Function chatCallFunction `json:"function"`
}

type chatCallFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// contentPart 是多模态 content 数组里的一个元素，支持文本与图片两类。
type contentPart struct {
	Type     string          `json:"type"`
	Text     string          `json:"text"`
	ImageURL json.RawMessage `json:"image_url"`
}

// toChatRequest 把网关请求体转成内部统一请求。
func toChatRequest(body *chatCompletionRequest) (llm.ChatRequest, error) {
	if strings.TrimSpace(body.Model) == "" {
		return llm.ChatRequest{}, newGatewayError(400, "model must be a non-empty string", "invalid_request_error", "invalid_request")
	}
	if len(body.Messages) == 0 {
		return llm.ChatRequest{}, newGatewayError(400, "messages must be a non-empty array", "invalid_request_error", "invalid_request")
	}

	messages := make([]llm.Message, 0, len(body.Messages))
	for _, m := range body.Messages {
		converted, err := toMessage(m)
		if err != nil {
			return llm.ChatRequest{}, err
		}
		messages = append(messages, converted)
	}

	req := llm.ChatRequest{Messages: messages}

	tools, err := toToolDefs(body.Tools)
	if err != nil {
		return llm.ChatRequest{}, err
	}
	req.Tools = tools

	choice, err := parseToolChoice(body.ToolChoice)
	if err != nil {
		return llm.ChatRequest{}, err
	}
	// tool_choice 为 none 时不下发工具声明：内部结构没有独立的开关字段，
	// 不下发工具等价于「本轮不允许调用工具」。
	if choice == "none" {
		req.Tools = nil
	}

	if effort := strings.TrimSpace(body.ReasoningEffort); effort != "" {
		req.ReasoningEffort = effort
	}
	switch {
	case body.MaxCompletionTokens != nil:
		if *body.MaxCompletionTokens <= 0 {
			return llm.ChatRequest{}, newGatewayError(400, "max_completion_tokens must be a positive integer", "invalid_request_error", "invalid_request")
		}
		req.MaxTokens = *body.MaxCompletionTokens
	case body.MaxTokens != nil:
		if *body.MaxTokens <= 0 {
			return llm.ChatRequest{}, newGatewayError(400, "max_tokens must be a positive integer", "invalid_request_error", "invalid_request")
		}
		req.MaxTokens = *body.MaxTokens
	}
	if body.Temperature != nil {
		req.Temperature = body.Temperature
	}
	stop, err := parseStop(body.Stop)
	if err != nil {
		return llm.ChatRequest{}, err
	}
	req.Stop = stop

	return req, nil
}

func toMessage(m chatMessage) (llm.Message, error) {
	text, images, err := contentFromContent(m.Content)
	if err != nil {
		return llm.Message{}, err
	}
	switch m.Role {
	case llm.RoleSystem, llm.RoleUser:
		return llm.Message{Role: m.Role, Content: text, Images: images, Name: m.Name}, nil
	case llm.RoleAssistant:
		out := llm.Message{Role: m.Role, Content: text, Images: images}
		for _, tc := range m.ToolCalls {
			// 函数名不可用的调用直接剔除：客户端会每轮原样重放坏块，
			// 回 400 会让整条会话永久不可用，而剔除一条坏调用只是少一轮工具上下文。
			if strings.TrimSpace(tc.Function.Name) == "" {
				continue
			}
			out.ToolCalls = append(out.ToolCalls, llm.ToolCall{
				ID:        tc.ID,
				Name:      tc.Function.Name,
				Arguments: tc.Function.Arguments,
			})
		}
		return out, nil
	case llm.RoleTool:
		if m.ToolCallID == "" {
			return llm.Message{}, newGatewayError(400, "tool messages require tool_call_id", "invalid_request_error", "invalid_request")
		}
		return llm.Message{Role: m.Role, Content: text, Images: images, ToolCallID: m.ToolCallID, Name: m.Name}, nil
	default:
		return llm.Message{}, newGatewayError(400, "unsupported message role: "+m.Role, "invalid_request_error", "invalid_request")
	}
}

// textFromContent 接受字符串或文本块数组两种形态；其它形态明确报错而不是静默压成空串。
func textFromContent(raw json.RawMessage) (string, error) {
	text, _, err := contentFromContent(raw)
	return text, err
}

// contentFromContent 解析字符串或内容块数组，同时提取文本与图片附件。
// image_url 支持 base64 data URL 与远程 URL，解析结果写入 llm.Message.Images。
func contentFromContent(raw json.RawMessage) (string, []llm.ImagePart, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", nil, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s, nil, nil
	}
	var parts []contentPart
	if err := json.Unmarshal(raw, &parts); err != nil {
		return "", nil, newGatewayError(400, "message.content must be a string or an array of content parts", "invalid_request_error", "invalid_request")
	}
	var b strings.Builder
	var images []llm.ImagePart
	for _, p := range parts {
		switch p.Type {
		case "text":
			b.WriteString(p.Text)
		case "image_url":
			image, err := parseImagePart(p.ImageURL)
			if err != nil {
				return "", nil, err
			}
			images = append(images, image)
		default:
			return "", nil, newGatewayError(400, "message.content contains an unsupported part: "+p.Type, "invalid_request_error", "unsupported_content")
		}
	}
	return b.String(), images, nil
}

// parseImagePart 解析 image_url 字段，兼容字符串与 {"url": "..."} 两种形态。
func parseImagePart(raw json.RawMessage) (llm.ImagePart, error) {
	url := ""
	if len(raw) > 0 && string(raw) != "null" {
		var s string
		if err := json.Unmarshal(raw, &s); err == nil {
			url = strings.TrimSpace(s)
		} else {
			var obj struct {
				URL string `json:"url"`
			}
			if err := json.Unmarshal(raw, &obj); err != nil {
				return llm.ImagePart{}, newGatewayError(400, "image_url must be a string or an object with url", "invalid_request_error", "invalid_request")
			}
			url = strings.TrimSpace(obj.URL)
		}
	}
	if url == "" {
		return llm.ImagePart{}, newGatewayError(400, "image_url.url must be a non-empty string", "invalid_request_error", "invalid_request")
	}
	if strings.HasPrefix(strings.ToLower(url), "data:") {
		mediaType, data, ok := parseImageDataURL(url)
		if !ok {
			return llm.ImagePart{}, newGatewayError(400, "image_url data URL must be base64 encoded", "invalid_request_error", "invalid_request")
		}
		return llm.ImagePart{MediaType: mediaType, Data: data}, nil
	}
	return llm.ImagePart{URL: url}, nil
}

// parseImageDataURL 解析 base64 内联的 data URL，返回媒体类型与原始 base64 数据。
func parseImageDataURL(url string) (string, string, bool) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(url), "data:")
	if !ok {
		return "", "", false
	}
	header, payload, found := strings.Cut(rest, ",")
	if !found {
		return "", "", false
	}
	if !strings.Contains(strings.ToLower(header), ";base64") {
		return "", "", false
	}
	mediaType := header
	if idx := strings.Index(header, ";"); idx >= 0 {
		mediaType = header[:idx]
	}
	mediaType = strings.ToLower(strings.TrimSpace(mediaType))
	data := strings.Join(strings.Fields(payload), "")
	if data == "" || mediaType == "" {
		return "", "", false
	}
	return mediaType, data, true
}

func toToolDefs(tools []chatTool) ([]llm.ToolDef, error) {
	if len(tools) == 0 {
		return nil, nil
	}
	out := make([]llm.ToolDef, 0, len(tools))
	for _, t := range tools {
		if t.Type != "function" || strings.TrimSpace(t.Function.Name) == "" {
			return nil, newGatewayError(400, "only function tools are supported", "invalid_request_error", "invalid_request")
		}
		params := t.Function.Parameters
		if len(params) == 0 {
			params = json.RawMessage("{}")
		}
		out = append(out, llm.ToolDef{
			Name:        t.Function.Name,
			Description: t.Function.Description,
			Parameters:  params,
		})
	}
	return out, nil
}

// parseToolChoice 只接受 auto 与 none；对象形态的强制指定无法用内部结构表达。
func parseToolChoice(raw json.RawMessage) (string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", newGatewayError(400, "only tool_choice auto and none are supported", "invalid_request_error", "unsupported_parameter")
	}
	switch s {
	case "auto", "none":
		return s, nil
	default:
		return "", newGatewayError(400, "only tool_choice auto and none are supported", "invalid_request_error", "unsupported_parameter")
	}
}

func parseStop(raw json.RawMessage) ([]string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return []string{s}, nil
	}
	var list []string
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, newGatewayError(400, "stop must be a string or string array", "invalid_request_error", "invalid_request")
	}
	return list, nil
}

// modelRoute 是模型名的解析结果。
type modelRoute struct {
	// Aggregate 为 true 表示走聚合归并，Model 是逻辑模型键。
	Aggregate bool
	// Provider 在 Aggregate 为 false 时是渠道标识。
	Provider string
	// Model 是逻辑模型键或该渠道下的真实模型 ID。
	Model string
}

// parseModelRoute 解析 model 字段，三种形态：
// aggregate/<id>、<provider>/<id>、以及不带斜杠的逻辑模型名（走聚合）。
func parseModelRoute(model string) (modelRoute, error) {
	value := strings.TrimSpace(model)
	if value == "" {
		return modelRoute{}, newGatewayError(400, "model must be a non-empty string", "invalid_request_error", "invalid_request")
	}
	slash := strings.Index(value, "/")
	if slash <= 0 || slash == len(value)-1 {
		return modelRoute{Aggregate: true, Model: value}, nil
	}
	prefix, rest := value[:slash], value[slash+1:]
	if strings.EqualFold(prefix, aggregate.RoutePrefix) {
		return modelRoute{Aggregate: true, Model: rest}, nil
	}
	return modelRoute{Provider: prefix, Model: rest}, nil
}

// openAIUsage 是响应里的 usage 字段；口径与 OpenAI 官方一致：
// prompt_tokens 是含缓存命中的总输入，cached_tokens 是它的子集。
type openAIUsage struct {
	PromptTokens        int `json:"prompt_tokens"`
	CompletionTokens    int `json:"completion_tokens"`
	TotalTokens         int `json:"total_tokens"`
	PromptTokensDetails struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
}

// toOpenAIUsage 把内部互斥口径拼回 OpenAI 的含缓存口径：
// 内部 InputTokens 不含缓存命中与写入，少算会让按上下文占用判断自动压缩的客户端永不触发。
func toOpenAIUsage(u llm.Usage) openAIUsage {
	cached := clampCount(u.CacheReadTokens)
	written := clampCount(u.CacheWriteTokens)
	prompt := clampCount(u.InputTokens) + cached + written
	completion := clampCount(u.OutputTokens)
	out := openAIUsage{
		PromptTokens:     prompt,
		CompletionTokens: completion,
		TotalTokens:      prompt + completion,
	}
	out.PromptTokensDetails.CachedTokens = cached
	return out
}

func clampCount(v int) int {
	if v < 0 {
		return 0
	}
	return v
}

// classifyUpstream 把渠道与协议层错误翻成 OpenAI 风格状态码。
// 限流与额度耗尽回 429，凭据失效回 401，其余带上游状态码；无状态码时按 502 处理。
func classifyUpstream(err error) (int, string, string) {
	switch {
	case core.IsRateLimited(err):
		return 429, "rate_limit_error", "rate_limit_exceeded"
	case core.IsQuotaExhausted(err):
		return 429, "rate_limit_error", "quota_exhausted"
	case core.IsAuthExpired(err):
		return 401, "authentication_error", "invalid_api_key"
	case core.IsTransientNetwork(err):
		return 502, "server_error", "upstream_error"
	}
	var apiErr *llm.APIError
	if errors.As(err, &apiErr) && apiErr.StatusCode >= 400 && apiErr.StatusCode <= 599 {
		return apiErr.StatusCode, "server_error", "upstream_error"
	}
	var ge *gatewayError
	if errors.As(err, &ge) {
		return ge.status, ge.errType, ge.code
	}
	var notFound = errors.Is(err, aggregate.ErrModelNotFound)
	if notFound {
		return 404, "invalid_request_error", "model_not_found"
	}
	if errors.Is(err, aggregate.ErrNoCandidate) || errors.Is(err, core.ErrNoAvailableAccount) {
		return 503, "server_error", "no_available_candidate"
	}
	if errors.Is(err, core.ErrProviderNotFound) {
		return 404, "invalid_request_error", "model_not_found"
	}
	return 502, "server_error", "upstream_error"
}

// errMessage 取出可直接展示的错误文案。
func errMessage(err error) string {
	if err == nil {
		return ""
	}
	var ge *gatewayError
	if errors.As(err, &ge) {
		return ge.message
	}
	if hint := core.FriendlyHintOf(err); hint != "" {
		return hint
	}
	return err.Error()
}
