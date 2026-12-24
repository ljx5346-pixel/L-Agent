// CodeArts 流式对话适配器。
//
// 翻译自 JetHub（MIT License, Copyright (c) 2026 Jet）的 src/llm-adapter.ts。
//
// 请求形状对齐 CodeArts Agent IDE（deveco-code 内核日志实证）：
//   - `prompt_cache_key`：服务端据此启用前缀缓存并在 usage 里返回 cached_tokens，
//     缺该字段时缓存命中恒为 0；
//   - `include: ["reasoning.encrypted_content"]` + `reasoning_summary: "auto"`：
//     让服务端返回推理内容与摘要；
//   - `thinking: {type: "disabled"}`：**顶层**字段（不是 raccoon 那种 extra_body 方言），
//     实测 `disabled` 时 reasoning_tokens 全为 0 且正文正确，`enabled` 与不传等价；
//   - `tool_stream: true`：让后端把超大工具参数分段流式传输，否则单个 SSE 事件过大
//     会掐断连接（error decoding response body）；
//   - `max_tokens` 必须自行钳制到本家上限，后端默认上限会把长工具参数截断成非法 JSON。
//
// 错误映射（与 core 标准错误哨兵对齐）：
//   - 401/403 → 凭据失效或验签失败；后者需重发而不是刷新凭据；
//   - 429 与流内 TPM 超限 → 限流，携带等待建议；
//   - 4xx 且命中上下文超限措辞 → 不归认证，提示压缩或新开会话；
//   - 5xx / 传输错误 → 临时网络异常，退避重试。
package codearts

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/llm"
	"github.com/ljx5346-pixel/L-Agent/internal/providers/core"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// sseMaxLineBytes 限制单行 SSE 数据长度（16 MiB），避免超长工具参数块导致扫描失败。
const sseMaxLineBytes = 16 << 20

// codeartsChatRequest 是发往 /api/v2/chat/completions 的请求体。
type codeartsChatRequest struct {
	Model          string            `json:"model"`
	Messages       []codeartsMessage `json:"messages"`
	Tools          []codeartsTool    `json:"tools,omitempty"`
	Stream         bool              `json:"stream"`
	PromptCacheKey string            `json:"prompt_cache_key,omitempty"`
	Include        []string          `json:"include,omitempty"`
	ReasoningSumm  string            `json:"reasoning_summary,omitempty"`
	Thinking       *codeartsThinking `json:"thinking,omitempty"`
	ToolStream     bool              `json:"tool_stream"`
	MaxTokens      int               `json:"max_tokens,omitempty"`
	Temperature    *float64          `json:"temperature,omitempty"`
	Stop           []string          `json:"stop,omitempty"`
}

// codeartsThinking 是关闭思考用的顶层字段。
type codeartsThinking struct {
	Type string `json:"type"`
}

// codeartsMessage 是请求体里的单条消息。
type codeartsMessage struct {
	Role       string             `json:"role"`
	Content    *string            `json:"content,omitempty"`
	ToolCalls  []codeartsToolCall `json:"tool_calls,omitempty"`
	ToolCallID string             `json:"tool_call_id,omitempty"`
	Name       string             `json:"name,omitempty"`
}

// codeartsTool 是工具声明。
type codeartsTool struct {
	Type     string           `json:"type"`
	Function codeartsToolFunc `json:"function"`
}

// codeartsToolFunc 是工具声明的函数体。
type codeartsToolFunc struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

// codeartsToolCall 表示请求消息里的工具调用或流内增量。
type codeartsToolCall struct {
	Index    int              `json:"index,omitempty"`
	ID       string           `json:"id,omitempty"`
	Type     string           `json:"type,omitempty"`
	Function codeartsCallFunc `json:"function"`
}

// codeartsCallFunc 是工具调用的名称与参数增量。
type codeartsCallFunc struct {
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"`
}

// stream 发起一次流式对话请求。
func (p *Provider) stream(
	ctx context.Context,
	acc store.ProviderAccount,
	cred core.Credential,
	req llm.ChatRequest,
) (llm.Stream, error) {
	decoded, err := core.UnmarshalCredential[codeartsCredential](cred)
	if err != nil {
		return nil, core.NewAuthExpiredError(providerID, acc.ID, "",
			"本地凭据无法解析，请在渠道中心重新登录该账号", err)
	}
	if strings.TrimSpace(req.Model) == "" {
		return nil, &core.ProviderError{
			Kind:         core.ErrProviderNotFound,
			Provider:     providerID,
			AccountID:    acc.ID,
			Message:      "请求缺少模型标识",
			FriendlyHint: "请先在模型选择器里选择 CodeArts 的可用模型",
		}
	}

	body, err := p.buildChatBody(acc, req)
	if err != nil {
		return nil, err
	}
	url := chatAPIBase + "/chat/completions"
	signer := huaweiSigner{
		ak:            decoded.AccessKeyID,
		sk:            decoded.SecretAccessKey,
		securityToken: decoded.SecurityToken,
		now:           p.now,
	}
	extraSigned := map[string]string(nil)
	if p.isBenefitModel(req.Model) {
		// benefit 头参与签名：不签就 401，签了但模型不属 benefit 通道会 4004.200。
		extraSigned = map[string]string{"maas_type": "benefit"}
	}
	signed, err := signer.sign(http.MethodPost, url, body, extraSigned)
	if err != nil {
		return nil, err
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("构造对话请求失败: %w", err)
	}
	applySignHeaders(httpReq, signed)
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")
	httpReq.Header.Set("Chat-Id", chatID())
	httpReq.Header.Set("Session-Id", sessionIDForAccount(acc.ID))
	httpReq.Header.Set("lang", "en")
	// 带宿主 UA 会触发网关 403（TM.00000001），与请求体、签名无关。
	stripUserAgent(httpReq)

	resp, err := p.httpClient.Do(httpReq)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, core.NewTransientNetworkError(providerID, 0, true,
			"连接 CodeArts 推理端点失败，请检查网络或代理后重试", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		detail := decodeErrorBody(resp.Body)
		_ = resp.Body.Close()
		return nil, classifyChatFailure(resp.StatusCode, detail, req.Model)
	}
	return newSSEStream(resp.Body, req.Model), nil
}

// buildChatBody 组装请求体。
func (p *Provider) buildChatBody(acc store.ProviderAccount, req llm.ChatRequest) ([]byte, error) {
	payload := codeartsChatRequest{
		Model:          req.Model,
		Messages:       toCodeartsMessages(req.Messages),
		Tools:          toCodeartsTools(req.Tools),
		Stream:         true,
		PromptCacheKey: sessionIDForAccount(acc.ID),
		Include:        []string{"reasoning.encrypted_content"},
		ReasoningSumm:  "auto",
		ToolStream:     true,
		MaxTokens:      clampMaxTokens(req.MaxTokens),
		Temperature:    req.Temperature,
		Stop:           req.Stop,
	}
	// 档位「关闭」翻成本网关真正认的字段；「开启」与不传等价，故不发。
	if strings.EqualFold(strings.TrimSpace(req.ReasoningEffort), "off") {
		payload.Thinking = &codeartsThinking{Type: "disabled"}
	}
	return jsonBody(payload)
}

// toCodeartsMessages 把统一消息转成 wire 形态。
func toCodeartsMessages(msgs []llm.Message) []codeartsMessage {
	out := make([]codeartsMessage, 0, len(msgs))
	for _, m := range msgs {
		msg := codeartsMessage{
			Role:       m.Role,
			ToolCallID: m.ToolCallID,
			Name:       m.Name,
		}
		// assistant 仅发起工具调用且正文为空时省略 content；其余消息保留 content 字段。
		if !(m.Role == llm.RoleAssistant && m.Content == "" && len(m.ToolCalls) > 0) {
			content := m.Content
			msg.Content = &content
		}
		for _, tc := range m.ToolCalls {
			msg.ToolCalls = append(msg.ToolCalls, codeartsToolCall{
				ID:       tc.ID,
				Type:     "function",
				Function: codeartsCallFunc{Name: tc.Name, Arguments: tc.Arguments},
			})
		}
		out = append(out, msg)
	}
	return out
}

// toCodeartsTools 把工具声明转成 wire 形态；空 schema 一律补成 `{}`。
//
// 上游对 `parameters` 的校验很严：空 schema 或非 object 形状会被拒（buddy 系的 11129、
// TRAE 的 4027 都是同一个根因），补齐比事后排查便宜得多。
func toCodeartsTools(tools []llm.ToolDef) []codeartsTool {
	if len(tools) == 0 {
		return nil
	}
	out := make([]codeartsTool, 0, len(tools))
	for _, t := range tools {
		params := t.Parameters
		if len(bytes.TrimSpace(params)) == 0 {
			params = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		out = append(out, codeartsTool{
			Type: "function",
			Function: codeartsToolFunc{
				Name:        t.Name,
				Description: t.Description,
				Parameters:  params,
			},
		})
	}
	return out
}

// decodeErrorBody 读取非 2xx 响应体并截断，供错误分类与提示使用。
func decodeErrorBody(body io.Reader) string {
	raw, err := io.ReadAll(io.LimitReader(body, defaultMaxResponseBytes))
	if err != nil {
		return ""
	}
	return truncateRunes(strings.TrimSpace(string(raw)), 400)
}

// classifyChatFailure 把非 2xx 对话响应归成渠道标准错误。
func classifyChatFailure(status int, detail, modelID string) error {
	lower := strings.ToLower(detail)
	contextExceeded := strings.Contains(lower, "context length") ||
		strings.Contains(lower, "context_length_exceeded") ||
		strings.Contains(lower, "prompt is too long") ||
		strings.Contains(lower, "maximum context")
	quotaExhausted := strings.Contains(lower, "insufficient quota") ||
		strings.Contains(lower, "4291.200") ||
		strings.Contains(lower, "quota exceeded")
	queueBusy := strings.Contains(lower, "tm.00001041") ||
		strings.Contains(lower, "81111.429") ||
		strings.Contains(lower, "concurrent session")

	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		// 401/403 先判认证：网关故障常在报文里捎带余额提示，以状态码为准，
		// 否则真凭据失效会被说成「额度用尽」，用户被引向「等额度恢复」。
		return core.NewAuthExpiredError(providerID, "", "",
			"CodeArts 拒绝了本次请求（"+detail+"），请重新登录该账号；若刚登录过则可能是签名头位置不对", nil)
	case quotaExhausted:
		return core.NewQuotaExhaustedError(providerID, "", modelID, 0,
			"该账号的 CodeArts 额度已耗尽（"+detail+"），请等待额度重置或切换其它账号", nil)
	case status == http.StatusTooManyRequests:
		return core.NewRateLimitError(providerID, modelID, 0, 0,
			"请求触发限流或并发已满（"+detail+"），系统将退避重试", nil)
	case queueBusy:
		return core.NewRateLimitError(providerID, modelID, 3*time.Second, 0,
			"CodeArts 并发会话已满（"+detail+"），稍后自动重试", nil)
	case status == http.StatusBadRequest && contextExceeded:
		// 上下文超限不归传输类：那不是网络故障，退避重试只会重复同一份超长请求。
		return &core.ProviderError{
			Provider:     providerID,
			ModelID:      modelID,
			StatusCode:   status,
			Message:      "上下文超出模型窗口",
			FriendlyHint: "本次请求超出模型上下文窗口，请压缩或新建会话后重试",
		}
	case status >= 500:
		return core.NewTransientNetworkError(providerID, status, false,
			"CodeArts 服务暂时不可用（"+detail+"），系统将自动退避重试", nil)
	default:
		// 其余 4xx 是请求本身不合法（模型 id、工具定义等），重试同样会失败。
		return &core.ProviderError{
			Provider:     providerID,
			ModelID:      modelID,
			StatusCode:   status,
			Message:      "请求被 CodeArts 拒绝：" + detail,
			FriendlyHint: "请求参数被上游拒绝（" + detail + "），请检查模型与工具定义",
		}
	}
}

// sseStream 把上游 SSE 转成 llm.StreamEvent 序列。
type sseStream struct {
	body    io.ReadCloser
	scanner *bufio.Scanner
	modelID string

	pending []llm.StreamEvent
	tools   map[int]*toolCallState
	finish  string
	done    bool
	closed  sync.Once
}

// toolCallState 记录单个工具调用索引的聚合状态。
type toolCallState struct {
	index   int
	id      string
	name    string
	started bool
	argsBuf string
}

// newSSEStream 用上游响应体创建流式读取器。
func newSSEStream(body io.ReadCloser, modelID string) *sseStream {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 64*1024), sseMaxLineBytes)
	return &sseStream{
		body:    body,
		scanner: scanner,
		modelID: modelID,
		tools:   make(map[int]*toolCallState),
	}
}

// sseChunk 是单条 SSE 数据的解析结果。
type sseChunk struct {
	Choices []struct {
		Delta struct {
			Content          string             `json:"content"`
			ReasoningContent string             `json:"reasoning_content"`
			Reasoning        string             `json:"reasoning"`
			ToolCalls        []codeartsToolCall `json:"tool_calls"`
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
		Code    string `json:"code"`
		Type    string `json:"type"`
	} `json:"error"`
	ErrorCode string `json:"error_code"`
	ErrorMsg  string `json:"error_msg"`
}

// Next 返回下一条流式事件；流正常结束时返回 io.EOF。
func (s *sseStream) Next() (llm.StreamEvent, error) {
	for {
		if len(s.pending) > 0 {
			ev := s.pending[0]
			s.pending = s.pending[1:]
			return ev, nil
		}
		if s.done {
			return llm.StreamEvent{}, io.EOF
		}

		data, err := s.nextData()
		if err != nil {
			if errors.Is(err, io.EOF) {
				s.finishStream()
				continue
			}
			return llm.StreamEvent{}, err
		}
		if data == "" {
			continue
		}
		if data == "[DONE]" {
			s.finishStream()
			continue
		}

		var chunk sseChunk
		if jsonErr := json.Unmarshal([]byte(data), &chunk); jsonErr != nil {
			return llm.StreamEvent{}, fmt.Errorf("codearts: 解析流式数据失败: %w", jsonErr)
		}
		if chunk.Error != nil || chunk.ErrorCode != "" {
			message := strings.TrimSpace(chunk.ErrorMsg)
			if message == "" && chunk.Error != nil {
				message = strings.TrimSpace(chunk.Error.Message)
			}
			code := strings.TrimSpace(chunk.ErrorCode)
			if code == "" && chunk.Error != nil {
				code = strings.TrimSpace(chunk.Error.Code)
			}
			return llm.StreamEvent{}, s.streamFailure(code, message, data)
		}

		if len(chunk.Choices) > 0 {
			choice := chunk.Choices[0]
			if choice.Delta.ReasoningContent != "" {
				s.pending = append(s.pending, llm.StreamEvent{
					Type: llm.EventReasoningDelta,
					Text: choice.Delta.ReasoningContent,
				})
			} else if choice.Delta.Reasoning != "" {
				s.pending = append(s.pending, llm.StreamEvent{
					Type: llm.EventReasoningDelta,
					Text: choice.Delta.Reasoning,
				})
			}
			if choice.Delta.Content != "" {
				s.pending = append(s.pending, llm.StreamEvent{
					Type: llm.EventTextDelta,
					Text: choice.Delta.Content,
				})
			}
			for _, tc := range choice.Delta.ToolCalls {
				s.consumeToolDelta(tc)
			}
			if choice.FinishReason != "" {
				s.finish = choice.FinishReason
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
			usage := &llm.Usage{
				InputTokens:      chunk.Usage.PromptTokens,
				OutputTokens:     chunk.Usage.CompletionTokens,
				CacheReadTokens:  cached,
				CacheWriteTokens: cacheWrite,
			}
			// usage 事件只在收到时产出一次：流结束时再补发会让上层重复记账。
			s.pending = append(s.pending, llm.StreamEvent{Type: llm.EventUsage, Usage: usage})
		}
	}
}

// streamFailure 把流内错误帧归成标准错误：额度与限流各自带可执行提示，其余如实报出。
func (s *sseStream) streamFailure(code, message, raw string) error {
	lower := strings.ToLower(code + " " + message)
	if strings.Contains(lower, "4291") || strings.Contains(lower, "insufficient quota") {
		return core.NewQuotaExhaustedError(providerID, "", s.modelID, 0,
			"该账号的 CodeArts 额度已耗尽（"+message+"），请等待额度重置或切换其它账号", nil)
	}
	if strings.Contains(lower, "81111.429") || strings.Contains(lower, "429") ||
		strings.Contains(lower, "rate limit") {
		return core.NewRateLimitError(providerID, s.modelID, 3*time.Second, 0,
			"请求触发限流（"+message+"），系统将退避重试或切换账号", nil)
	}
	if strings.Contains(lower, "auth") || strings.Contains(lower, "token") {
		return core.NewAuthExpiredError(providerID, "", code,
			"CodeArts 拒绝了本次会话（"+message+"），请重新登录该账号", nil)
	}
	return core.NewTransientNetworkError(providerID, http.StatusBadGateway, false,
		"上游流式响应返回错误："+message, errors.New(raw))
}

// nextData 读取下一条完整的 SSE 事件数据；流结束时返回 io.EOF。
func (s *sseStream) nextData() (string, error) {
	var dataLines []string
	hasField := false
	for s.scanner.Scan() {
		line := strings.TrimSuffix(s.scanner.Text(), "\r")
		if line == "" {
			if hasField || len(dataLines) > 0 {
				return strings.Join(dataLines, "\n"), nil
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		field, value, found := strings.Cut(line, ":")
		if !found {
			field = line
			value = ""
		} else {
			value = strings.TrimPrefix(value, " ")
		}
		hasField = true
		if field == "data" {
			dataLines = append(dataLines, value)
		}
	}
	if err := s.scanner.Err(); err != nil {
		return "", fmt.Errorf("codearts: 读取流失败: %w", err)
	}
	if hasField || len(dataLines) > 0 {
		return strings.Join(dataLines, "\n"), nil
	}
	return "", io.EOF
}

// consumeToolDelta 聚合工具调用增量并产出开始/参数事件。
func (s *sseStream) consumeToolDelta(tc codeartsToolCall) {
	st, ok := s.tools[tc.Index]
	if !ok {
		st = &toolCallState{index: tc.Index}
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
			st.argsBuf += tc.Function.Arguments
		}
		if st.name == "" {
			return
		}
		st.started = true
		s.pending = append(s.pending, llm.StreamEvent{
			Type:       llm.EventToolCallStart,
			ToolIndex:  st.index,
			ToolCallID: st.id,
			ToolName:   st.name,
		})
		if st.argsBuf != "" {
			s.pending = append(s.pending, llm.StreamEvent{
				Type:       llm.EventToolCallDelta,
				ToolIndex:  st.index,
				ToolCallID: st.id,
				ToolName:   st.name,
				ArgsDelta:  st.argsBuf,
			})
			st.argsBuf = ""
		}
		return
	}
	if tc.Function.Arguments != "" {
		s.pending = append(s.pending, llm.StreamEvent{
			Type:       llm.EventToolCallDelta,
			ToolIndex:  st.index,
			ToolCallID: st.id,
			ToolName:   st.name,
			ArgsDelta:  tc.Function.Arguments,
		})
	}
}

// finishStream 补齐未开始的工具调用与结束事件。
func (s *sseStream) finishStream() {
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
		s.pending = append(s.pending, llm.StreamEvent{
			Type:       llm.EventToolCallStart,
			ToolIndex:  st.index,
			ToolCallID: st.id,
			ToolName:   st.name,
		})
		if st.argsBuf != "" {
			s.pending = append(s.pending, llm.StreamEvent{
				Type:       llm.EventToolCallDelta,
				ToolIndex:  st.index,
				ToolCallID: st.id,
				ToolName:   st.name,
				ArgsDelta:  st.argsBuf,
			})
			st.argsBuf = ""
		}
	}

	s.done = true
	s.pending = append(s.pending, llm.StreamEvent{
		Type:         llm.EventDone,
		FinishReason: s.finish,
	})
}

// Close 关闭上游响应体，重复调用安全。
func (s *sseStream) Close() error {
	var err error
	s.closed.Do(func() {
		if s.body != nil {
			err = s.body.Close()
		}
	})
	return err
}
